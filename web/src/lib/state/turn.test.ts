// Turn outcomes with fetch mocked: how a send/regenerate ends and what the
// view shows afterwards.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { chat } from './chat.svelte';
import { ui } from './ui.svelte';
import { conversations } from './conversations.svelte';
import { models } from './models.svelte';
import type { AttachmentMeta, Conversation, Message } from '../types';

type Req = { method: string; url: string; body: Record<string, unknown> | null; signal?: AbortSignal | null };
type Handler = (req: Req) => Response | Promise<Response>;

let requests: Req[] = [];
let handler: Handler;

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

/** An SSE response; `drop` makes the stream fail after the events (lost connection). */
function sse(events: [string, unknown][], opts: { drop?: boolean } = {}) {
  const text = events.map(([n, d]) => `event: ${n}\ndata: ${JSON.stringify(d)}\n\n`).join('');
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      c.enqueue(new TextEncoder().encode(text));
      if (opts.drop) setTimeout(() => c.error(new TypeError('network error')), 5);
      else c.close();
    },
  });
  return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
}

let seq = 0;
const uuid = () => `00000000-0000-4000-8000-${String(++seq).padStart(12, '0')}`;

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

beforeEach(() => {
  requests = [];
  ui.authExpired = false;
  ui.toasts = [];
  vi.stubGlobal('fetch', async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const req: Req = {
      method: init.method ?? 'GET',
      url: String(input),
      body: typeof init.body === 'string' ? JSON.parse(init.body) : null,
      signal: init.signal,
    };
    requests.push(req);
    return handler(req);
  });
});
afterEach(() => vi.unstubAllGlobals());

const gets = (id: string) => requests.filter((r) => r.method === 'GET' && r.url.startsWith(`/api/conversations/${id}`));
const until = async (cond: () => boolean, ms = 3000) => {
  const t = Date.now();
  while (!cond()) {
    if (Date.now() - t > ms) throw new Error('timeout');
    await new Promise((r) => setTimeout(r, 10));
  }
};

