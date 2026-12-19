import { describe, expect, it } from 'vitest';
import { parse, stripBase, withBase } from './router.svelte';

describe('router parse', () => {
  it('parses conversation paths (lowercasing the id)', () => {
    expect(parse('/c/0D3C6A9E-1234-4abc-9def-0123456789ab')).toEqual({ name: 'conversation', id: '0d3c6a9e-1234-4abc-9def-0123456789ab' });
    expect(parse('/c/0d3c6a9e-1234-4abc-9def-0123456789ab/')).toEqual({ name: 'conversation', id: '0d3c6a9e-1234-4abc-9def-0123456789ab' });
  });
  it('maps anything else to home', () => {
    for (const p of ['/', '/c/', '/c/not-a-uuid', '/c/0d3c6a9e-1234-4abc-9def-0123456789ab/x', '/settings', '/shares/x']) {
      expect(parse(p)).toEqual({ name: 'home' });
    }
  });
  it('parses the owner share routes', () => {
    expect(parse('/shares')).toEqual({ name: 'shares' });
    expect(parse('/shares/templates')).toEqual({ name: 'shares', tab: 'templates' });
    expect(parse('/shares/audit/')).toEqual({ name: 'shares', tab: 'audit' });
    expect(parse('/shares/0D3C6A9E-1234-4abc-9def-0123456789ab')).toEqual({ name: 'share', id: '0d3c6a9e-1234-4abc-9def-0123456789ab' });
  });
  it('has no share routes in guest mode', () => {
    expect(parse('/shares', false)).toEqual({ name: 'home' });
    expect(parse('/shares/0d3c6a9e-1234-4abc-9def-0123456789ab', false)).toEqual({ name: 'home' });
  });
});

describe('route base (guest /s/{lid})', () => {
  const base = '/s/abcdefghijk2';
  it('prefixes and strips the base', () => {
    expect(withBase('/', base)).toBe(base);
    expect(withBase('/c/x', base)).toBe(base + '/c/x');
    expect(withBase('/c/x', '')).toBe('/c/x');
    expect(stripBase(base, base)).toBe('/');
    expect(stripBase(base + '/', base)).toBe('/');
    expect(stripBase(base + '/c/x', base)).toBe('/c/x');
    expect(stripBase('/s/other/c/x', base)).toBeNull();
    expect(stripBase('/c/x', '')).toBe('/c/x');
  });
});

describe('mode bootstrap order', () => {
  it('an invalid share path stays a guest path (never normalised into the owner app)', async () => {
    const { vi } = await import('vitest');
    history.replaceState(null, '', '/s/notalinkid#x');
    vi.resetModules();
    const { mode } = await import('./mode.svelte');
    await import('./router.svelte');
    expect(mode.guest).toBe(true);
    expect(mode.lid).toBe('');
    expect(location.pathname).toBe('/s/notalinkid');
    history.replaceState(null, '', '/');
  });

  it('a valid share path keeps its base and normalises unknown subpaths to it', async () => {
    const { vi } = await import('vitest');
    history.replaceState(null, '', '/s/abcdefghijk2/whatever');
    vi.resetModules();
    const { mode } = await import('./mode.svelte');
    const { router } = await import('./router.svelte');
    expect(mode.lid).toBe('abcdefghijk2');
    expect(location.pathname).toBe('/s/abcdefghijk2');
    router.navigate('/c/0d3c6a9e-1234-4abc-9def-0123456789ab');
    expect(location.pathname).toBe('/s/abcdefghijk2/c/0d3c6a9e-1234-4abc-9def-0123456789ab');
    expect(router.route).toEqual({ name: 'conversation', id: '0d3c6a9e-1234-4abc-9def-0123456789ab' });
    history.replaceState(null, '', '/');
  });

  it('owner share routes survive the normalisation', async () => {
    const { vi } = await import('vitest');
    history.replaceState(null, '', '/shares/templates');
    vi.resetModules();
    const { router } = await import('./router.svelte');
    expect(location.pathname).toBe('/shares/templates');
    expect(router.route).toEqual({ name: 'shares', tab: 'templates' });
    history.replaceState(null, '', '/');
  });
});
