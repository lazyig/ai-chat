// web/public/share-init.js (design 1.4): moves the #secret of /s/ paths into
// window.__aichatShareSecret and erases it from the URL and history entry.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';

const src = readFileSync(resolve(import.meta.dirname, '../../../public/share-init.js'), 'utf8');
const run = () => new Function(src)();
const w = window as Window & { __aichatShareSecret?: string };

afterEach(() => {
  delete w.__aichatShareSecret;
  history.replaceState(null, '', '/');
  vi.restoreAllMocks();
});

describe('share-init.js', () => {
  it('captures the fragment of a share path and erases it from the URL', () => {
    const secret = 'AbC-_0123456789abcdefghijklmnopqrstuvwxyzAB';
    history.replaceState(null, '', `/s/abcdefghijk2?x=1#${secret}`);
    const spy = vi.spyOn(history, 'replaceState');
    run();
    expect(w.__aichatShareSecret).toBe(secret);
    expect(location.hash).toBe('');
    expect(location.href).not.toContain('#');
    expect(location.href).not.toContain(secret);
    expect(location.pathname).toBe('/s/abcdefghijk2');
    expect(location.search).toBe('?x=1');
    // The current entry is replaced (no history entry keeps the secret).
    expect(spy).toHaveBeenCalledWith(null, '', '/s/abcdefghijk2?x=1');
  });

  it('erases an empty fragment without setting a secret', () => {
    history.replaceState(null, '', '/s/abcdefghijk2#');
    run();
    expect(w.__aichatShareSecret).toBeUndefined();
    expect(location.href).not.toContain('#');
  });

  it('works on conversation paths of a link', () => {
    history.replaceState(null, '', '/s/abcdefghijk2/c/0d3c6a9e-1234-4abc-9def-0123456789ab#sekret');
    run();
    expect(w.__aichatShareSecret).toBe('sekret');
    expect(location.pathname).toBe('/s/abcdefghijk2/c/0d3c6a9e-1234-4abc-9def-0123456789ab');
    expect(location.hash).toBe('');
  });

  it('does nothing outside /s/', () => {
    for (const p of ['/', '/c/0d3c6a9e-1234-4abc-9def-0123456789ab', '/shares', '/settings']) {
      history.replaceState(null, '', p + '#keep');
      const spy = vi.spyOn(history, 'replaceState');
      run();
      expect(spy).not.toHaveBeenCalled();
      expect(w.__aichatShareSecret).toBeUndefined();
      expect(location.hash).toBe('#keep');
      spy.mockRestore();
    }
  });

  it('captures a fragment pasted into the same tab (hashchange, no reload) and tells the app', () => {
    history.replaceState(null, '', '/s/abcdefghijk2');
    run();
    let told = 0;
    const on = () => told++;
    window.addEventListener('aichat:share-secret', on);
    history.replaceState(null, '', '/s/abcdefghijk2#later-secret');
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    window.removeEventListener('aichat:share-secret', on);
    expect(w.__aichatShareSecret).toBe('later-secret');
    expect(location.href).not.toContain('#');
    expect(told).toBe(1);
  });

  it('is the first script of index.html (before theme-init and the app)', () => {
    const html = readFileSync(resolve(import.meta.dirname, '../../../index.html'), 'utf8');
    const scripts = [...html.matchAll(/<script\b[^>]*>/g)].map((m) => m[0]);
    expect(scripts[0]).toContain('src="/share-init.js"');
    expect(scripts.slice(1).some((s) => s.includes('/theme-init.js'))).toBe(true);
    // No inline scripts (CSP script-src 'self').
    expect(html).not.toMatch(/<script(?![^>]*\bsrc=)[^>]*>/);
  });
});