/** Opens conversation `id` showing [u1, a1]. */
async function openWith(id: string, routes: Handler) {
  const c = conversation(id);
  const initial = [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')];
  let first = true;
  handler = (req) => {
    if (req.method === 'GET' && first) {
      first = false;
      return detail(c, initial);
    }
    return routes(req);
  };
  chat.open(id);
  await until(() => chat.current.messages.length === 2);
  return { c, view: chat.current };
}

describe('turns', () => {
  it('sends provider, model and the last known message id', async () => {
    const id = uuid();
    const { c } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['delta', { text: 'ok' }],
          ['done', { assistant_message: msg('a2', 'assistant', 'ok') }],
        ]);
      }
      return detail(c, []);
    });
    expect(await chat.send('q')).toBe(true);
    const post = requests.find((r) => r.method === 'POST')!;
    expect(post.body).toMatchObject({ content: 'q', provider: 'mock', model: 'mock-fast', expected_last_message_id: 'a1' });
    expect(chat.current.messages.map((m) => m.id)).toEqual(['u1', 'a1', 'u2', 'a2']);
    expect(chat.current.messages.at(-1)!.content).toBe('ok');
  });

  it('409 stale: refreshes, tells the user and keeps the text unsent', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return json(409, { error: 'stale', code: 'stale' });
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u9', 'user', 'other tab'), msg('a9', 'assistant', 'x')]);
    });
    expect(await chat.send('q')).toBe(false);
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1', 'u9', 'a9']);
    expect(ui.toasts.some((t) => t.kind === 'error' && t.text.includes('다른 곳'))).toBe(true);
  });

  it('409 busy: refreshes (and polls while the row streams)', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return json(409, { error: 'busy', code: 'busy' });
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u9', 'user', 'elsewhere'), msg('a9', 'assistant', 'par', { status: 'streaming' })]);
    });
    expect(await chat.send('q')).toBe(false);
    expect(view.messages.at(-1)!.status).toBe('streaming');
    expect(gets(id).length).toBeGreaterThanOrEqual(2);
    view.invalidate(); // stop the poll
  });

  it('network error before "message": reconciles from the server', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return Promise.reject(new TypeError('Failed to fetch'));
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'q'), msg('a2', 'assistant', 'done')]);
    });
    expect(await chat.send('q')).toBe(true); // the server did save it
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1', 'u2', 'a2']);
  });

  it('network error before "message" and nothing saved: not started', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return Promise.reject(new TypeError('Failed to fetch'));
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    expect(await chat.send('q')).toBe(false);
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
    expect(ui.toasts.some((t) => t.action?.label === '다시 시도')).toBe(true);
  });

  it('stream dropped after "message": keeps the turn and reconciles', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse(
          [
            ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
            ['delta', { text: 'partial' }],
          ],
          { drop: true },
        );
      }
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'q'), msg('a2', 'assistant', 'partial and more', { status: 'interrupted' })]);
    });
    const before = gets(id).length;
    expect(await chat.send('q')).toBe(true);
    expect(gets(id).length).toBeGreaterThan(before);
    expect(view.messages.at(-1)).toMatchObject({ id: 'a2', status: 'interrupted', content: 'partial and more' });
  });

  it('keeps the shown text while the server row is behind and still streaming', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse(
          [
            ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
            ['delta', { text: 'longer text shown' }],
          ],
          { drop: true },
        );
      }
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'q'), msg('a2', 'assistant', 'longer', { status: 'streaming' })]);
    });
    expect(await chat.send('q')).toBe(true);
    expect(view.messages.at(-1)).toMatchObject({ status: 'streaming', content: 'longer text shown' });
    view.invalidate();
  });

  it('a dropped stream is not a stop: the answer goes on on the server and the poll shows it', async () => {
    const id = uuid();
    let reads = 0;
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse(
          [
            ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
            ['delta', { text: 'part' }],
          ],
          { drop: true },
        );
      }
      reads++;
      const done = reads > 1;
      return detail(c, [
        msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'q'),
        msg('a2', 'assistant', done ? 'partial and the rest' : 'partial', { status: done ? 'complete' : 'streaming', updated_at: `2026-01-01T00:00:0${reads}Z` }),
      ]);
    });
    expect(await chat.send('q')).toBe(true);
    // Not marked interrupted locally; no stop was sent.
    expect(view.messages.at(-1)).toMatchObject({ id: 'a2', status: 'streaming' });
    expect(view.generating).toBe(true);
    expect(requests.some((r) => r.url.endsWith('/stop'))).toBe(false);
    expect(ui.toasts.some((t) => t.kind === 'error')).toBe(false);
    await until(() => view.messages.at(-1)?.status === 'complete', 5000);
    expect(view.messages.at(-1)!.content).toBe('partial and the rest');
    expect(view.generating).toBe(false);
  });

  it('stop sends the stop request for the shown answer and reads the stopped answer back', async () => {
    const id = uuid();
    let stopped = false;
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST' && req.url.endsWith('/stop')) {
        stopped = true;
        return json(200, { stopped: true });
      }
      if (req.method === 'POST') {
        // Stays open until aborted.
        const text = `event: message\ndata: ${JSON.stringify({ conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) })}\n\n`;
        const body = new ReadableStream<Uint8Array>({
          start(ctl) {
            ctl.enqueue(new TextEncoder().encode(text));
            req.signal?.addEventListener('abort', () => ctl.error(new DOMException('aborted', 'AbortError')));
          },
        });
        return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
      }
      return detail(c, [
        msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'q'),
        msg('a2', 'assistant', 'partial', { status: stopped ? 'interrupted' : 'streaming' }),
      ]);
    });
    const p = chat.send('q');
    await until(() => view.messages.at(-1)?.id === 'a2');
    chat.stop();
    expect(await p).toBe(true);
    const stop = requests.find((r) => r.url.endsWith('/stop'))!;
    expect(stop.url).toBe(`/api/conversations/${id}/stop`);
    expect(stop.body).toEqual({ message_id: 'a2' });
    expect(view.messages.at(-1)).toMatchObject({ id: 'a2', status: 'interrupted', content: 'partial' });
    expect(view.generating).toBe(false);
  });

  it('stop also works on an answer generated without this tab\'s stream', async () => {
    const id = uuid();
    let stopped = false;
    const c = conversation(id);
    handler = (req) => {
      if (req.method === 'POST' && req.url.endsWith('/stop')) {
        stopped = true;
        return json(200, { stopped: true });
      }
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'part', { status: stopped ? 'interrupted' : 'streaming' })]);
    };
    chat.open(id);
    await until(() => chat.current.messages.length === 2);
    const view = chat.current;
    expect(view.generating).toBe(true);
    chat.stop();
    await until(() => view.messages.at(-1)?.status === 'interrupted');
    expect(requests.find((r) => r.url.endsWith('/stop'))!.body).toEqual({ message_id: 'a1' });
    view.invalidate();
  });

  it('regenerate rolls back the removed answer on a 500', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return json(500, { error: 'boom', code: 'internal' });
      return detail(c, []);
    });
    await chat.regenerate();
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
    const post = requests.find((r) => r.method === 'POST')!;
    expect(post.url).toContain('/regenerate');
    expect(post.body).toMatchObject({ provider: 'mock', model: 'mock-fast', expected_last_message_id: 'a1' });
  });

  it('a login page instead of the stream: AuthError, banner, no reconcile loop', async () => {
    const id = uuid();
    const { view } = await openWith(id, (req) => {
      if (req.method === 'POST') return new Response('<html>login</html>', { status: 200, headers: { 'Content-Type': 'text/html' } });
      throw new Error('unexpected ' + req.method + ' ' + req.url);
    });
    const before = gets(id).length;
    expect(await chat.send('q')).toBe(false);
    expect(ui.authExpired).toBe(true);
    expect(gets(id).length).toBe(before);
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
  });

  it('an HTML 401 from the proxy is an expired session', async () => {
    const id = uuid();
    await openWith(id, () => new Response('<html>401</html>', { status: 401, headers: { 'Content-Type': 'text/html' } }));
    expect(await chat.send('q')).toBe(false);
    expect(ui.authExpired).toBe(true);
  });

  it('stop while creating a new conversation does not start the turn', async () => {
    chat.openDraft();
    let release!: () => void;
    const created = conversation(uuid());
    handler = async (req) => {
      if (req.method === 'POST' && req.url === '/api/conversations') {
        await new Promise<void>((r) => (release = r));
        return json(201, created);
      }
      throw new Error('unexpected ' + req.method + ' ' + req.url);
    };
    const p = chat.send('hello');
    await until(() => !!release);
    chat.stop();
    release();
    expect(await p).toBe(false);
    expect(requests.some((r) => r.url.endsWith('/messages'))).toBe(false);
  });

  it('serialises model PATCHes and ignores stale responses', async () => {
    const id = uuid();
    const order: string[] = [];
    const { c, view } = await openWith(id, async (req) => {
      if (req.method === 'PATCH') {
        const model = req.body!.model as string;
        order.push('start ' + model);
        await new Promise((r) => setTimeout(r, model === 'a' ? 60 : 5));
        order.push('end ' + model);
        return json(200, { ...c, model, updated_at: '2026-01-02T00:00:00Z' });
      }
      return detail(c, []);
    });
    const p1 = chat.setModel('mock', 'a');
    const p2 = chat.setModel('mock', 'b');
    expect(view.conversation!.model).toBe('b');
    await Promise.all([p1, p2]);
    expect(order).toEqual(['start a', 'end a', 'start b', 'end b']);
    expect(view.conversation!.model).toBe('b');
    expect(view.conversation!.title).toBe('t');
  });
});

