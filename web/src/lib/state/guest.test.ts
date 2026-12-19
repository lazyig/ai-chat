// Guest mode bootstrap (design 8.1) with fetch mocked: the secret is taken
// once and deleted, exchanged (G1), the session read (G3), and every error
// code ends on its terminal state, never the owner login.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiError, json, mockFetch, type Handler, type Req } from '../../test/fetchMock';
import { guestHooks, mode } from '../mode.svelte';
import { apiPath, api } from '../api';
import { guest, takeSecret } from './guest.svelte';
import { ui } from './ui.svelte';
import { storageKey } from '../storage';
import type { GuestMe } from '../share/types';

const LID = 'abcdefghijk2';
const SECRET = 'AbC-_0123456789abcdefghijklmnopqrstuvwxyzAB';
const w = window as Window & { __aichatShareSecret?: string };

const me = (over: Partial<GuestMe> = {}): GuestMe => ({
  link: { id: LID, label: '스터디', welcome: '환영합니다', expires_at: null },
  session: { display_name: '', created_at: '2026-10-26T00:00:00Z', expires_at: '2026-11-25T00:00:00Z' },
  policy: {
    guest_can_choose_model: true, regenerate: true, edit: true, delete_conversations: true,
    max_message_chars: 20000, max_attachments_per_message: 5, max_output_tokens: 4096,
    features: { attachments: true, attachment_types: ['image'], web_search: true, web_fetch: true, code_execution: true, show_thinking: true, max_effort: 'high' },
  },
  quota: { session: { turns: { used: 1, limit: 40 } }, link: { turns: { used: 5, limit: 200 } }, expires_at: null, exhausted: null },
  build: 'dev',
  ...over,
});

const base = `/api/guest/${LID}`;
let log: Req[];
let setHandler: (h: Handler) => void;

/** Routes: G1, G3 and the lists loaded on ready. */
function routes(over: Partial<Record<string, () => Response>> = {}): Handler {
  return (req) => {
    const key = `${req.method} ${req.url.split('?')[0]}`;
    if (over[key]) return over[key]!();
    switch (key) {
      case `POST ${base}/session`:
        return json(201, { link: me().link, session: me().session });
      case `GET ${base}/me`:
        return json(200, me());
      case `GET ${base}/models`:
        return json(200, { providers: [], default: { provider: '', model: '' } });
      case `GET ${base}/conversations`:
        return json(200, { conversations: [], next_cursor: null });
      case `GET ${base}/quota`:
        return json(200, me().quota);
    }
    return json(404, { error: 'x', code: 'not_found' });
  };
}

beforeEach(() => {
  guest.reset();
  mode.setGuest(LID);
  ui.authExpired = false;
  ui.toasts = [];
  const m = mockFetch(routes());
  log = m.requests;
  setHandler = m.set;
});
afterEach(() => {
  vi.unstubAllGlobals();
  delete w.__aichatShareSecret;
});

const urls = () => log.map((r) => `${r.method} ${r.url.split('?')[0]}`);

describe('takeSecret', () => {
  it('reads the captured secret once and deletes it', () => {
    w.__aichatShareSecret = SECRET;
    expect(takeSecret()).toBe(SECRET);
    expect('__aichatShareSecret' in w).toBe(false);
    expect(takeSecret()).toBeNull();
  });
});

