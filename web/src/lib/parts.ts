// Display parts of assistant messages: the shared "visible output" rule and
// the human-readable text projection (same rules as the server's
// db.HasVisibleOutput / api.TextProjection).
import type { Message, Part, WebSource } from './types';

/** A part that is visible output on its own (thinking, tool and connector calls and sources are not). */
function visiblePart(p: Part): boolean {
  switch (p.type) {
    case 'text':
      return p.text.trim() !== '';
    case 'code':
      return (p.code ?? '').trim() !== '';
    case 'code_result':
      // Output, files, or a non-error outcome (an error/timeout without output shows nothing).
      return !!(p.stdout?.trim() || p.stderr?.trim() || p.files?.length) || (p.outcome !== 'error' && p.outcome !== 'timeout');
    case 'file':
      return true;
  }
  return false;
}

/** Does the message show the user an answer (text, non-empty code, code output or a file)? Same rule as the server. */
export function hasVisibleOutput(content: string, parts?: Part[] | null, fileCount = 0): boolean {
  if (content.trim() !== '') return true;
  if (fileCount > 0) return true;
  return !!parts?.some(visiblePart);
}

export const messageVisible = (m: Message) => hasVisibleOutput(m.content, m.parts, m.file_count ?? 0);

/** Parts ordered by index (the server sends them in order; local inserts may not be). */
export function sortedParts(parts: Part[]): Part[] {
  return parts.every((p, k) => k === 0 || parts[k - 1].i < p.i) ? parts : [...parts].sort((a, b) => a.i - b.i);
}

/**
 * Parts to display, in order, with text that belongs together in one part.
 * Providers start a new text part at every citation, also inside a table
 * cell or a bold span, so the Markdown of an answer is only whole once
 * adjacent text parts are joined (as they are: the parts are the model's
 * literal output). A sources part after text shows nothing in its place
 * (see messageSources) and does not end the text. A gap in the indexes does:
 * something that is not shown ran in between. A joined part keeps the index
 * of its first part and has no `cites`.
 */
export function displayParts(parts: Part[]): Part[] {
  const out: Part[] = [];
  let next = -1; // the index that continues the part before
  for (const p of sortedParts(parts)) {
    const last = out.at(-1);
    if (last?.type !== 'text' || (p.type !== 'text' && p.type !== 'sources') || (p.type === 'text' && p.i !== next)) out.push(p);
    else if (p.type === 'text' && p.text) out[out.length - 1] = { i: last.i, type: 'text', text: last.text + p.text };
    next = p.i + 1;
  }
  return out;
}

const PROJECTION_MAX = 64 << 10;
const OUTPUT_MAX = 2 << 10;

function cut(s: string, n: number): string {
  return s.length > n ? s.slice(0, n) + '…' : s;
}

/**
 * Human-readable projection of a message: text, "[첨부: name]" lines, code
 * blocks with an output summary, "[생성 파일: name]" lines for generated
 * files and a "출처:" list (thinking is dropped). Used by export, "copy
 * all" and continuing in a new chat. Capped at `max` (64 KiB).
 */
export function textProjection(m: Pick<Message, 'content' | 'parts' | 'attachments'> & { role?: Message['role'] }, max = PROJECTION_MAX): string {
  const out: string[] = [];
  const parts = m.parts ? displayParts(m.parts) : null;
  const generated = m.role === 'assistant';
  const names = new Map((generated ? (m.attachments ?? []) : []).map((a) => [a.id, a.filename]));
  const listed = new Set<string>();
  const fileLine = (id: string) => {
    listed.add(id);
    out.push(`[생성 파일: ${names.get(id) ?? '파일'}]`);
  };
  if (!parts) {
    if (m.content.trim()) out.push(m.content.trimEnd());
  } else {
    for (const p of parts) {
      switch (p.type) {
        case 'text':
          if (p.text.trim()) out.push(p.text.trimEnd());
          break;
        case 'code':
          if (p.code) out.push('```' + (p.language || '') + '\n' + p.code.replace(/\n$/, '') + '\n```');
          break;
        case 'code_result': {
          const text = [p.stdout, p.stderr].filter(Boolean).join('\n');
          if (text.trim()) out.push('출력:\n```\n' + cut(text.replace(/\n$/, ''), OUTPUT_MAX) + '\n```');
          for (const id of p.files ?? []) fileLine(id);
          break;
        }
        case 'file':
          fileLine(p.attachment_id);
          break;
      }
    }
    const sources = messageSources(sortedParts(m.parts!)).web;
    if (sources.length) out.push('출처:\n' + sources.map((s, k) => `${k + 1}. [${mdLinkText(s.title || s.url)}](${mdURL(s.url)})`).join('\n'));
  }
  for (const a of m.attachments ?? []) {
    if (!generated) out.push(`[첨부: ${a.filename}]`);
    else if (!listed.has(a.id)) fileLine(a.id);
  }
  return cut(out.join('\n\n'), max);
}