describe('restored and partially saved answers', () => {
  it('restored after a failed regenerate: reloads the server state', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: null, assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'provider failed', kind: 'provider', assistant_message: msg('a2', 'assistant', 'x', { status: 'error' }), restored: true }],
        ]);
      }
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    const before = gets(id).length;
    await chat.regenerate();
    expect(gets(id).length).toBeGreaterThan(before);
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
    // The Korean headline of the kind; the owner also gets the server's text.
    expect(ui.toasts.some((t) => t.text === '모델 제공자 쪽 오류로 응답하지 못했습니다.' && t.detail === 'provider failed')).toBe(true);
  });

  it('restored after a failed edit keeps the editor open', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'new'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'boom', kind: 'provider', assistant_message: null, restored: true }],
        ]);
      }
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    view.edit = { messageId: 'u1', text: 'new' };
    expect(await chat.edit('u1', 'new')).toBe(true);
    expect(view.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
    expect(view.edit).toEqual({ messageId: 'u1', text: 'new' });
    view.edit = null;
  });

  it('output_too_large is a saved answer with a note, no reload', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['delta', { text: 'lots' }],
          ['error', { error: 'too large', kind: 'output_too_large', assistant_message: msg('a2', 'assistant', 'lots', { error: 'output_too_large' }), restored: false }],
        ]);
      }
      throw new Error('unexpected reload');
    });
    expect(await chat.send('q')).toBe(true);
    expect(view.messages.at(-1)).toMatchObject({ status: 'complete', error: 'output_too_large', content: 'lots' });
    expect(ui.toasts.length).toBe(0);
  });

  it('failed final save (assistant_message null): reconciles', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['error', { error: 'lease lost', kind: 'lease_lost', assistant_message: null }],
        ]);
      }
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'q'), msg('a2', 'assistant', 'saved', { status: 'interrupted' })]);
    });
    expect(await chat.send('q')).toBe(true);
    expect(view.messages.at(-1)).toMatchObject({ id: 'a2', status: 'interrupted', content: 'saved' });
  });

  it('413 conversation_too_large offers 새 채팅에서 계속 with the prompt', async () => {
    const id = uuid();
    await openWith(id, (req) => {
      if (req.method === 'POST') return new Response(JSON.stringify({ error: 'too big', code: 'conversation_too_large' }), { status: 413, headers: { 'Content-Type': 'application/json', 'X-Request-Id': 'req-1' } });
      return detail(conversation(id), []);
    });
    expect(await chat.send('my prompt')).toBe(false);
    const t = ui.toasts.find((x) => x.action?.label === '새 채팅에서 계속');
    expect(t?.detail).toContain('요청 ID req-1');
    t!.action!.run();
    expect(chat.current.id).toBe('');
    expect(chat.current.draftText).toContain('my prompt');
    chat.current.draftText = '';
  });

  it('429 busy is reported as too many streams', async () => {
    const id = uuid();
    const { c } = await openWith(id, (req) => {
      if (req.method === 'POST') return json(429, { error: 'too many', code: 'busy' });
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    expect(await chat.send('q')).toBe(false);
    expect(ui.toasts.some((t) => t.text.includes('너무 많습니다'))).toBe(true);
  });
});

