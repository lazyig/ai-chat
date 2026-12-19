// Chat store UX behaviour with fetch mocked: optimistic rows, cleanup of a
// refused first send, background activity, 404 state, remembered options,
// a retry that fails again, stale error toasts, ArrowUp editing, an expired
// session and the loading placeholders.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockFetch, sse, until, type Handler, type Req } from '../../test/fetchMock';
import { chat } from './chat.svelte';
import { conversations } from './conversations.svelte';
import { models } from './models.svelte';
import { ui } from './ui.svelte';
import { router } from '../router.svelte';
import type { Conversation, Message } from '../types';

let seq = 0;
const uuid = () => `00000000-0000-4000-9000-${String(++seq).padStart(12, '0')}`;

function conversation(id: string, extra: Partial<Conversation> = {}): Conversation {
  return { id, title: 't', provider: 'mock', model: 'mock-fast', system_prompt: '', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z', ...extra };
}
function msg(id: string, role: 'user' | 'assistant', content: string, extra: Partial<Message> = {}): Message {
  return {
    id, conversation_id: '', parent_id: null, role, content, provider: 'mock', model: 'mock-fast', status: 'complete', error: '',
    input_tokens: null, output_tokens: null, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z', ...extra,
  };
}
const detail = (c: Conversation, messages: Message[]) => json(200, { conversation: c, messages, has_more_before: false });
const okTurn = (c: Conversation, text = 'ok') =>
  sse([
    ['message', { conversation: c, user_message: msg('u-' + c.id, 'user', 'q'), assistant_message: msg('a-' + c.id, 'assistant', '', { status: 'streaming' }) }],
    ['delta', { text }],
    ['done', { assistant_message: msg('a-' + c.id, 'assistant', text) }],
  ]);

let requests: Req[];
let setHandler: (h: Handler) => void;

beforeEach(() => {
  const m = mockFetch(() => json(404, { error: 'x', code: 'not_found' }));
  requests = m.requests;
  setHandler = m.set;
  ui.toasts = [];
  ui.authExpired = false;
  localStorage.clear();
  chat.openDraft();
  router.navigate('/', { replace: true });
});
afterEach(() => vi.unstubAllGlobals());

/** Opens conversation `id` showing `initial`; later requests go to `routes`. */
async function openWith(id: string, initial: Message[], routes: Handler, c = conversation(id)) {
  let first = true;
  setHandler((req) => {
    if (req.method === 'GET' && first) {
      first = false;
      return detail(c, initial);
    }
    return routes(req);
  });
  router.navigate(`/c/${id}`);
  chat.open(id);
  await until(() => chat.current.conversation !== null);
  return { c, view: chat.current };
}

describe('optimistic first turn', () => {
  it('shows the user message and the generating caret before the conversation exists', async () => {
    const c = conversation(uuid());
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    setHandler(async (req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') {
        await gate;
        return json(201, c);
      }
      if (req.method === 'POST') return okTurn(c);
      return detail(c, []);
    });
    const view = chat.current;
    const sent = chat.send('q');
    // Synchronously: no await happened yet.
    expect(view.messages.map((m) => [m.role, m.status])).toEqual([
      ['user', 'complete'],
      ['assistant', 'streaming'],
    ]);
    expect(view.messages.every((m) => m.id.startsWith('tmp-'))).toBe(true);
    release();
    expect(await sent).toBe(true);
    expect(view.messages.map((m) => m.id)).toEqual(['u-' + c.id, 'a-' + c.id]);
    expect(view.messages[1].content).toBe('ok');
  });

  it('a failed create removes both optimistic rows', async () => {
    setHandler(() => json(500, { error: 'x', code: 'internal' }));
    const view = chat.current;
    expect(await chat.send('q')).toBe(false);
    expect(view.messages).toEqual([]);
    expect(ui.toasts.at(-1)?.text).toContain('대화를 만들지 못했습니다');
  });

  it('regenerate shows a placeholder that the server row replaces', async () => {
    const id = uuid();
    let seen: Message[] = [];
    const { c, view } = await openWith(id, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')], (req) => {
      if (req.method === 'POST') {
        seen = [...view.messages];
        return sse([
          ['message', { conversation: conversation(id), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['done', { assistant_message: msg('a2', 'assistant', 'again') }],
        ]);
      }
      return detail(conversation(id), []);
    });
    void c;
    await chat.regenerate();
    expect(seen.map((m) => m.id.startsWith('tmp-') ? 'tmp' : m.id)).toEqual(['u1', 'tmp']);
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a2']);
  });
});

describe('failed first send', () => {
  it('a refused first message deletes the empty conversation and restores the draft', async () => {
    const c = conversation(uuid());
    setHandler((req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') return json(201, c);
      if (req.method === 'POST') return json(500, { error: 'boom', code: 'internal' });
      if (req.method === 'DELETE') return new Response(null, { status: 204 });
      return detail(c, []);
    });
    const home = chat.current;
    chat.draft.systemPrompt = 'be brief';
    expect(await chat.send('q')).toBe(false);
    expect(chat.current).toBe(home);
    expect(home.id).toBe('');
    expect(home.conversation).toBeNull();
    expect(home.messages).toEqual([]);
    expect(router.route.name).toBe('home');
    expect(chat.draft.systemPrompt).toBe('be brief');
    await until(() => requests.some((r) => r.method === 'DELETE' && r.url === `/api/conversations/${c.id}`));
    await until(() => !conversations.items.some((x) => x.id === c.id));
    // The retry offer sends from the new chat again.
    expect(ui.toasts.some((t) => t.action?.label === '다시 시도')).toBe(true);
    chat.draft.systemPrompt = '';
  });

  it('a network failure (the server may have started it) keeps the conversation', async () => {
    const c = conversation(uuid());
    setHandler((req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') return json(201, c);
      if (req.method === 'POST') return Promise.reject(new TypeError('Failed to fetch'));
      return detail(c, []);
    });
    expect(await chat.send('q')).toBe(false);
    expect(chat.current.id).toBe(c.id);
    expect(requests.some((r) => r.method === 'DELETE')).toBe(false);
  });

  it('stop while the conversation is created deletes it again', async () => {
    const c = conversation(uuid());
    setHandler(async (req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') {
        chat.stop();
        return json(201, c);
      }
      if (req.method === 'DELETE') return new Response(null, { status: 204 });
      return detail(c, []);
    });
    expect(await chat.send('q')).toBe(false);
    expect(chat.current.id).toBe('');
    expect(requests.some((r) => r.method === 'POST' && r.url.endsWith('/messages'))).toBe(false);
    await until(() => requests.some((r) => r.method === 'DELETE'));
  });
});

