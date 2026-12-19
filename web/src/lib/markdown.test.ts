import { describe, expect, it, beforeAll } from 'vitest';
import { LRU, preloadLibsFor, renderMarkdown, texForCopy } from './markdown.svelte';

// ---- renderMarkdown: sanitizer corpus ----

function dom(html: string): HTMLElement {
  const div = document.createElement('div');
  div.innerHTML = html;
  return div;
}

function assertSafe(root: HTMLElement) {
  for (const el of root.querySelectorAll('*')) {
    for (const a of Array.from(el.attributes)) {
      expect(a.name.startsWith('on'), `${el.tagName} has ${a.name}`).toBe(false);
      if (a.name === 'href' || a.name === 'src' || a.name === 'xlink:href' || a.name === 'action') {
        expect(/^\s*(javascript|vbscript|data:text)/i.test(a.value), `${el.tagName} ${a.name}=${a.value}`).toBe(false);
      }
    }
  }
  expect(root.querySelector('script, iframe, object, embed, form, input, style, video, audio, source, track, picture')).toBeNull();
}

describe('renderMarkdown sanitizer', () => {
  beforeAll(async () => {
    await preloadLibsFor(['$x$', '```js\nx\n```'], 10_000);
  });

  it('drops javascript: and data: links', () => {
    for (const src of ['[x](javascript:alert(1))', '[x](JaVaScRiPt:alert(1))', '<a href="javascript:alert(1)">x</a>', '[x](data:text/html,<script>alert(1)</script>)', '<a href="data:text/html;base64,PHNjcmlwdD4=">x</a>']) {
      const root = dom(renderMarkdown(src));
      assertSafe(root);
      for (const a of root.querySelectorAll('a')) expect(a.getAttribute('href') ?? '').not.toMatch(/^(javascript|data):/i);
    }
  });

  it('strips event handlers and blocks remote images', () => {
    const root = dom(renderMarkdown('<img src="https://evil.example/p.gif" onerror="alert(1)">\n\n![t](https://evil.example/x.png)\n\n<img src=x onerror=alert(1)>'));
    assertSafe(root);
    for (const img of root.querySelectorAll('img')) {
      const src = img.getAttribute('src');
      if (src) expect(new URL(src, location.href).origin).toBe(location.origin);
    }
    const link = root.querySelector('a.remote-image');
    expect(link?.getAttribute('href')).toBe('https://evil.example/x.png');
  });

  it('removes media elements, poster and srcset', () => {
    const root = dom(renderMarkdown('<video poster="https://evil.example/p.jpg" src="https://evil.example/v.mp4" autoplay></video>\n<audio src="https://e.example/a.mp3"></audio>\n<picture><source srcset="https://e.example/s.png"><img srcset="https://e.example/a.png 2x" src="/ok.png"></picture>'));
    assertSafe(root);
    expect(root.innerHTML).not.toContain('poster');
    expect(root.innerHTML).not.toContain('srcset');
  });

  it('strips raw buttons that mimic code-block controls', () => {
    const root = dom(renderMarkdown('<button data-copy-code>copy</button>\n\n```js\nlet a = 1;\n```'));
    expect(root.querySelectorAll('button[data-copy-code]').length).toBe(1);
    expect(root.querySelector('.code-block button[data-copy-code]')).not.toBeNull();
  });

  it('strips app tooltip attributes from model HTML but keeps them on code-block buttons', () => {
    const root = dom(renderMarkdown('<span data-tooltip="fake" data-tooltip-kbd="X" data-tooltip-side="left" data-x="ok">hi</span>\n\n```js\nx\n```'));
    const span = root.querySelector('span[data-x]')!;
    expect(span.hasAttribute('data-tooltip')).toBe(false);
    expect(span.hasAttribute('data-tooltip-kbd')).toBe(false);
    expect(span.hasAttribute('data-tooltip-side')).toBe(false);
    expect(root.querySelector('.code-block button[data-copy-code]')!.getAttribute('data-tooltip')).toBe('코드 복사');
    expect(root.querySelector('.code-block button[data-wrap-code]')!.getAttribute('data-tooltip')).toBe('긴 줄 바꿈 (모든 코드)');
  });

  it('namespaces model ids and their references; in-page links keep working', () => {
    const root = dom(renderMarkdown('<span id="app-tooltip">fake</span> <a href="#note">to note</a> <span aria-describedby="note x">d</span> <label for="note">l</label>\n\n<p id="note">n</p>'));
    expect(root.querySelector('#app-tooltip')).toBeNull();
    expect(root.querySelector('#user-content-app-tooltip')).not.toBeNull();
    const a = root.querySelector('a')!;
    expect(a.getAttribute('href')).toBe('#user-content-note');
    expect(a.hasAttribute('target')).toBe(false); // in-page, not a new tab
    expect(root.querySelector(a.getAttribute('href')!)?.textContent).toBe('n');
    expect(root.querySelector('span[aria-describedby]')!.getAttribute('aria-describedby')).toBe('user-content-note user-content-x');
    expect(root.querySelector('label')!.getAttribute('for')).toBe('user-content-note');
  });

  it('does not expand forged placeholders', () => {
    const forged = 'ZQabcdefX0QZ and ZQX0QZ';
    const html = renderMarkdown(forged + '\n\n```js\nx\n```');
    expect(html).toContain('ZQabcdefX0QZ');
    expect(dom(html).querySelectorAll('.code-block').length).toBe(1);
  });

  it('keeps KaTeX \\href and \\url inert', () => {
    const root = dom(renderMarkdown('$\\href{javascript:alert(1)}{x}$ and $$\\url{javascript:alert(2)}$$'));
    assertSafe(root);
    for (const a of root.querySelectorAll('a')) expect(a.getAttribute('href') ?? '').not.toMatch(/javascript/i);
    expect(root.querySelector('.katex')).not.toBeNull();
  });

  it('opens links in a new tab without opener', () => {
    const root = dom(renderMarkdown('[site](https://example.com) <a href="https://e.example" target="_self" rel="opener">raw</a>'));
    const links = root.querySelectorAll('a');
    expect(links.length).toBe(2);
    for (const a of links) {
      expect(a.getAttribute('target')).toBe('_blank');
      expect(a.getAttribute('rel')).toBe('noopener noreferrer');
    }
  });

  it('highlights code once hljs is loaded', () => {
    const root = dom(renderMarkdown('```js\nconst a = 1;\n```'));
    expect(root.querySelector('.hljs-keyword')).not.toBeNull();
  });

  it('is re-entrant (nested renders keep their own slots)', () => {
    const a = renderMarkdown('```js\nx\n```');
    const b = renderMarkdown('$y$ ```js\nx\n```');
    expect(dom(a).querySelectorAll('.code-block').length).toBe(1);
    expect(b).toContain('katex');
  });
});

