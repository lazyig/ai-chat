// Markdown -> sanitized HTML. GFM via marked, math via KaTeX, code via
// highlight.js. KaTeX and highlight.js are loaded lazily the first time they
// are needed; until then code/math render as plain text, and `mdLibs.version`
// is bumped once a library arrives so components re-render.
import { Marked, type TokenizerAndRendererExtension, type Tokens } from 'marked';
import DOMPurify from 'dompurify';
import type { HLJSApi } from 'highlight.js';
import type katexType from 'katex';
import { ui } from './state/ui.svelte';
import { load, save } from './storage';
import { chunkFailed } from './chunkFailed';
import { markdownRules } from './markdownRules';
import { attachmentURL } from './api';
import { IMAGE_TYPES } from './filetypes';
import type { AttachmentMeta } from './types';

export const mdLibs = $state({ version: 0 });

/**
 * Soft-wrap long lines in all code blocks (the wrap button in a code
 * header toggles it). A preference, remembered per browser; applied as a
 * class on each .markdown root, never baked into the cached block HTML.
 */
export const codeWrap = $state({ on: load('code-wrap') === '1' });

export function setCodeWrap(on: boolean) {
  codeWrap.on = on;
  save('code-wrap', on ? '1' : '0');
}

/** A Map with LRU eviction bounded by the total length of keys and values. */
export class LRU {
  #map = new Map<string, string>();
  #size = 0;
  constructor(readonly maxChars: number) {}
  get size() {
    return this.#size;
  }
  get(key: string): string | undefined {
    const v = this.#map.get(key);
    if (v !== undefined) {
      this.#map.delete(key);
      this.#map.set(key, v);
    }
    return v;
  }
  set(key: string, value: string) {
    const old = this.#map.get(key);
    if (old !== undefined) {
      this.#size -= key.length + old.length;
      this.#map.delete(key);
    }
    if (key.length + value.length > this.maxChars) return;
    this.#map.set(key, value);
    this.#size += key.length + value.length;
    for (const [k, v] of this.#map) {
      if (this.#size <= this.maxChars) break;
      this.#map.delete(k);
      this.#size -= k.length + v.length;
    }
  }
  clear() {
    this.#map.clear();
    this.#size = 0;
  }
}

// Memo for expensive fragment renders (KaTeX, highlighting), and the cache
// of rendered blocks shared by all messages (re-opening a conversation does
// not render its finished blocks again). Both are bounded by characters.
const memoCache = new LRU(2_000_000);
const blockCache = new LRU(6_000_000);

function memo(key: string, fn: () => string): string {
  let v = memoCache.get(key);
  if (v === undefined) {
    v = fn();
    memoCache.set(key, v);
  }
  return v;
}

let hljs: HLJSApi | null = null;
let katex: typeof katexType | null = null;
let hljsLoad: Promise<void> | null = null;
let katexLoad: Promise<void> | null = null;

function libLoaded() {
  blockCache.clear();
  mdLibs.version++;
}

// Libraries whose load failed (code and math render as plain text). They
// are retried when the browser is back online, and a few times on a timer
// for a failure while online (a flaky network that reports online).
const failed = new Set<'hljs' | 'katex'>();
const RETRY_MS = [5_000, 30_000, 120_000];
let retries = 0;
let retryTimer: ReturnType<typeof setTimeout> | undefined;

/** Drops the failed loads and re-renders, so the next render loads again. */
function retryFailed() {
  clearTimeout(retryTimer);
  retryTimer = undefined;
  if (!failed.size) return;
  if (failed.has('hljs') && !hljs) hljsLoad = null;
  if (failed.has('katex') && !katex) katexLoad = null;
  failed.clear();
  libLoaded();
}

if (typeof window !== 'undefined') {
  window.addEventListener('online', () => {
    retries = 0;
    retryFailed();
  });
}

/**
 * A lazy chunk failed to load. After a deploy the old hashed chunks are gone,
 * but an offline phone fails the same way: build.chunkFailed decides whether
 * to offer a reload (and runs `retry` once where it cannot tell). Until a
 * retry succeeds, code and math stay plain text.
 */
async function libFailed(which: 'hljs' | 'katex', e: unknown, retry: () => Promise<void>) {
  console.error(`failed to load ${which === 'hljs' ? 'highlight.js' : 'KaTeX'}`, e);
  let deployed = false;
  try {
    deployed = await chunkFailed(retry);
  } catch {
    /* keep plain text */
  }
  if (which === 'hljs' ? hljs : katex) return; // the retry worked
  failed.add(which);
  // A new version is deployed: the reload banner is the way out.
  if (deployed || ui.updateAvailable) return;
  if (!retryTimer && retries < RETRY_MS.length && navigator.onLine !== false) {
    retryTimer = setTimeout(retryFailed, RETRY_MS[retries++]);
  }
}

// A module that resolved without its export throws here too.
function importHljs(): Promise<void> {
  return import('./highlight').then((m) => {
    if (!m?.default) throw new Error('highlight.js module is empty');
    hljs = m.default;
    libLoaded();
  });
}

function importKatex(): Promise<void> {
  return Promise.all([import('katex'), import('katex/dist/katex.min.css')]).then(([m]) => {
    if (!m?.default) throw new Error('KaTeX module is empty');
    katex = m.default;
    libLoaded();
  });
}

/**
 * Copying a selection that contains formulas puts their TeX source on the
 * clipboard ($...$, $$...$$ for display math; read from the MathML
 * annotation) instead of the rendered glyphs (one symbol per line, plus the
 * MathML text). Everything else is left to the browser's own copy, which
 * skips unselectable chrome (code headers, see app.css) and keeps the layout
 * of tables (tabs) and lists: each formula in the selection is swapped for
 * its TeX in place, the browser copies, and the formulas are restored before
 * the next frame paints. (KaTeX's copy-tex rebuilds the whole text from
 * textContent instead, which brings the chrome back and flattens tables.)
 *
 * A selection that starts or ends inside a formula grows to the whole
 * formula. Returns the function that restores the formulas, or null when the
 * selection holds none (nothing was changed).
 */
export function texForCopy(sel: Selection): (() => void) | null {
  if (sel.isCollapsed) return null;
  const undo: (() => void)[] = [];
  const done = new Set<Element>();
  const katexOf = (n: Node) => (n instanceof Element ? n : n.parentElement)?.closest('.katex');
  for (let i = 0; i < sel.rangeCount; i++) {
    const range = sel.getRangeAt(i);
    const start = katexOf(range.startContainer);
    if (start) range.setStartBefore(start);
    const end = katexOf(range.endContainer);
    if (end) range.setEndAfter(end);
    const c = range.commonAncestorContainer;
    const root = c instanceof Element ? c : c.parentElement;
    if (!root) continue;
    for (const k of root.querySelectorAll('.katex')) {
      // data-tex-copy: already swapped (a second copy, or listener, before the restore).
      if (done.has(k) || k.hasAttribute('data-tex-copy') || !range.intersectsNode(k)) continue;
      done.add(k);
      const tex = k.querySelector('annotation[encoding="application/x-tex"]')?.textContent;
      if (tex == null) continue;
      const d = k.closest('.katex-display') ? '$$' : '$';
      const hidden = [...k.children].filter((el): el is HTMLElement => el instanceof HTMLElement);
      const styles = hidden.map((el) => el.getAttribute('style'));
      // Attributes only (not el.style): Chromium may write an emptied
      // CSSOM declaration back as style="" after the restore.
      hidden.forEach((el, j) => el.setAttribute('style', (styles[j] ? styles[j] + ';' : '') + 'display:none !important'));
      const span = document.createElement('span');
      span.textContent = d + tex + d;
      k.prepend(span);
      k.setAttribute('data-tex-copy', '');
      undo.push(() => {
        span.remove();
        k.removeAttribute('data-tex-copy');
        hidden.forEach((el, j) => {
          const st = styles[j];
          if (st === null) el.removeAttribute('style');
          else el.setAttribute('style', st);
        });
      });
    }
  }
  if (!undo.length) return null;
  return () => {
    for (const f of undo) f();
  };
}

if (typeof document !== 'undefined') {
  document.addEventListener('copy', () => {
    const sel = document.getSelection();
    const restore = sel && texForCopy(sel);
    if (!restore) return;
    // The browser copies right after this event, in the same task; put the
    // formulas back before the next paint (rAF), or soon if no frame comes.
    let restored = false;
    const once = () => {
      if (restored) return;
      restored = true;
      restore();
    };
    requestAnimationFrame(once);
    setTimeout(once, 100);
  });
}

// The whole chain is caught: code and math then stay plain text.
function loadHljs(): Promise<void> {
  hljsLoad ??= importHljs().catch((e) => libFailed('hljs', e, importHljs));
  return hljsLoad;
}

function loadKatex(): Promise<void> {
  katexLoad ??= importKatex().catch((e) => libFailed('katex', e, importKatex));
  return katexLoad;
}

/**
 * Highlighted HTML for a code snippet outside Markdown (code execution
 * cards), or null while highlight.js loads (starting the load) or when the
 * language is unknown. hljs escapes the text. Read mdLibs.version in the
 * caller's derivation to re-run once the library arrives.
 */
export function highlightCode(code: string, language: string): string | null {
  if (!hljs) {
    void loadHljs();
    return null;
  }
  const lang = hljs.getLanguage(language) ? language : '';
  if (!lang) return null;
  const h = hljs;
  return memo(`c${lang}\u0000${code}`, () => h.highlight(code, { language: lang, ignoreIllegals: true }).value);
}

const HAS_FENCE = /^ {0,3}(?:`{3,}|~{3,})/m;
const HAS_MATH = /\$\$|\\\(|\\\[|\$(?!\s)[^$\n]+?(?<!\s)\$(?!\d)/;

/**
 * Starts loading the libraries the given texts need and waits for them, at
 * most `capMs`, so a conversation that is opened renders once with
 * highlighting/math instead of re-rendering when they arrive.
 */
export function preloadLibsFor(texts: string[], capMs = 500): Promise<void> {
  const loads: Promise<void>[] = [];
  if (!hljs && texts.some((t) => HAS_FENCE.test(t))) loads.push(loadHljs());
  if (!katex && texts.some((t) => HAS_MATH.test(t))) loads.push(loadKatex());
  if (loads.length === 0) return Promise.resolve();
  return Promise.race([Promise.all(loads).then(() => {}), new Promise<void>((r) => setTimeout(r, capMs))]);
}

/**
 * State of one renderMarkdown call. Trusted fragments (KaTeX output,
 * highlighted code blocks with their copy button) are produced by our own
 * code, not by the model. They are swapped in as unguessable placeholders
 * *after* DOMPurify ran with a strict profile, so the sanitizer can forbid
 * style/button/etc. for model-controlled HTML while KaTeX keeps its inline
 * styles. Calls save and restore the context, so they nest safely.
 */
interface RenderCtx {
  slots: string[];
  nonce: string;
  /** Rendering a message that is still streaming (see renderMarkdown). */
  streaming: boolean;
  sandboxFiles?: ReadonlyMap<string, AttachmentMeta>;
}
let ctx: RenderCtx = { slots: [], nonce: '', streaming: false };

function slot(html: string): string {
  ctx.slots.push(html);
  return `ZQ${ctx.nonce}X${ctx.slots.length - 1}QZ`;
}

function escapeHtml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]!);
}

function renderMath(tex: string, display: boolean): string {
  if (!katex) {
    loadKatex();
    const d = display ? '$$' : '$';
    const inner = `<span class="math-pending">${escapeHtml(d + tex + d)}</span>`;
    return display ? `<div class="math-block">${inner}</div>` : inner;
  }
  const k = katex;
  // trust:false (default) disables \href, \url, \includegraphics, \html*.
  // maxSize/maxExpand bound what a hostile formula can make KaTeX build.
  const html = memo(`m${display ? 1 : 0}\u0000${tex}`, () =>
    k.renderToString(tex, {
      displayMode: display,
      throwOnError: false,
      output: 'htmlAndMathml',
      trust: false,
      maxSize: 20,
      maxExpand: 1000,
    }),
  );
  return slot(display ? `<div class="math-block">${html}</div>` : html);
}

// Resolve only a provider path bound to a successfully stored attachment
// of this message. Never interpret an arbitrary sandbox URI as a web URL.
function sandboxFile(href: string): AttachmentMeta | undefined {
  if (!href.startsWith('sandbox:/')) return;
  const raw = href.slice('sandbox:'.length).replace(/^\/\/\//, '/');
  if (!raw.startsWith('/') || raw.startsWith('//') || /[?#]/.test(raw)) return;
  try {
    return ctx.sandboxFiles?.get(decodeURIComponent(raw));
  } catch {
    return undefined;
  }
}

/** data: images and same-origin URLs load; remote images (tracking pixels) become links. */
function isSafeImageSrc(src: string): boolean {
  const v = src.trim();
  if (/^data:image\//i.test(v)) return true;
  try {
    return new URL(v, location.href).origin === location.origin;
  } catch {
    return false;
  }
}

const wrapIcon =
  '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 6h18"/><path d="M3 12h15a3 3 0 1 1 0 6h-4"/><path d="m16 16-2 2 2 2"/><path d="M3 18h7"/></svg>';

const copyIcon =
  '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="14" height="14" x="8" y="8" rx="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/></svg>';

/** A fenced code token whose closing fence has not arrived yet. */
function isOpenFence(raw: string): boolean {
  const open = /^ {0,3}(`{3,}|~{3,})/.exec(raw);
  if (!open) return false; // indented code
  const lines = raw.replace(/\n+$/, '').split('\n');
  if (lines.length < 2) return true;
  const close = new RegExp(`^ {0,3}${open[1][0] === '`' ? '`' : '~'}{${open[1].length},}[ \t]*$`);
  return !close.test(lines[lines.length - 1]);
}