describe('background activity', () => {
  it('streaming, then an unseen result until the conversation is opened', async () => {
    const id = uuid();
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const { view } = await openWith(id, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')], async (req) => {
      if (req.method === 'POST') {
        await gate;
        return okTurn(conversation(id), 'later');
      }
      return detail(conversation(id), [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u-' + id, 'user', 'q'), msg('a-' + id, 'assistant', 'later')]);
    });
    const sent = chat.send('q');
    expect(chat.activity(id)).toBe('streaming');
    chat.openDraft(); // switch away while it generates
    release();
    await sent;
    expect(view.streaming).toBe(false);
    expect(chat.activity(id)).toBe('done');
    expect(chat.unseenCount).toBe(1);
    chat.open(id);
    expect(chat.activity(id)).toBeNull();
    expect(chat.unseenCount).toBe(0);
  });

  it('an answer error in the background is marked as an error; the open conversation is never marked', async () => {
    const id = uuid();
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    await openWith(id, [], async (req) => {
      if (req.method === 'POST') {
        await gate;
        return sse([
          ['message', { conversation: conversation(id), user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'upstream', kind: 'provider', assistant_message: msg('a2', 'assistant', '', { status: 'error', error: 'upstream' }) }],
        ]);
      }
      return detail(conversation(id), []);
    });
    const sent = chat.send('q');
    chat.openDraft();
    release();
    await sent;
    expect(chat.activity(id)).toBe('error');
    expect(chat.current.messages).toEqual([]);
    chat.open(id);
    expect(chat.activity(id)).toBeNull();
  });
});

describe('conversation not found', () => {
  it('404 sets notFound; sending is refused; 새 대화 시작 carries the text over', async () => {
    const id = uuid();
    setHandler(() => json(404, { error: 'not found', code: 'not_found' }));
    router.navigate(`/c/${id}`);
    chat.open(id);
    const v = chat.current;
    expect(v.loading).toBe(true);
    await until(() => v.notFound);
    expect(v.loading).toBe(false);
    v.draftText = 'typed here';
    expect(await chat.send('typed here')).toBe(false);
    chat.newChatFromMissing();
    expect(chat.current.id).toBe('');
    expect(router.route.name).toBe('home');
    expect(chat.current.draftText).toBe('typed here');
    chat.current.draftText = '';
  });

  it('a later successful read clears it', async () => {
    const id = uuid();
    let gone = true;
    setHandler(() => (gone ? json(404, { error: 'x', code: 'not_found' }) : detail(conversation(id), [])));
    chat.open(id);
    const v = chat.current;
    await until(() => v.notFound);
    gone = false;
    await v.refresh();
    expect(v.notFound).toBe(false);
  });
});

describe('remembered effort and thinking', () => {
  it('a new chat starts with the last chosen effort / thinking, cut to the model', async () => {
    models.providers = [
      { id: 'mock', name: 'Mock', models: [{ id: 'mock-fast', name: 'Fast', caps: { images: false, pdf: false, gif: false, thinking_display: true, efforts: ['low', 'high'], web_search: true, web_fetch: true, code_execution: true } }] },
      { id: 'plain', name: 'Plain', models: [{ id: 'p1', name: 'P1', caps: { images: false, pdf: false, gif: false, thinking_display: false, efforts: [], web_search: false, web_fetch: false, code_execution: false } }] },
    ] as typeof models.providers;
    await chat.setModel('mock', 'mock-fast');
    await chat.setSettings({ effort: 'high', show_thinking: true, fast: true });
    const c = conversation(uuid(), { settings: { effort: 'high', show_thinking: true } });
    setHandler((req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') return json(201, c);
      if (req.method === 'POST') return okTurn(c);
      return detail(c, []);
    });
    expect(await chat.send('q')).toBe(true);
    // fast is not remembered; the tool defaults stay as documented.
    expect(chat.draft.settings).toEqual({ web_search: true, code_execution: true, effort: 'high', show_thinking: true });

    // A model without effort / thinking display: not carried over.
    chat.openDraft();
    router.navigate('/');
    await chat.setModel('plain', 'p1');
    const c2 = conversation(uuid(), { provider: 'plain', model: 'p1' });
    setHandler((req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') return json(201, c2);
      if (req.method === 'POST') return okTurn(c2);
      return detail(c2, []);
    });
    expect(chat.settings).toEqual({ web_search: true, code_execution: true });
    expect(await chat.send('q')).toBe(true);
    const create = requests.filter((r) => r.url === '/api/conversations' && r.method === 'POST').at(-1)!;
    expect(create.body).toMatchObject({ settings: { web_search: true, code_execution: true } });
    expect((create.body as { settings: object }).settings).not.toHaveProperty('effort');
    expect((create.body as { settings: object }).settings).not.toHaveProperty('show_thinking');
    // Still remembered: shown again on a model that offers them.
    expect(chat.draft.settings).toEqual({ web_search: true, code_execution: true, effort: 'high', show_thinking: true });
    models.providers = [];
  });

  it('page load and model switch: an effort the selected model lacks is not shown or sent', async () => {
    const caps = (efforts: string[], thinking: boolean) => ({ images: false, pdf: false, gif: false, thinking_display: thinking, efforts, web_search: true, web_fetch: true, code_execution: true });
    models.providers = [
      { id: 'mock', name: 'Mock', models: [
        { id: 'big', name: 'Big', caps: caps(['low', 'medium', 'high', 'max'], true) },
        { id: 'small', name: 'Small', caps: caps(['low', 'medium'], false) },
      ] },
    ] as typeof models.providers;
    chat.openDraft();
    router.navigate('/');
    await chat.setModel('mock', 'big');
    await chat.setSettings({ effort: 'max', show_thinking: true });
    expect(chat.settings).toMatchObject({ effort: 'max', show_thinking: true });
    await chat.setModel('mock', 'small');
    expect(chat.settings).toEqual({ web_search: true, code_execution: true });
    const c = conversation(uuid(), { provider: 'mock', model: 'small' });
    setHandler((req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') return json(201, c);
      if (req.method === 'POST') return okTurn(c);
      return detail(c, []);
    });
    const before = requests.length;
    expect(await chat.send('q')).toBe(true);
    const posts = requests.slice(before).filter((r) => r.method === 'POST');
    for (const p of posts) {
      const st = (p.body as { settings?: Record<string, unknown> }).settings ?? {};
      expect(st.effort).toBeUndefined();
      expect(st.show_thinking).toBeUndefined();
    }
    // Back on a model that offers them: the remembered choice returns.
    chat.openDraft();
    router.navigate('/');
    await chat.setModel('mock', 'big');
    expect(chat.settings).toMatchObject({ effort: 'max', show_thinking: true });
    models.providers = [];
  });

  it('a change in an existing conversation is also the new chat\'s (no reload needed)', async () => {
    const id = uuid();
    const c = conversation(id, { settings: { effort: 'high', show_thinking: true } });
    setHandler((req) => {
      if (req.method === 'PATCH') return json(200, { ...c, settings: { effort: 'low' } });
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    chat.draft.settings = { web_search: true, code_execution: true, effort: 'high', show_thinking: true };
    chat.open(id);
    await until(() => chat.current.ready);
    await chat.setSettings({ effort: 'low' });
    await chat.setSettings({ show_thinking: false });
    expect(JSON.parse(localStorage.getItem('lastOptions')!)).toEqual({ effort: 'low' });
    chat.openDraft();
    expect(chat.draft.settings).toEqual({ web_search: true, code_execution: true, effort: 'low' });
  });
});

describe('retry that fails again', () => {
  it('is shown on the restored answer (with the new error), without a toast', async () => {
    const id = uuid();
    const failed = msg('a1', 'assistant', '', { status: 'error', error: 'old error', error_kind: 'provider' } as Partial<Message>);
    const { view } = await openWith(id, [msg('u1', 'user', 'hello'), failed], (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: conversation(id), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'overloaded again', kind: 'overloaded', restored: true, assistant_message: null }],
        ]);
      }
      return detail(conversation(id), [msg('u1', 'user', 'hello'), failed]);
    });
    await chat.regenerate();
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
    expect(view.retryFailed).toMatchObject({ messageId: 'a1', error: 'overloaded again', kind: 'overloaded' });
    expect(ui.toasts.filter((t) => t.kind === 'error')).toEqual([]);
  });

  it('a restored regenerate of a complete answer keeps the toast; the next turn clears the flag', async () => {
    const id = uuid();
    let fail = true;
    const { view } = await openWith(id, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'fine')], (req) => {
      if (req.method === 'POST' && fail) {
        return sse([
          ['message', { conversation: conversation(id), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'nope', kind: 'provider', restored: true, assistant_message: null }],
        ]);
      }
      if (req.method === 'POST') return okTurn(conversation(id));
      return detail(conversation(id), [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'fine')]);
    });
    await chat.regenerate();
    expect(view.retryFailed).toBeNull();
    expect(ui.toasts.some((t) => t.kind === 'error' && t.detail === 'nope')).toBe(true);
    // A turn that completes dismisses the stale error toast.
    fail = false;
    expect(await chat.send('q')).toBe(true);
    expect(ui.toasts.some((t) => t.detail === 'nope')).toBe(false);
  });
});