describe('guest bootstrap', () => {
  it('exchanges the secret, reads /me and becomes ready on the guest API base', async () => {
    w.__aichatShareSecret = SECRET;
    await guest.start();
    expect('__aichatShareSecret' in w).toBe(false);
    expect(guest.phase).toBe('ready');
    expect(mode.terminal).toBeNull();
    expect(urls().slice(0, 2)).toEqual([`POST ${base}/session`, `GET ${base}/me`]);
    const g1 = log[0];
    expect(g1.body).toEqual({ secret: SECRET });
    // Same CSRF header as the owner API.
    expect(g1.headers['content-type']).toBe('application/json');
    expect(mode.policy?.guest_can_choose_model).toBe(true);
    expect(mode.welcome).toBe('환영합니다');
    expect(mode.label).toBe('스터디');
    expect(mode.quota?.link.turns).toEqual({ used: 5, limit: 200 });
    // Chat API calls now go to the guest base.
    expect(apiPath('/models')).toBe(`${base}/models`);
    await vi.waitFor(() => expect(urls()).toContain(`GET ${base}/models`));
    expect(urls()).toContain(`GET ${base}/conversations`);
    expect(urls().some((u) => u.includes(' /api/models') || u.includes(' /api/conversations'))).toBe(false);
    // The secret never reaches anything but the exchange body.
    expect(log.slice(1).some((r) => JSON.stringify(r).includes(SECRET))).toBe(false);
  });

  it('reuses the cookie session when opened without a secret', async () => {
    await guest.start();
    expect(guest.phase).toBe('ready');
    expect(urls()[0]).toBe(`GET ${base}/me`);
  });

  it.each([
    ['link_not_found', 404, 'link_not_found'],
    ['link_expired', 410, 'link_expired'],
    ['link_revoked', 403, 'link_revoked'],
    ['share_disabled', 403, 'share_disabled'],
    ['share_unavailable', 404, 'share_unavailable'],
  ])('G1 %s ends on its terminal page', async (code, status, terminal) => {
    w.__aichatShareSecret = SECRET;
    setHandler(routes({ [`POST ${base}/session`]: () => apiError(status, code, code === 'link_expired' ? { expired_at: '2026-10-01T00:00:00Z' } : undefined) }));
    await guest.start();
    expect(mode.terminal).toBe(terminal);
    expect(guest.phase).not.toBe('ready');
    expect(urls()).toEqual([`POST ${base}/session`]); // no /me, no owner API
    if (code === 'link_expired') expect(mode.terminalDetail.expired_at).toBe('2026-10-01T00:00:00Z');
    expect(ui.authExpired).toBe(false);
  });

  it('G1 quota_exhausted (sessions) shows the user limit page', async () => {
    w.__aichatShareSecret = SECRET;
    setHandler(routes({ [`POST ${base}/session`]: () => apiError(403, 'quota_exhausted', { scope: 'link', metric: 'sessions' }) }));
    await guest.start();
    expect(mode.terminal).toBe('sessions_exhausted');
  });

  it('G1 rate_limited waits and retries with the secret kept in memory only', async () => {
    w.__aichatShareSecret = SECRET;
    let first = true;
    setHandler(
      routes({
        [`POST ${base}/session`]: () => {
          if (first) {
            first = false;
            return apiError(429, 'rate_limited', { scope: 'ip', retry_after: 30 }, { 'Retry-After': '30' });
          }
          return json(200, { link: me().link, session: me().session });
        },
      }),
    );
    const t0 = Date.now();
    await guest.start();
    expect(guest.phase).toBe('retry');
    expect(guest.retryUntil).toBeGreaterThanOrEqual(t0 + 29_000);
    expect('__aichatShareSecret' in w).toBe(false);
    guest.retry();
    await vi.waitFor(() => expect(guest.phase).toBe('ready'));
    expect(log.filter((r) => r.url.endsWith('/session')).map((r) => r.body)).toEqual([{ secret: SECRET }, { secret: SECRET }]);
  });

  it('a rate limit retries once by itself when the countdown ends', async () => {
    w.__aichatShareSecret = SECRET;
    let first = true;
    setHandler(
      routes({
        [`POST ${base}/session`]: () => {
          if (first) {
            first = false;
            return apiError(429, 'rate_limited', { scope: 'ip', retry_after: 1 }, { 'Retry-After': '1' });
          }
          return json(200, { link: me().link, session: me().session });
        },
      }),
    );
    await guest.start();
    expect(guest.phase).toBe('retry');
    expect(guest.retryScope).toBe('ip');
    await vi.waitFor(() => expect(guest.phase).toBe('ready'), { timeout: 3000 });
    expect(log.filter((r) => r.url.endsWith('/session'))).toHaveLength(2);
  });

  it('a network error offers a retry', async () => {
    let fail = true;
    setHandler((req) => {
      if (fail) {
        fail = false;
        throw new TypeError('Failed to fetch');
      }
      return routes()(req);
    });
    await guest.start();
    expect(guest.phase).toBe('error');
    guest.retry();
    await vi.waitFor(() => expect(guest.phase).toBe('ready'));
  });

  it.each([
    ['guest_session_required', 401],
    ['session_revoked', 403],
  ])('G3 %s without a secret ends on its terminal page', async (code, status) => {
    setHandler(routes({ [`GET ${base}/me`]: () => apiError(status, code) }));
    await guest.start();
    expect(mode.terminal).toBe(code);
    expect(ui.authExpired).toBe(false);
  });

  it('a malformed secret is never sent', async () => {
    w.__aichatShareSecret = 'bad secret!';
    await guest.start();
    expect(mode.terminal).toBe('link_not_found');
    expect(log).toHaveLength(0);
  });

  it('an invalid link path is "not found" without any request', async () => {
    mode.setGuest('');
    mode.guest = true;
    await guest.start();
    expect(mode.terminal).toBe('link_not_found');
    expect(log).toHaveLength(0);
  });

  it('a non-app answer (redirect to a login page) never falls back to the owner login', async () => {
    setHandler(() => new Response('<html>login</html>', { status: 200, headers: { 'Content-Type': 'text/html' } }));
    await guest.start();
    expect(mode.terminal).toBe('share_unavailable');
    expect(ui.authExpired).toBe(false);
  });
});