describe('state across views and overlapping requests', () => {
  it('a retry toast never regenerates another conversation', async () => {
    const a = uuid();
    const { c } = await openWith(a, (req) => {
      if (req.method === 'POST') return json(500, { error: 'boom', code: 'internal' });
      return detail(conversation(a), []);
    });
    await chat.regenerate();
    const retry = ui.toasts.find((t) => t.action?.label === '다시 시도')!;
    expect(retry).toBeTruthy();
    const b = uuid();
    handler = () => detail(conversation(b), [msg('ub', 'user', 'b'), msg('ab', 'assistant', 'b')]);
    chat.open(b);
    await until(() => chat.current.messages.length === 2);
    requests = [];
    retry.action!.run();
    await new Promise((r) => setTimeout(r, 50));
    expect(requests.some((r) => r.method === 'POST')).toBe(false);
    expect(ui.toasts.some((t) => t.text.includes('다시 시도하지 않았습니다'))).toBe(true);
    void c;
  });

  it('an older GET does not overwrite a completed PATCH (view and sidebar)', async () => {
    const id = uuid();
    const c = conversation(id);
    let releaseGet!: () => void;
    let releaseList!: () => void;
    const { view } = await openWith(id, async (req) => {
      if (req.method === 'PATCH') return json(200, { ...c, model: 'b', updated_at: '2026-01-02T00:00:00Z' });
      if (req.url.startsWith('/api/conversations?')) {
        await new Promise<void>((r) => (releaseList = r));
        return json(200, { conversations: [{ ...c, system_prompt: undefined }], next_cursor: null });
      }
      await new Promise<void>((r) => (releaseGet = r));
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    conversations.upsert(c);
    conversations.loaded = true;
    conversations.error = '';
    const refreshing = view.refresh();
    const listing = conversations.refreshTop();
    await until(() => !!releaseGet && !!releaseList);
    await chat.setModel('mock', 'b'); // completes before the reads answer
    releaseGet();
    releaseList();
    await Promise.all([refreshing, listing]);
    expect(view.conversation!.model).toBe('b');
    expect(conversations.items.find((x) => x.id === id)!.model).toBe('b');
    expect(conversations.pending(id, 'model')).toBe(false);
  });

  it('first turn keeps the model selected when send began; draft text typed meanwhile moves to the new id', async () => {
    models.providers = [{ id: 'mock', name: 'Mock', models: [{ id: 'mock-fast', name: 'F' }, { id: 'other', name: 'O' }] }];
    await chat.setModel('mock', 'mock-fast');
    chat.openDraft();
    const created = conversation(uuid());
    let release!: () => void;
    handler = async (req) => {
      if (req.method === 'POST' && req.url === '/api/conversations') {
        await new Promise<void>((r) => (release = r));
        return json(201, created);
      }
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: created, user_message: msg('u1', 'user', 'hi'), assistant_message: msg('a1', 'assistant', '', { status: 'streaming' }) }],
          ['done', { assistant_message: msg('a1', 'assistant', 'ok') }],
        ]);
      }
      return detail(created, []);
    };
    const home = chat.current;
    const p = chat.send('hi');
    await until(() => !!release);
    await chat.setModel('mock', 'other'); // changes the draft selection mid-create
    home.draftText = 'typed meanwhile';
    release();
    expect(await p).toBe(true);
    const post = requests.find((r) => r.url.endsWith('/messages'))!;
    expect(post.body).toMatchObject({ provider: 'mock', model: 'mock-fast', expected_last_message_id: '' });
    const create = requests.find((r) => r.url === '/api/conversations')!;
    expect(create.body).toMatchObject({ model: 'mock-fast' });
    expect(localStorage.getItem('draft:' + created.id)).toBe('typed meanwhile');
    await new Promise((r) => setTimeout(r, 500)); // past the debounce
    expect(localStorage.getItem('draft:home')).toBeNull();
    expect(localStorage.getItem('draft:' + created.id)).toBe('typed meanwhile');
    home.draftText = '';
    models.providers = [];
  });

  it('export refreshes a stale cached view first', async () => {
    const id = uuid();
    const c = conversation(id, { title: 'exp' });
    const { view } = await openWith(id, () =>
      detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'from other tab'), msg('a2', 'assistant', 'new')]),
    );
    expect(view.messages).toHaveLength(2);
    let blob: Blob | null = null;
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: (b: Blob) => ((blob = b), 'blob:x'), revokeObjectURL: () => {} }));
    HTMLAnchorElement.prototype.click = () => {};
    await chat.exportConversation(id, 'download');
    expect(blob).not.toBeNull();
    const text = await blob!.text();
    expect(text).toContain('from other tab');
  });
});

