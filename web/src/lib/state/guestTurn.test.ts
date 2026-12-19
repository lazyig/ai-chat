// Guest turns with fetch mocked: the guest API paths, no system prompt and no
// model when the link fixes it, settings cut to the policy, quota updates
// from SSE, and the new error/notice kinds (design 7.5, 7.6, 8.2).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiError, json, mockFetch, sse, type Handler, type Req } from '../../test/fetchMock';
import { mode } from '../mode.svelte';
import { guest } from './guest.svelte';
import { chat } from './chat.svelte';
import { models } from './models.svelte';
import { ui } from './ui.svelte';
import type { GuestMe, Quota } from '../share/types';
import type { Message } from '../types';

const LID = 'abcdefghijk2';
const base = `/api/guest/${LID}`;
const CID = '00000000-0000-4000-8000-000000000001';

const quota = (turnsUsed: number, exhausted: Quota['exhausted'] = null): Quota => ({
  session: { turns: { used: turnsUsed, limit: 40 } },
  link: { turns: { used: turnsUsed, limit: 200 }, output_tokens: { used: 0, limit: 300000 } },
  expires_at: null,
  exhausted,
});

function me(choose: boolean): GuestMe {
  return {
    link: { id: LID, label: 'L', welcome: '', expires_at: null },
    session: { display_name: '', created_at: '2026-10-26T00:00:00Z', expires_at: '2026-11-25T00:00:00Z' },
    policy: {
      guest_can_choose_model: choose, regenerate: true, edit: true, delete_conversations: false,
      max_message_chars: 100, max_attachments_per_message: 5, max_output_tokens: 4096,
      features: { attachments: false, attachment_types: [], web_search: true, web_fetch: false, code_execution: false, show_thinking: true, max_effort: 'medium' },
    },
    quota: quota(0),
  };
}

const conv = { id: CID, title: 'hi', provider: 'anthropic', model: 'claude-haiku', system_prompt: '', settings: {}, created_at: '2026-10-26T00:00:00Z', updated_at: '2026-10-26T00:00:00Z' };
const msg = (id: string, role: 'user' | 'assistant', content: string, extra: Partial<Message> = {}): Message => ({
  id, conversation_id: CID, parent_id: null, role, content, provider: 'anthropic', model: 'claude-haiku', status: 'complete', error: '',
  input_tokens: null, output_tokens: null, created_at: '2026-10-26T00:00:00Z', updated_at: '2026-10-26T00:00:00Z', ...extra,
});

let log: Req[];
let setHandler: (h: Handler) => void;
let turn: () => Response;
let choose = false;

function routes(): Handler {
  return (req) => {
    const path = req.url.split('?')[0];
    const key = `${req.method} ${path}`;
    if (key === `GET ${base}/me`) return json(200, me(choose));
    if (key === `GET ${base}/models`)
      return json(200, {
        providers: [
          {
            id: 'anthropic',
            name: 'Claude',
            models: [{ id: 'claude-haiku', name: 'Haiku', caps: { images: false, pdf: false, gif: false, thinking_display: true, efforts: ['low', 'medium'], web_search: true, web_fetch: false, code_execution: false } }],
          },
        ],
        default: { provider: 'anthropic', model: 'claude-haiku' },
      });
    if (key === `GET ${base}/conversations`) return json(200, { conversations: [], next_cursor: null });
    if (key === `POST ${base}/conversations`) return json(201, conv);
    if (key === `GET ${base}/conversations/${CID}`) return json(200, { conversation: conv, messages: [], has_more_before: false });
    if (key === `POST ${base}/conversations/${CID}/messages`) return turn();
    if (key === `GET ${base}/quota`) return json(200, quota(7, { scope: 'session', metric: 'turns' }));
    return json(404, { error: 'x', code: 'not_found' });
  };
}

async function boot(canChoose: boolean) {
  choose = canChoose;
  guest.reset();
  mode.setGuest(LID);
  const m = mockFetch(routes());
  log = m.requests;
  setHandler = m.set;
  await guest.start();
  await models.load();
  chat.openDraft();
  // A model the user picked earlier must not be sent when the link fixes the model.
  chat.draft.provider = 'anthropic';
  chat.draft.model = 'claude-haiku';
  chat.draft.settings = { web_search: true, web_fetch: true, code_execution: true, effort: 'max', show_thinking: true };
  chat.draft.systemPrompt = 'should never be sent';
}

const okTurn = (q: Quota = quota(1)) =>
  sse([
    ['message', { conversation: conv, user_message: msg('u1', 'user', 'hi'), assistant_message: msg('a1', 'assistant', '', { status: 'streaming' }) }],
    ['delta', { text: 'hello' }],
    ['notice', { kind: 'quota_capped', detail: { max_output_tokens: 1024 } }],
    ['notice', { kind: 'tools_limited', detail: { disabled: ['web_search'], web_search_max_uses: 0, web_fetch_max_uses: 0, reason: 'quota' } }],
    ['done', { assistant_message: msg('a1', 'assistant', 'hello'), quota: q }],
  ]);

beforeEach(() => {
  ui.toasts = [];
  ui.authExpired = false;
});
afterEach(() => vi.unstubAllGlobals());