describe('reopen in the same tab', () => {
  it('a new secret leaves the terminal page and exchanges again', async () => {
    setHandler(routes({ [`GET ${base}/me`]: () => apiError(401, 'guest_session_required') }));
    await guest.start();
    expect(mode.terminal).toBe('guest_session_required');
    setHandler(routes());
    w.__aichatShareSecret = SECRET;
    window.dispatchEvent(new Event('aichat:share-secret'));
    await vi.waitFor(() => expect(guest.phase).toBe('ready'));
    expect(mode.terminal).toBeNull();
    expect(log.find((r) => r.url === `${base}/session`)?.body).toEqual({ secret: SECRET });
    expect('__aichatShareSecret' in w).toBe(false);
  });

  it('a malformed new secret is "not found" without a request', async () => {
    await guest.start();
    const n = log.length;
    w.__aichatShareSecret = 'no good!';
    guest.reopen();
    expect(mode.terminal).toBe('link_not_found');
    expect(log.length).toBe(n);
  });
});

describe('after ready', () => {
  it('any guest API error with a terminal code switches to the terminal page', async () => {
    await guest.start();
    setHandler(routes({ [`GET ${base}/conversations`]: () => apiError(403, 'link_revoked') }));
    await expect(api.listConversations()).rejects.toThrow();
    expect(mode.terminal).toBe('link_revoked');
  });

  it('refreshes the quota (G6) and takes quota from SSE through the hook', async () => {
    await guest.start();
    const q = { ...me().quota, exhausted: { scope: 'link' as const, metric: 'turns' } };
    setHandler(routes({ [`GET ${base}/quota`]: () => json(200, q) }));
    await guest.refreshQuota(true);
    expect(mode.quota?.exhausted).toEqual({ scope: 'link', metric: 'turns' });
    guestHooks.quota?.(me().quota);
    expect(mode.quota?.exhausted).toBeNull();
  });

  it('sets the display name (G4) and leaves (G2)', async () => {
    await guest.start();
    setHandler(
      routes({
        [`PATCH ${base}/me`]: () => json(200, { ...me().session, display_name: '민수' }),
        [`DELETE ${base}/session`]: () => new Response(null, { status: 204 }),
      }),
    );
    await guest.setDisplayName('민수');
    expect(guest.session?.display_name).toBe('민수');
    expect(log.at(-1)?.body).toEqual({ display_name: '민수' });
    await guest.leave();
    expect(mode.terminal).toBe('left');
  });
});

describe('guest storage', () => {
  it('namespaces keys per link (the theme is shared)', () => {
    expect(storageKey('draft:home')).toBe(`g:${LID}:draft:home`);
    expect(storageKey('lastModel')).toBe(`g:${LID}:lastModel`);
    expect(storageKey('theme')).toBe('theme');
    mode.setGuest('');
    expect(storageKey('draft:home')).toBe('draft:home');
  });
});
