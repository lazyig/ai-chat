// "응답 복사" of a message: the whole answer as Markdown (text/plain) and,
// where the browser allows it, as rich text (text/html) for editors that
// paste formatting. The HTML comes from the page's own sanitizing renderer.
import { renderMarkdown } from './markdown.svelte';
import { answerMarkdown } from './parts';
import { copyText } from './state/ui.svelte';
import type { Message } from './types';

/**
 * Rich-text HTML of `markdown` for the clipboard: the sanitized render
 * without the page's chrome (code block headers and buttons), formulas as
 * their TeX source (KaTeX markup needs the page's CSS), and no classes or
 * data/ARIA attributes.
 */
export function clipboardHTML(markdown: string): string {
  const doc = new DOMParser().parseFromString('<!doctype html><body>' + renderMarkdown(markdown) + '</body>', 'text/html');
  const body = doc.body;
  for (const el of body.querySelectorAll('.code-header, button, svg')) el.remove();
  for (const el of body.querySelectorAll('.katex')) {
    const tex = el.querySelector('annotation[encoding="application/x-tex"]')?.textContent ?? el.textContent ?? '';
    const d = el.closest('.math-block') ? '$$' : '$';
    el.replaceWith(doc.createTextNode(d + tex + d));
  }
  for (const el of body.querySelectorAll('*')) {
    for (const a of [...el.attributes]) {
      if (a.name === 'class' || a.name === 'style' || a.name === 'tabindex' || a.name.startsWith('data-') || a.name.startsWith('aria-')) el.removeAttribute(a.name);
    }
  }
  return body.innerHTML;
}

/** Copies message `m` (see answerMarkdown); assistant answers also as rich text. Returns whether it worked. */
export async function copyAnswer(m: Pick<Message, 'role' | 'content' | 'parts' | 'attachments'>): Promise<boolean> {
  const text = answerMarkdown(m);
  if (m.role === 'assistant' && typeof ClipboardItem !== 'undefined' && navigator.clipboard?.write) {
    try {
      const html = clipboardHTML(text);
      await navigator.clipboard.write([
        new ClipboardItem({
          'text/plain': new Blob([text], { type: 'text/plain' }),
          'text/html': new Blob([html], { type: 'text/html' }),
        }),
      ]);
      return true;
    } catch {
      /* not allowed (or no rich clipboard): plain text below */
    }
  }
  return copyText(text);
}