describe('ArrowUp edits the last message', () => {
  it('opens the editor of the last user message only when it can be edited', async () => {
    const id = uuid();
    const { view } = await openWith(id, [msg('u1', 'user', 'first'), msg('a1', 'assistant', 'x'), msg('u2', 'user', 'fix me'), msg('a2', 'assistant', 'y')], () => detail(conversation(id), []));
    expect(chat.lastEditable?.id).toBe('u2');
    expect(chat.editLast()).toBe(true);
    expect(view.edit).toEqual({ messageId: 'u2', text: 'fix me' });
    // Already editing: nothing more.
    expect(chat.editLast()).toBe(false);
    view.edit = null;
    view.busy = true;
    expect(chat.editLast()).toBe(false);
    view.busy = false;
  });
});

describe('expired session', () => {
  it('blocks send, regenerate and edit', async () => {
    const id = uuid();
    const { view } = await openWith(id, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')], () => okTurn(conversation(id)));
    ui.authExpired = true;
    expect(await chat.send('q')).toBe(false);
    await chat.regenerate();
    expect(await chat.edit('u1', 'x')).toBe(false);
    expect(requests.filter((r) => r.method === 'POST')).toEqual([]);
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
  });
});

describe('loading placeholders', () => {
  it('while loading: the row model, no settings, and changes are ignored', async () => {
    const id = uuid();
    conversations.upsert(conversation(id, { provider: 'other', model: 'm2' }));
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    setHandler(async () => {
      await gate;
      return detail(conversation(id, { provider: 'other', model: 'm2', settings: { show_thinking: true } }), []);
    });
    chat.open(id);
    const v = chat.current;
    expect(v.loading).toBe(true);
    expect(chat.selected).toEqual({ provider: 'other', model: 'm2' });
    expect(chat.settings).toEqual({});
    const draftBefore = { ...chat.draft.settings };
    await chat.setSettings({ effort: 'max' });
    expect(chat.draft.settings).toEqual(draftBefore);
    release();
    await until(() => v.ready);
    expect(v.loading).toBe(false);
    expect(chat.settings).toEqual({ show_thinking: true });
  });
});

describe('failures, toasts and background results', () => {
  /** An SSE turn that stays open after `message` until `end()` (a long answer). */
  function openStream(c: Conversation) {
    let ctl!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (x) => void (ctl = x) });
    const ev = `event: message\ndata: ${JSON.stringify({ conversation: c, user_message: msg('u-' + c.id, 'user', 'q'), assistant_message: msg('a-' + c.id, 'assistant', '', { status: 'streaming' }) })}\n\n`;
    ctl.enqueue(new TextEncoder().encode(ev));
    return { res: new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }), end: () => ctl.close() };
  }
  const list = (items: Conversation[]) => json(200, { conversations: items, next_cursor: null });

  it('an unseen result of a conversation deleted elsewhere goes when the list drops it', async () => {
    const id = uuid();
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    let listed = true;
    await openWith(id, [], async (req) => {
      if (req.method === 'POST') {
        await gate;
        return okTurn(conversation(id));
      }
      if (req.url.startsWith('/api/conversations?')) return list(listed ? [conversation(id)] : []);
      return detail(conversation(id), []);
    });
    const sent = chat.send('q');
    chat.openDraft();
    release();
    await sent;
    expect(chat.unseenCount).toBe(1);
    await conversations.load();
    expect(chat.unseenCount).toBe(1); // still listed
    listed = false; // deleted in another tab
    await conversations.refreshTop();
    expect(conversations.items.some((x) => x.id === id)).toBe(false);
    expect(chat.unseenCount).toBe(0);
    expect(chat.activity(id)).toBeNull();
  });

  it('a sticky 다시 시도 toast goes when another conversation is opened', async () => {
    const a = uuid();
    const b = uuid();
    await openWith(b, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')], (req) => {
      if (req.method === 'POST') return json(500, { error: 'boom', code: 'internal' });
      return detail(conversation(b), [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    expect(await chat.send('retry me')).toBe(false);
    expect(ui.toasts.some((t) => t.action?.label === '다시 시도')).toBe(true);
    setHandler(() => detail(conversation(a), []));
    chat.open(a);
    expect(ui.toasts.some((t) => t.action?.label === '다시 시도')).toBe(false);
  });

  it('the load-failure toast carries the request detail and goes once the conversation loads', async () => {
    const a = uuid();
    const b = uuid();
    let fail = false;
    await openWith(b, [msg('u1', 'user', 'hello')], () =>
      fail ? json(500, { error: 'boom', code: 'internal' }, { 'X-Request-Id': 'rq1' }) : detail(conversation(b), [msg('u1', 'user', 'hello')]),
    );
    const viewB = chat.current;
    setHandler((req) => (req.url.includes(b) && fail ? json(500, { error: 'boom', code: 'internal' }, { 'X-Request-Id': 'rq1' }) : detail(conversation(req.url.includes(a) ? a : b), [msg('u1', 'user', 'hello')])));
    chat.open(a);
    await until(() => chat.current.ready);
    fail = true;
    chat.open(b);
    await until(() => ui.toasts.some((t) => t.text.startsWith('대화를 불러오지 못했습니다')));
    expect(ui.toasts.find((t) => t.text.startsWith('대화를 불러오지 못했습니다'))!.detail).toBe('요청 ID rq1 · 500 boom');
    fail = false;
    expect(await viewB.refresh()).not.toBeNull();
    expect(ui.toasts.some((t) => t.text.startsWith('대화를 불러오지 못했습니다'))).toBe(false);
  });

  it('deleting a conversation while it streams leaves no "서버 상태를 확인하지 못했습니다" toast', async () => {
    const id = uuid();
    let stream: ReturnType<typeof openStream> | null = null;
    let deleted = false;
    await openWith(id, [], (req) => {
      if (req.method === 'POST') return (stream = openStream(conversation(id))).res;
      if (req.method === 'DELETE') {
        deleted = true;
        return new Response(null, { status: 204 });
      }
      return deleted ? json(404, { error: 'not found', code: 'not_found' }) : detail(conversation(id), []);
    });
    const sent = chat.send('[long] x');
    await until(() => stream !== null && chat.current.messages.some((m) => m.id === 'a-' + id));
    await chat.remove(id);
    stream!.end();
    await sent;
    await new Promise((r) => setTimeout(r, 50));
    expect(ui.toasts.filter((t) => t.kind === 'error').map((t) => t.text)).toEqual([]);
    expect(requests.filter((r) => r.method === 'GET' && r.url.startsWith(`/api/conversations/${id}`)).length).toBeLessThanOrEqual(2);
  });

  it('a restored failure in the background is marked as an error (and lastTurnFailed)', async () => {
    const id = uuid();
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const { view } = await openWith(id, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'fine')], async (req) => {
      if (req.method === 'POST') {
        await gate;
        return sse([
          ['message', { conversation: conversation(id), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'nope', kind: 'overloaded', restored: true, assistant_message: null }],
        ]);
      }
      return detail(conversation(id), [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'fine')]);
    });
    const p = chat.regenerate();
    chat.openDraft();
    release();
    await p;
    expect(view.messages.at(-1)!.status).toBe('complete');
    expect(view.lastTurnFailed).toBe(true);
    expect(chat.activity(id)).toBe('error');
    // Its error toast is about a conversation that is not open: it expires instead of staying.
  });

  it('the fallback toast of a failed retry uses the Korean headline', async () => {
    const id = uuid();
    const failed = msg('a1', 'assistant', '', { status: 'error', error: 'old', error_kind: 'provider' } as Partial<Message>);
    await openWith(id, [msg('u1', 'user', 'hello'), failed], (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: conversation(id), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'upstream overloaded (529)', kind: 'overloaded', restored: true, assistant_message: null }],
        ]);
      }
      // The reload no longer has the failed answer (changed elsewhere).
      return detail(conversation(id), [msg('u1', 'user', 'hello')]);
    });
    await chat.regenerate();
    const t = ui.toasts.find((x) => x.kind === 'error')!;
    expect(t.text).toBe('모델이 혼잡합니다. 잠시 후 다시 시도하거나 다른 모델을 써 보세요.');
    expect(t.detail).toBe('upstream overloaded (529)');
  });

  it('a proxy 502 on the first message (no app code) checks the server instead of deleting', async () => {
    const c = conversation(uuid());
    setHandler((req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') return json(201, c);
      if (req.method === 'POST') return new Response('<html>502 Bad Gateway</html>', { status: 502, headers: { 'Content-Type': 'text/html' } });
      if (req.method === 'DELETE') return new Response(null, { status: 204 });
      // The server had saved the turn before the proxy gave up.
      return detail(c, [msg('u-' + c.id, 'user', 'q'), msg('a-' + c.id, 'assistant', 'ok')]);
    });
    expect(await chat.send('q')).toBe(true);
    expect(requests.some((r) => r.method === 'DELETE')).toBe(false);
    expect(requests.some((r) => r.method === 'GET' && r.url.startsWith(`/api/conversations/${c.id}`))).toBe(true);
    expect(chat.current.id).toBe(c.id);
    // It did start: no retry offer (it would send the message twice).
    expect(ui.toasts.some((t) => t.action?.label === '다시 시도')).toBe(false);
  });

  it('a refused first send goes back past its own history entry (no dead Back stop)', async () => {
    const c = conversation(uuid());
    setHandler((req) => {
      if (req.url === '/api/conversations' && req.method === 'POST') return json(201, c);
      if (req.method === 'POST') return json(500, { error: 'boom', code: 'internal' });
      if (req.method === 'DELETE') return new Response(null, { status: 204 });
      return detail(c, []);
    });
    const back = vi.spyOn(history, 'back');
    try {
      expect(await chat.send('q')).toBe(false);
      expect(back).toHaveBeenCalledTimes(1);
      expect(location.pathname).toBe('/');
      expect(router.route.name).toBe('home');
    } finally {
      back.mockRestore();
    }
  });

  it('a failed rename (offline) shows the previous title again at once', async () => {
    const id = uuid();
    const { view } = await openWith(id, [], () => Promise.reject(new TypeError('Failed to fetch')), conversation(id, { title: 'old' }));
    conversations.upsert(conversation(id, { title: 'old' }));
    await chat.rename(id, 'new name');
    expect(view.conversation!.title).toBe('old');
    const t = ui.toasts.find((x) => x.text.startsWith('이름을 바꾸지 못했습니다'))!;
    expect(t.detail).toBeUndefined(); // not the browser's "Failed to fetch"
  });
});