/**
 * "응답 복사": the whole answer as Markdown — text, code runs with their
 * output, generated files and sources, not thinking (textProjection,
 * without the overall cap: a long answer is copied in full). A user
 * message copies its text.
 */
export function answerMarkdown(m: Pick<Message, 'role' | 'content' | 'parts' | 'attachments'>): string {
  return m.role === 'assistant' ? textProjection(m, Infinity) : m.content;
}

/**
 * The sources of a message, merged over its sources parts (http/https only,
 * deduplicated by URL), with Gemini search queries and whether Search
 * Suggestions exist.
 */
export function messageSources(parts?: Part[] | null): { web: WebSource[]; queries: string[]; suggestion: boolean } {
  const web: WebSource[] = [];
  const queries: string[] = [];
  let suggestion = false;
  for (const p of parts ?? []) {
    if (p.type !== 'sources') continue;
    for (const w of p.web ?? []) if (w && typeof w.url === 'string' && safeURL(w.url) && !web.some((s) => s.url === w.url)) web.push(w);
    for (const q of p.search_queries ?? []) if (!queries.includes(q)) queries.push(q);
    if (typeof p.suggestion_ref === 'number') suggestion = true;
  }
  return { web, queries, suggestion };
}

/** Markdown link text: brackets, parentheses, backslashes and backticks escaped (one line). */
export function mdLinkText(s: string): string {
  return s.replace(/\s+/g, ' ').replace(/[\\[\]()`]/g, (c) => '\\' + c);
}

/** A Markdown link destination: <url> with spaces, parentheses and angle brackets percent-encoded. */
export function mdURL(u: string): string {
  return '<' + u.replace(/[\s()<>]/g, (c) => '%' + c.charCodeAt(0).toString(16).toUpperCase().padStart(2, '0')) + '>';
}

/** Only http(s) links are rendered (design 6). */
export function safeURL(u: string): boolean {
  try {
    const p = new URL(u).protocol;
    return p === 'http:' || p === 'https:';
  } catch {
    return false;
  }
}

/**
 * Mutable part accumulator for a streaming message (one per turn). Keeps
 * the message's parts array and content in sync with SSE part events.
 */
export class PartsBuilder {
  constructor(private m: Message) {}

  #find(i: number): Part | undefined {
    return this.m.parts?.find((p) => p.i === i);
  }

  /**
   * The message's parts array, created when missing. Read back through
   * `this.m` after the assignment: on a $state message the assignment
   * expression would yield the raw array, not the proxy that the message
   * now holds, and changes to the raw array are never seen (the first part
   * of every streamed turn went missing that way).
   */
  #parts(): Part[] {
    this.m.parts ??= [];
    return this.m.parts;
  }

  #insert(p: Part): Part {
    const parts = this.#parts();
    let k = parts.length;
    while (k > 0 && parts[k - 1].i > p.i) k--;
    parts.splice(k, 0, p);
    // Reading back through the (possibly proxied) array returns the live object.
    return parts[k];
  }

  /** A text increment of part i (undefined i: an older server, content only). */
  text(i: number | undefined, text: string) {
    this.m.content += text;
    if (i === undefined) return;
    const p = this.#find(i);
    if (p && p.type === 'text') p.text += text;
    else if (!p) this.#insert({ i, type: 'text', text });
  }

  start(i: number, part: { type: Part['type'] } & Record<string, unknown>) {
    if (this.#find(i)) return;
    const base: Record<string, unknown> = { ...part, i };
    if (part.type === 'thinking' || part.type === 'text') base.text = typeof part.text === 'string' ? part.text : '';
    this.#insert(base as Part);
  }

  delta(i: number, text: string) {
    const p = this.#find(i);
    if (!p) this.#insert({ i, type: 'thinking', text });
    else if ('text' in p && typeof p.text === 'string') (p as { text: string }).text += text;
  }

  /** Replaces (or inserts) part i with its final form. */
  end(i: number, part: Part) {
    const parts = this.#parts();
    const k = parts.findIndex((p) => p.i === i);
    const full = { ...part, i } as Part;
    if (k >= 0) parts[k] = full;
    else this.#insert(full);
  }
}