function renderCode(code: string, lang: string, open = false): string {
  const language = (lang.match(/^[\w+#.-]+/)?.[0] ?? '').toLowerCase();
  let body: string;
  if (open && ctx.streaming) {
    // Still streaming into this block: highlighting it again on every frame
    // is the expensive part, so show it plain until the fence closes.
    body = escapeHtml(code);
  } else if (hljs) {
    const h = hljs;
    body =
      language && h.getLanguage(language)
        ? memo(`c${language}\u0000${code}`, () => h.highlight(code, { language, ignoreIllegals: true }).value)
        : escapeHtml(code);
  } else {
    loadHljs();
    body = escapeHtml(code);
  }
  return slot(
    `<div class="code-block"><div class="code-header"><span class="code-lang">${escapeHtml(language || 'text')}</span>` +
    `<span class="code-actions">` +
    `<button type="button" class="code-btn" data-wrap-code aria-pressed="false" aria-label="코드 줄바꿈" data-tooltip="긴 줄 바꿈 (모든 코드)">${wrapIcon}</button>` +
    `<button type="button" class="code-btn" data-copy-code aria-label="코드 복사" data-tooltip="코드 복사">${copyIcon}<span>복사</span></button>` +
    `</span></div>` +
    `<pre><code class="hljs${language ? ' language-' + escapeHtml(language) : ''}">${body}</code></pre></div>`
  );
}

interface MathToken extends Tokens.Generic {
  text: string;
  display: boolean;
}

const mathBlock: TokenizerAndRendererExtension = {
  name: 'mathBlock',
  level: 'block',
  start(src) {
    const i = src.search(/\$\$|\\\[/);
    return i < 0 ? undefined : i;
  },
  tokenizer(src) {
    const m = /^\$\$([\s\S]+?)\$\$[^\S\n]*(?:\n|$)/.exec(src) ?? /^\\\[([\s\S]+?)\\\][^\S\n]*(?:\n|$)/.exec(src);
    if (m) return { type: 'mathBlock', raw: m[0], text: m[1].trim(), display: true } as MathToken;
    return undefined;
  },
  renderer(tok) {
    return renderMath((tok as MathToken).text, true);
  },
};

const mathInline: TokenizerAndRendererExtension = {
  name: 'mathInline',
  level: 'inline',
  start(src) {
    const i = src.search(/\$|\\\(/);
    return i < 0 ? undefined : i;
  },
  tokenizer(src) {
    let m = /^\$\$((?:\\.|[^\\$])+?)\$\$/.exec(src);
    if (m) return { type: 'mathInline', raw: m[0], text: m[1].trim(), display: true } as MathToken;
    // $...$: no space just inside the delimiters and no digit right after the
    // closing $, so "costs $5 and $10" stays text.
    m = /^\$(?!\s)((?:\\.|[^\\$\n])+?)(?<!\s)\$(?!\d)/.exec(src);
    if (m) return { type: 'mathInline', raw: m[0], text: m[1], display: false } as MathToken;
    m = /^\\\(([\s\S]+?)\\\)/.exec(src);
    if (m) return { type: 'mathInline', raw: m[0], text: m[1].trim(), display: false } as MathToken;
    return undefined;
  },
  renderer(tok) {
    const t = tok as MathToken;
    return renderMath(t.text, t.display);
  },
};

const marked = new Marked({
  gfm: true,
  breaks: false,
  async: false,
  extensions: [mathBlock, mathInline],
  walkTokens(token) {
    if (token.type === 'link') {
      const link = token as Tokens.Link;
      const file = sandboxFile(link.href);
      if (file) link.href = attachmentURL(file.id, true);
    }
  },
  renderer: {
    code(tok: Tokens.Code) {
      return renderCode(tok.text.replace(/\n$/, ''), tok.lang ?? '', isOpenFence(tok.raw));
    },
    image(tok: Tokens.Image) {
      const alt = escapeHtml(tok.text || '');
      const file = sandboxFile(tok.href || '');
      const preview = file && IMAGE_TYPES.includes(file.mime_type) && !!file.width && !!file.height;
      const src = file ? attachmentURL(file.id, !preview) : tok.href;
      const href = escapeHtml(src || '');
      if ((file ? preview : src) && isSafeImageSrc(src)) {
        return `<img src="${href}" alt="${alt}"${tok.title ? ` title="${escapeHtml(tok.title)}"` : ''} loading="lazy">`;
      }
      return `<a href="${href}" class="remote-image">${alt || href}</a>`;
    },
    checkbox(tok: Tokens.Checkbox) {
      return `<span class="task-box${tok.checked ? ' checked' : ''}" role="img" aria-label="${tok.checked ? '완료' : '미완료'}"></span> `;
    },
  },
});

marked.use(markdownRules);

const PURIFY_CONFIG = {
  FORBID_TAGS: [
    'style', 'form', 'input', 'button', 'textarea', 'select', 'iframe', 'object', 'embed',
    // Media would load remote URLs (tracking) or autoplay.
    'video', 'audio', 'source', 'track', 'picture',
  ],
  // data-tooltip*: model output must not create app tooltips (lib/tooltip.ts).
  FORBID_ATTR: ['style', 'poster', 'srcset', 'data-tooltip', 'data-tooltip-kbd', 'data-tooltip-side'],
  ADD_ATTR: ['target'],
};

// Model ids live in their own namespace, so model HTML can neither collide
// with app ids (e.g. tooltip descriptions referenced by aria-describedby)
// nor point app-side references at its own elements. References inside the
// model HTML and in-page links (#id) are rewritten alike, so they keep working.
const ID_PREFIX = 'user-content-';
const ID_REFS = ['aria-describedby', 'aria-labelledby', 'aria-controls', 'aria-owns', 'aria-details', 'aria-flowto', 'aria-activedescendant', 'aria-errormessage', 'for', 'headers', 'list'];
function namespaceIds(node: Element) {
  const id = node.getAttribute('id');
  if (id) node.setAttribute('id', ID_PREFIX + id);
  for (const a of ID_REFS) {
    const v = node.getAttribute(a);
    if (v) node.setAttribute(a, v.split(/\s+/).filter(Boolean).map((t) => ID_PREFIX + t).join(' '));
  }
  for (const a of ['href', 'usemap']) {
    const v = node.getAttribute(a);
    if (v && v.length > 1 && v.startsWith('#')) node.setAttribute(a, '#' + ID_PREFIX + v.slice(1));
  }
}

let hooked = false;
function purify(html: string): string {
  if (!hooked) {
    hooked = true;
    DOMPurify.addHook('afterSanitizeAttributes', (node) => {
      namespaceIds(node);
      const href = node.getAttribute('href');
      if (node.tagName === 'A' && href && !href.startsWith('#')) {
        node.setAttribute('target', '_blank');
        node.setAttribute('rel', 'noopener noreferrer');
      }
      // Raw <img> in model output: never auto-load remote URLs.
      if (node.tagName === 'IMG') {
        node.removeAttribute('srcset');
        const src = node.getAttribute('src') ?? '';
        if (!isSafeImageSrc(src)) {
          node.removeAttribute('src');
          if (!node.getAttribute('alt')) node.setAttribute('alt', '[외부 이미지 차단됨]');
        }
      }
    });
  }
  return DOMPurify.sanitize(html, PURIFY_CONFIG) as string;
}

/**
 * Renders markdown to sanitized HTML. Read mdLibs.version to re-render after
 * lazy loads. `streaming`: the text is still growing (an unclosed code
 * fence is shown without highlighting).
 */
export function renderMarkdown(src: string, opts: { streaming?: boolean; sandboxFiles?: ReadonlyMap<string, AttachmentMeta> } = {}): string {
  const prev = ctx;
  const c: RenderCtx = {
    slots: [],
    nonce: Math.random().toString(36).slice(2, 12) + Date.now().toString(36),
    streaming: !!opts.streaming,
    sandboxFiles: opts.sandboxFiles,
  };
  ctx = c;
  try {
    const html = (marked.parse(src) as string)
      .replace(/<table(?=[\s>])[^<>]*>/gi, '<div class="table-wrap">$&')
      .replace(/<\/table\s*>/gi, '$&</div>');
    const clean = purify(html);
    const re = new RegExp(`ZQ${c.nonce}X(\\d+)QZ`, 'g');
    return clean.replace(re, (_, i: string) => c.slots[Number(i)] ?? '');
  } finally {
    ctx = prev;
  }
}

/**
 * Renders one piece of a message (see splitBlocks), cached across messages
 * and re-renders by library version and text. A piece that is still
 * streaming is not cached (it changes every frame).
 */
export function renderBlock(text: string, streaming = false, sandboxFiles?: ReadonlyMap<string, AttachmentMeta>): string {
  if (streaming) return renderMarkdown(text, { streaming: true, sandboxFiles });
  // The same Markdown in another answer may resolve to a different file.
  // Include only the bindings needed by blocks containing sandbox links.
  const refs = text.includes('sandbox:') && sandboxFiles?.size
    ? JSON.stringify([...sandboxFiles].map(([path, a]) => [path, attachmentURL(a.id), a.mime_type, a.width, a.height]))
    : '';
  const key = mdLibs.version + '\u0000' + refs + '\u0000' + text;
  let html = blockCache.get(key);
  if (html === undefined) {
    html = renderMarkdown(text, { sandboxFiles });
    blockCache.set(key, html);
  }
  return html;
}