describe('texForCopy', () => {
  beforeAll(async () => {
    await preloadLibsFor(['$x$'], 10_000);
  });

  function mount(md: string): HTMLElement {
    const root = document.createElement('div');
    root.className = 'markdown';
    root.innerHTML = renderMarkdown(md);
    document.body.replaceChildren(root);
    return root;
  }
  function select(r: Range): Selection {
    const sel = document.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(r);
    return sel;
  }
  // What the copy sees: the inserted TeX, not the (hidden) KaTeX children.
  const visibleText = (n: Node): string =>
    [...n.childNodes]
      .map((c) => (c.nodeType === Node.TEXT_NODE ? c.textContent : c instanceof HTMLElement && /display:\s*none/.test(c.getAttribute('style') ?? '') ? '' : visibleText(c)))
      .join('');

  it('leaves selections without formulas alone', () => {
    const root = mount('plain text\n\n```js\nx\n```');
    const r = document.createRange();
    r.selectNodeContents(root);
    const before = root.innerHTML;
    expect(texForCopy(select(r))).toBeNull();
    expect(root.innerHTML).toBe(before);
  });

  it('swaps each formula in the selection for its TeX, then restores it', () => {
    const root = mount('Inline $E=mc^2$ here.\n\n$$\\frac{1}{3}$$\n\n| a | b |\n|---|---|\n| 1 | $x$ |\n\nafter $y$');
    const before = root.innerHTML;
    const r = document.createRange();
    r.setStartBefore(root.querySelector('p')!);
    r.setEndAfter(root.querySelector('.table-wrap')!);
    const restore = texForCopy(select(r))!;
    expect(restore).toBeTypeOf('function');
    const text = visibleText(root);
    expect(text).toContain('Inline $E=mc^2$ here.');
    expect(text).toContain('$$\\frac{1}{3}$$');
    expect(text).toContain('$x$');
    // Outside the selection: untouched (still the rendered formula).
    expect(text).not.toContain('$y$');
    // The code header etc. are not rebuilt by hand: the rest of the DOM is as it was.
    expect(root.querySelector('table')).not.toBeNull();
    // A second pass before the restore (another copy) changes nothing.
    expect(texForCopy(document.getSelection()!)).toBeNull();
    restore();
    expect(root.innerHTML).toBe(before);
  });

  it('grows a selection inside a formula to the whole formula', () => {
    const root = mount('a $E=mc^2$ b');
    const k = root.querySelector('.katex')!;
    const text = [...k.querySelectorAll('.katex-html *')].map((e) => e.firstChild).filter((n): n is Text => n?.nodeType === Node.TEXT_NODE);
    const r = document.createRange();
    r.setStart(text[0], 0);
    r.setEnd(text[1], 1);
    const sel = select(r);
    const restore = texForCopy(sel)!;
    expect(visibleText(sel.getRangeAt(0).cloneContents())).toBe('$E=mc^2$');
    restore();
    expect(k.querySelector(':scope > span:not([class])')).toBeNull();
    expect(k.querySelector(':scope > [style]')).toBeNull();
  });
});

describe('LRU', () => {
  it('evicts the least recently used entries by size', () => {
    const c = new LRU(10);
    c.set('a', '1234'); // 5
    c.set('b', '1234'); // 10
    c.get('a');
    c.set('c', '12'); // over: evict b
    expect(c.get('b')).toBeUndefined();
    expect(c.get('a')).toBe('1234');
    expect(c.get('c')).toBe('12');
    expect(c.size).toBeLessThanOrEqual(10);
  });
});