describe('guest send', () => {
  it('uses the guest paths, sends no system prompt and no model when the link fixes it, cuts settings to the policy', async () => {
    await boot(false);
    turn = () => okTurn();
    expect(await chat.send('hi')).toBe(true);
    const create = log.find((r) => r.method === 'POST' && r.url === `${base}/conversations`)!;
    expect(create.body).toEqual({ settings: { web_search: true, show_thinking: true, effort: 'medium' } });
    const send = log.find((r) => r.url === `${base}/conversations/${CID}/messages`)!;
    expect(send.body).toMatchObject({ content: 'hi', settings: { web_search: true, show_thinking: true, effort: 'medium' } });
    expect(send.body).not.toHaveProperty('provider');
    expect(send.body).not.toHaveProperty('model');
    expect(JSON.stringify(log)).not.toContain('should never be sent');
    expect(log.some((r) => r.url.startsWith('/api/conversations') || r.url === '/api/models')).toBe(false);
    // Quota from done, notices as toasts.
    expect(mode.quota?.session?.turns?.used).toBe(1);
    const texts = ui.toasts.map((t) => t.text).join('\n');
    expect(texts).toContain('1,024 토큰');
    expect(texts).toContain('웹 검색');
  });

  it('sends the chosen model when the link lets the guest choose', async () => {
    await boot(true);
    turn = () => okTurn();
    await chat.send('hi');
    const send = log.find((r) => r.url === `${base}/conversations/${CID}/messages`)!;
    expect(send.body).toMatchObject({ provider: 'anthropic', model: 'claude-haiku' });
  });
});

describe('guest turn errors', () => {
  it('429 rate_limited blocks sending with a countdown and offers no retry', async () => {
    await boot(false);
    turn = () => apiError(429, 'rate_limited', { scope: 'session', retry_after: 20 }, { 'Retry-After': '20' });
    const t0 = Date.now();
    expect(await chat.send('hi')).toBe(false);
    expect(mode.rateLimitedUntil).toBeGreaterThanOrEqual(t0 + 19_000);
    // Told once, by the composer's countdown: no error toast (nor a retry offer).
    expect(ui.toasts.filter((t) => t.kind === 'error')).toEqual([]);
  });

  it('403 quota_exhausted re-reads the quota', async () => {
    await boot(false);
    turn = () => apiError(403, 'quota_exhausted', { scope: 'session', metric: 'turns' });
    expect(await chat.send('hi')).toBe(false);
    await vi.waitFor(() => expect(log.some((r) => r.url === `${base}/quota`)).toBe(true));
    await vi.waitFor(() => expect(mode.quota?.exhausted).toEqual({ scope: 'session', metric: 'turns' }));
    expect(ui.toasts.at(-1)?.text).toBe('내 세션의 대화 턴 한도를 모두 사용했습니다.');
  });

  it('413 context_budget_exceeded offers "새 채팅에서 계속"', async () => {
    await boot(false);
    turn = () => apiError(413, 'context_budget_exceeded', { max_input_tokens: 100000 });
    expect(await chat.send('hi')).toBe(false);
    expect(ui.toasts.at(-1)?.action?.label).toBe('새 채팅에서 계속');
  });

  it('a terminal code during a send ends on the terminal page', async () => {
    await boot(false);
    turn = () => apiError(410, 'link_expired', { expired_at: '2026-10-26T00:00:00Z' });
    expect(await chat.send('hi')).toBe(false);
    expect(mode.terminal).toBe('link_expired');
  });

  it('SSE error link_revoked re-checks the session and shows the terminal page', async () => {
    await boot(false);
    turn = () =>
      sse([
        ['message', { conversation: conv, user_message: msg('u1', 'user', 'hi'), assistant_message: msg('a1', 'assistant', '', { status: 'streaming' }) }],
        ['error', { error: 'server text', kind: 'link_revoked', assistant_message: msg('a1', 'assistant', '', { status: 'error', error: 'x' }), restored: false, quota: quota(1) }],
      ]);
    const old = routes();
    setHandler((req) => (req.url === `${base}/me` ? apiError(403, 'link_revoked') : old(req)));
    await chat.send('hi');
    await vi.waitFor(() => expect(mode.terminal).toBe('link_revoked'));
    expect(mode.quota?.session?.turns?.used).toBe(1);
  });

  it('SSE error quota_exhausted shows the client wording on the answer', async () => {
    await boot(false);
    turn = () =>
      sse([
        ['message', { conversation: conv, user_message: msg('u1', 'user', 'hi'), assistant_message: msg('a1', 'assistant', '', { status: 'streaming' }) }],
        ['error', { error: 'server text', kind: 'quota_exhausted', assistant_message: msg('a1', 'assistant', '', { status: 'error', error: 'server text' }), restored: false }],
      ]);
    await chat.send('hi');
    const a = chat.current.messages.at(-1)!;
    expect(a.error_kind).toBe('quota_exhausted');
    expect(a.error).toContain('남은 사용 한도가 부족');
    await vi.waitFor(() => expect(log.some((r) => r.url === `${base}/quota`)).toBe(true));
  });
});