describe('lastServerId', () => {
  it('skips temp ids and returns "" for an empty conversation', async () => {
    const { lastServerId } = await import('./turn');
    expect(lastServerId([])).toBe('');
    expect(lastServerId([msg('u1', 'user', 'a'), msg('tmp-x', 'user', 'b')])).toBe('u1');
  });
});

describe('parts, attachments and notices', () => {
  const att = (id: string, extra: Partial<AttachmentMeta> = {}): AttachmentMeta => ({
    id, filename: id + '.png', mime_type: 'image/png', size_bytes: 10, width: 10, height: 10, ...extra,
  });

  it('builds thinking and text parts; flushes batched deltas before part_end', async () => {
    const id = uuid();
    let seen: Message | undefined;
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming', parts: null }), build: 'dev' }],
          ['part_start', { i: 0, part: { type: 'thinking' } }],
          ['part_delta', { i: 0, text: 'let me ' }],
          ['part_delta', { i: 0, text: 'think' }],
          ['delta', { i: 1, text: 'ab' }],
          // The final form of part 1: the batched "ab" must land before it, not after.
          ['part_end', { i: 1, part: { i: 1, type: 'text', text: 'abc' } }],
          ['notice', { kind: 'tools_effective', detail: { effort: 'high', requested_effort: 'max' } }],
        ], { drop: true });
      }
      // The reconciling read after the dropped stream: capture what the stream built.
      seen ??= JSON.parse(JSON.stringify(view.messages.find((m) => m.id === 'a2') ?? null));
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi'), msg('u2', 'user', 'q'), msg('a2', 'assistant', 'abc', { status: 'interrupted' })]);
    });
    await chat.send('q');
    expect(seen?.parts).toEqual([
      { i: 0, type: 'thinking', text: 'let me think' },
      { i: 1, type: 'text', text: 'abc' },
    ]);
    expect(seen?.effective_effort).toBe('high');
    view.invalidate();
  });

  it('done replaces the local parts with the server message', async () => {
    const id = uuid();
    const final = msg('a2', 'assistant', 'answer', { parts: [{ i: 0, type: 'thinking', text: 'T' }, { i: 1, type: 'text', text: 'answer' }] });
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['part_delta', { i: 0, text: 'T' }],
          ['delta', { i: 1, text: 'answer' }],
          ['done', { assistant_message: final }],
        ]);
      }
      return detail(c, []);
    });
    expect(await chat.send('q')).toBe(true);
    expect(view.messages.at(-1)!.parts).toEqual(final.parts);
    expect(view.messages.at(-1)!.content).toBe('answer');
  });

  it('attachments_omitted notice is told to the user', async () => {
    const id = uuid();
    const { c } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['notice', { kind: 'attachments_omitted', detail: { items: [{ id: 'x', filename: 'a.gif', reason: 'GIF 미지원' }] } }],
          ['delta', { i: 0, text: 'ok' }],
          ['done', { assistant_message: msg('a2', 'assistant', 'ok') }],
        ]);
      }
      return detail(c, []);
    });
    await chat.send('q');
    expect(ui.toasts.some((t) => t.text.includes('a.gif') && t.text.includes('GIF 미지원'))).toBe(true);
  });

  it('sends attachment ids (attachments only) and shows them on the temp message', async () => {
    const id = uuid();
    let tempAtts: AttachmentMeta[] | undefined;
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        tempAtts = view.messages.at(-2)!.attachments; // the user row, before the assistant placeholder
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', '', { attachments: [att('f1')] }), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['delta', { i: 0, text: 'seen' }],
          ['done', { assistant_message: msg('a2', 'assistant', 'seen') }],
        ]);
      }
      return detail(c, []);
    });
    view.attachments.setFrom([att('f1')]);
    expect(await chat.send('')).toBe(true);
    const post = requests.find((r) => r.method === 'POST')!;
    expect(post.body).toMatchObject({ content: '', attachment_ids: ['f1'] });
    expect(tempAtts?.map((a) => a.id)).toEqual(['f1']);
    expect(view.attachments.empty).toBe(true);
    expect(view.messages.at(-2)!.attachments?.[0].id).toBe('f1');
  });

  it('409 attachment_expired keeps the chips, marked expired', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return json(409, { error: 'gone', code: 'attachment_expired' });
      return detail(c, []);
    });
    view.attachments.setFrom([att('f9')]);
    expect(await chat.send('look')).toBe(false);
    expect(view.attachments.chips.map((x) => x.status)).toEqual(['expired']);
    expect(view.attachments.ready).toBe(false);
    expect(ui.toasts.some((t) => t.text.includes('다시 첨부'))).toBe(true);
    view.attachments.clear();
  });

  it('409 attachment_expired with ids marks only those chips', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return json(409, { error: 'gone', code: 'attachment_expired', attachment_ids: ['g2'] });
      return detail(c, []);
    });
    view.attachments.setFrom([att('g1'), att('g2')]);
    expect(await chat.send('look')).toBe(false);
    expect(view.attachments.chips.map((x) => [x.meta?.id, x.status])).toEqual([['g1', 'done'], ['g2', 'expired']]);
    view.attachments.clear();
  });

  it('tools_effective with effort "" records "not applied"', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['notice', { kind: 'tools_effective', detail: { effort: '', requested_effort: 'high' } }],
          ['delta', { i: 0, text: 'ok' }],
          ['done', { assistant_message: msg('a2', 'assistant', 'ok') }],
        ]);
      }
      return detail(c, []);
    });
    await chat.send('q');
    // The local field survives done (the server message does not carry it); '' = not applied.
    expect(view.messages.at(-1)!.effective_effort).toBe('');
  });

  it('tools_effective for tools and a pause_limit answer', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['notice', { kind: 'tools_effective', detail: { web_search: 'basic', web_fetch: false } }],
          ['part_start', { i: 0, part: { type: 'tool_call', tool: 'web_search', status: 'running' } }],
          ['delta', { i: 1, text: 'partial' }],
          ['notice', { kind: 'pause_limit', detail: { continuations: 5 } }],
          [
            'error',
            {
              error: 'the tool run took too many steps and was stopped',
              kind: 'pause_limit',
              restored: false,
              assistant_message: msg('a2', 'assistant', 'partial', {
                status: 'interrupted',
                error: 'pause_limit',
                parts: [
                  { i: 0, type: 'tool_call', tool: 'web_search', status: 'incomplete' },
                  { i: 1, type: 'text', text: 'partial' },
                ],
              }),
            },
          ],
        ]);
      }
      return detail(c, []);
    });
    await chat.send('q');
    const last = view.messages.at(-1)!;
    expect(last.effective_tools).toEqual({ web_search: 'basic', web_fetch: false });
    expect(last.status).toBe('interrupted');
    expect(last.error).toBe('pause_limit');
    expect(last.error_kind).toBe('pause_limit');
    expect(last.parts?.[0]).toMatchObject({ type: 'tool_call', status: 'incomplete' });
  });

  it('code execution: file events add generated files during the stream; files_failed is told', async () => {
    const id = uuid();
    const png: AttachmentMeta = { id: 'g1', filename: 'plot.png', mime_type: 'image/png', size_bytes: 9, width: 10, height: 10 };
    let seenDuringStream = 0;
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: c, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['part_start', { i: 0, part: { type: 'code', language: 'bash', code: '', status: 'running', tool: 'bash' } }],
          ['part_end', { i: 0, part: { type: 'code', language: 'bash', code: 'python3 plot.py', status: 'done', tool: 'bash' } }],
          ['part_end', { i: 1, part: { type: 'code_result', code_i: 0, stdout: 'ok', outcome: 'ok' } }],
          ['part_end', { i: 1, part: { type: 'code_result', code_i: 0, stdout: 'ok', outcome: 'ok', files: ['g1'] } }],
          ['file', { i: 1, attachment: png }],
          ['file', { i: 1, attachment: png }],
          ['notice', { kind: 'files_failed', detail: { count: 1 } }],
          [
            'done',
            {
              assistant_message: msg('a2', 'assistant', '', {
                file_count: 1,
                attachments: [png],
                parts: [
                  { i: 0, type: 'code', language: 'bash', code: 'python3 plot.py', status: 'done', tool: 'bash' },
                  { i: 1, type: 'code_result', code_i: 0, stdout: 'ok', outcome: 'ok', files: ['g1'], files_failed: 1 },
                ],
              }),
            },
          ],
        ]);
      }
      return detail(c, []);
    });
    const orig = ui.toast.bind(ui);
    const toasts: string[] = [];
    ui.toast = ((text: string) => {
      toasts.push(text);
      seenDuringStream = view.messages.at(-1)?.attachments?.length ?? 0;
      return orig(text);
    }) as typeof ui.toast;
    try {
      await chat.send('q');
    } finally {
      ui.toast = orig;
    }
    // The file event (deduplicated) was applied before the notice.
    expect(seenDuringStream).toBe(1);
    expect(toasts.some((t) => t.includes('1개를 저장하지 못했습니다'))).toBe(true);
    const last = view.messages.at(-1)!;
    expect(last.status).toBe('complete');
    expect(last.attachments?.map((a) => a.id)).toEqual(['g1']);
    expect(last.parts?.[1]).toMatchObject({ type: 'code_result', files: ['g1'] });
  });

  it('a failed send restores the chips', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'POST') return json(500, { error: 'boom', code: 'internal' });
      return detail(c, []);
    });
    view.attachments.setFrom([att('f2')]);
    expect(await chat.send('x')).toBe(false);
    expect(view.attachments.metas.map((m) => m.id)).toEqual(['f2']);
    expect(JSON.parse(localStorage.getItem('attach:' + id) ?? '[]')[0].id).toBe('f2');
    view.attachments.clear();
  });

  it('settings PATCH is optimistic and reverted on failure', async () => {
    const id = uuid();
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'PATCH') return json(500, { error: 'nope', code: 'internal' });
      return detail(c, []);
    });
    const p = chat.setSettings({ show_thinking: true });
    expect(view.conversation!.settings).toEqual({ show_thinking: true });
    await p;
    expect(view.conversation!.settings ?? {}).toEqual({});
    const patch = requests.find((r) => r.method === 'PATCH')!;
    expect(patch.body).toEqual({ settings: { show_thinking: true } });
  });

  it('a turn carries the just-changed settings while their PATCH is pending; older PATCH responses do not clobber', async () => {
    const id = uuid();
    const patches: { body: unknown; resolve: (r: Response) => void }[] = [];
    const { c, view } = await openWith(id, (req) => {
      if (req.method === 'PATCH') return new Promise<Response>((resolve) => patches.push({ body: req.body, resolve }));
      if (req.method === 'POST') {
        return sse([
          ['message', { conversation: { ...c, settings: { effort: 'high' } }, user_message: msg('u2', 'user', 'q'), assistant_message: msg('a2', 'assistant', '', { status: 'streaming' }) }],
          ['delta', { i: 0, text: 'ok' }],
          ['done', { assistant_message: msg('a2', 'assistant', 'ok') }],
        ]);
      }
      return detail(c, []);
    });
    const p1 = chat.setSettings({ effort: 'low' });
    const p2 = chat.setSettings({ effort: 'high' });
    expect(await chat.send('q')).toBe(true);
    const post = requests.find((r) => r.method === 'POST')!;
    expect(post.body).toMatchObject({ settings: { effort: 'high' } });
    await until(() => patches.length === 1);
    patches[0].resolve(json(200, { ...c, settings: { effort: 'low' } }));
    await p1;
    expect(view.conversation!.settings).toEqual({ effort: 'high' });
    await until(() => patches.length === 2);
    patches[1].resolve(json(200, { ...c, settings: { effort: 'high' } }));
    await p2;
    expect(view.conversation!.settings).toEqual({ effort: 'high' });
  });

  it('regenerate and edit bodies carry the settings', async () => {
    const id = uuid();
    const { c } = await openWith(id, (req) => {
      if (req.method === 'PATCH') return json(200, { ...c, settings: { show_thinking: true } });
      if (req.method === 'POST') return json(500, { error: 'x', code: 'internal' });
      return detail(c, [msg('u1', 'user', 'hello'), msg('a1', 'assistant', 'hi')]);
    });
    await chat.setSettings({ show_thinking: true });
    await chat.regenerate();
    await chat.edit('u1', 'changed');
    const posts = requests.filter((r) => r.method === 'POST');
    expect(posts.map((p) => p.url.split('/').pop())).toEqual(['regenerate', 'edit']);
    for (const p of posts) expect(p.body).toMatchObject({ settings: { show_thinking: true } });
  });

  it('a draft chat sends its settings with createConversation', async () => {
    chat.openDraft();
    // (An earlier test turned thinking on in a conversation: new chats follow that.)
    chat.draft.settings = { web_search: true, code_execution: true };
    const created = conversation(uuid(), { settings: { effort: 'low' } });
    handler = (req) => {
      if (req.method === 'POST' && req.url === '/api/conversations') return json(201, created);
      if (req.method === 'POST') return json(500, { error: 'x', code: 'internal' });
      if (req.method === 'DELETE') return new Response(null, { status: 204 });
      return detail(created, []);
    };
    await chat.setSettings({ effort: 'low' });
    expect(chat.settings).toEqual({ web_search: true, code_execution: true, effort: 'low' });
    await chat.send('hi');
    const create = requests.find((r) => r.url === '/api/conversations')!;
    expect(create.body).toMatchObject({ settings: { web_search: true, code_execution: true, effort: 'low' } });
    // The first message was refused: the draft keeps its settings (see "failed first send").
    expect(chat.draft.settings).toEqual({ web_search: true, code_execution: true, effort: 'low' });
    await chat.setSettings({ effort: '' });
  });
});
