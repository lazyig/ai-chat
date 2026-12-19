// Adjacent server tool calls (web search / fetch) of an answer shown as one
// collapsible activity row ("웹 검색 4회 · 페이지 2개 읽음 · 1개 오류").
import type { Part } from './types';

export type ToolCallPart = Extract<Part, { type: 'tool_call' }>;

/** One rendered block: a single part, or 2+ adjacent tool calls. */
export type Block = { kind: 'part'; part: Part; key: number } | { kind: 'tools'; parts: ToolCallPart[]; key: number };

/**
 * Groups runs of 2+ adjacent tool_call parts (in the given order); a lone
 * call and every other part stay single. Keys are the first part's index.
 */
export function groupToolCalls(parts: Part[]): Block[] {
  const out: Block[] = [];
  let run: ToolCallPart[] = [];
  const flush = () => {
    if (run.length === 1) out.push({ kind: 'part', part: run[0], key: run[0].i });
    else if (run.length > 1) out.push({ kind: 'tools', parts: run, key: run[0].i });
    run = [];
  };
  for (const p of parts) {
    if (p.type === 'tool_call') run.push(p);
    else {
      flush();
      out.push({ kind: 'part', part: p, key: p.i });
    }
  }
  flush();
  return out;
}

/** Counts per tool of a group ("웹 검색 4회 · 페이지 2개 읽음"). */
export function toolCounts(parts: ToolCallPart[]): string {
  let search = 0;
  let fetch = 0;
  let other = 0;
  for (const p of parts) {
    if (p.tool === 'web_fetch') fetch++;
    else if (p.tool === 'web_search') search++;
    else other++;
  }
  const out: string[] = [];
  if (search) out.push(`웹 검색 ${search}회`);
  if (fetch) out.push(`페이지 ${fetch}개 읽음`);
  if (other) out.push(`도구 ${other}회`);
  return out.join(' · ');
}

/** Calls of a group that failed. */
export const toolErrors = (parts: ToolCallPart[]) => parts.filter((p) => p.status === 'error').length;

/** Summary of a group: counts, then failures ("웹 검색 4회 · 페이지 2개 읽음 · 1개 오류"). */
export function toolSummary(parts: ToolCallPart[]): string {
  const n = toolErrors(parts);
  return toolCounts(parts) + (n ? ` · ${n}개 오류` : '');
}

/** The call that is running now (the last one), for the group's live line. */
export function runningCall(parts: ToolCallPart[]): ToolCallPart | undefined {
  for (let k = parts.length - 1; k >= 0; k--) if (parts[k].status === 'running') return parts[k];
  return undefined;
}
