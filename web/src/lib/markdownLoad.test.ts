// Lazy library loads: a failed chunk (offline phone, deploy) keeps code as
// plain text, asks chunkFailed whether to offer a reload, and is
// retried once the browser is back online (not cached as a failure).
import { afterEach, describe, expect, it, vi } from 'vitest';

const st = vi.hoisted(() => ({ fail: true, chunkFailed: 0, deployed: false }));

vi.mock('./highlight', async (orig) => {
  const real = (await orig()) as { default: unknown };
  return {
    get default() {
      if (st.fail) throw new Error('Failed to fetch dynamically imported module');
      return real.default;
    },
  };
});

vi.mock('./chunkFailed', () => ({
  chunkFailed: async (retry?: () => Promise<unknown>) => {
    st.chunkFailed++;
    if (st.deployed) return true;
    // Like the real chunkFailed offline: no retry, no banner.
    void retry;
    return false;
  },
}));

const { codeWrap, mdLibs, preloadLibsFor, renderMarkdown, setCodeWrap } = await import('./markdown.svelte');

const code = '```js\nconst a = 1;\n```';
const flush = () => new Promise((r) => setTimeout(r, 0));

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('lazy highlight.js load', () => {
  it('a failure offline stays plain text, then loads again when back online', async () => {
    vi.stubGlobal('navigator', { ...navigator, onLine: false });
    await preloadLibsFor([code], 1000);
    await flush();
    expect(st.chunkFailed).toBe(1);
    expect(renderMarkdown(code)).not.toContain('hljs-keyword');
    // Rendering again does not hammer the network while still offline.
    renderMarkdown(code);
    await flush();
    expect(st.chunkFailed).toBe(1);

    st.fail = false;
    vi.stubGlobal('navigator', { ...navigator, onLine: true });
    const v = mdLibs.version;
    window.dispatchEvent(new Event('online'));
    expect(mdLibs.version).toBeGreaterThan(v); // components re-render
    await preloadLibsFor([code], 1000);
    expect(renderMarkdown(code)).toContain('hljs-keyword');
  });
});

describe('code wrap preference', () => {
  it('is remembered in localStorage', () => {
    setCodeWrap(true);
    expect(codeWrap.on).toBe(true);
    expect(localStorage.getItem('code-wrap')).toBe('1');
    setCodeWrap(false);
    expect(codeWrap.on).toBe(false);
    expect(localStorage.getItem('code-wrap')).toBe('0');
  });

  it('is not baked into the rendered HTML', () => {
    setCodeWrap(true);
    const html = renderMarkdown('```txt\nx\n```');
    expect(html).toContain('aria-pressed="false"');
    expect(html).not.toMatch(/class="[^"]*\bwrap-code/);
    setCodeWrap(false);
  });
});
