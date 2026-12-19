// Connectors (MCP servers) with fetch mocked: adding one and going to its
// login page, returning from it, permissions, the approval card, and which
// connectors a chat uses.
import '../../test/setupDom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount, type Component } from 'svelte';
import { json, mockFetch, type Handler, type Req } from '../../test/fetchMock';
import ConnectorsPage from './ConnectorsPage.svelte';
import ConnectorCall from '../components/parts/ConnectorCall.svelte';
import ToolsPopover from '../components/ToolsPopover.svelte';
import { browser, connectors } from '../state/connectors.svelte';
import { chat } from '../state/chat.svelte';
import { models } from '../state/models.svelte';
import { mode } from '../mode.svelte';
import { parse } from '../router.svelte';
import { ui } from '../state/ui.svelte';
import { messageVisible, textProjection } from '../parts';
import type { Connector } from './api';
import type { Message, ModelCaps, Part } from '../types';

const ID = '11111111-2222-4333-8444-555555555555';
const APPROVAL = '99999999-2222-4333-8444-555555555555';
const connector = (over: Partial<Connector> = {}): Connector => ({
  id: ID, name: 'Notes', slug: 'notes', url: 'https://notes.example/mcp', description: '', auth_type: 'none', default_mode: 'auto', tool_modes: {},
  authorized: true, header_names: [], client_id: '', info: null, tools: [], tools_at: null, last_error: '', created_at: '2026-12-17T00:00:00Z', ...over,
});
const TOOLS = [
  { name: 'list_notes', title: 'List notes', read_only: true },
  { name: 'create_note', title: 'Create a note', read_only: false },
];

const fail = (status: number, code: string, error: string) => json(status, { error, code });

let target: HTMLElement;
let comps: ReturnType<typeof mount>[] = [];
let log: Req[];
let setHandler: (h: Handler) => void;
const $ = <T extends HTMLElement = HTMLElement>(sel: string) => document.querySelector<T>(sel);
const render = (C: unknown, props: Record<string, unknown> = {}) => {
  comps.push(mount(C as Component<Record<string, unknown>>, { target, props }));
  flushSync();
};
const settle = async () => {
  for (let i = 0; i < 10; i++) await new Promise((r) => setTimeout(r, 0));
  flushSync();
};
const calls = () => log.map((r) => `${r.method} ${r.url}`);
const type = (sel: string, v: string) => {
  const el = $<HTMLInputElement>(sel)!;
  el.value = v;
  el.dispatchEvent(new Event(el.tagName === 'SELECT' ? 'change' : 'input', { bubbles: true }));
  flushSync();
};

beforeEach(() => {
  target = document.createElement('div');
  document.body.append(target);
  const m = mockFetch(() => json(404, { error: 'not found', code: 'not_found' }));
  log = m.requests;
  setHandler = (h) => void m.set(h);
  connectors.list = [];
  connectors.loaded = false;
  connectors.unavailable = false;
  connectors.secrets = true;
  for (const t of ui.toasts) ui.dismiss(t.id);
  history.replaceState(null, '', '/connectors');
});
afterEach(() => {
  for (const c of comps) void unmount(c);
  comps = [];
  target.remove();
  vi.restoreAllMocks();
  mode.setGuest('');
  localStorage.clear();
});

it('/connectors is an owner route', () => {
  expect(parse('/connectors')).toEqual({ name: 'connectors' });
  expect(parse('/connectors', false)).toEqual({ name: 'home' });
});

describe('connectors page', () => {
  it('adds a server and goes to its login page when it wants one', async () => {
    const go = vi.spyOn(browser, 'go').mockImplementation(() => {});
    setHandler((req) => {
      switch (`${req.method} ${req.url}`) {
        case 'GET /api/connectors':
          return json(200, { connectors: [], secrets: true });
        case 'POST /api/connectors':
          return json(201, connector({ name: String(req.body?.name) }));
        case `POST /api/connectors/${ID}/refresh`:
          return fail(409, 'connector_auth_required', 'the server requires authorization');
        case `PATCH /api/connectors/${ID}`:
          return json(200, connector({ auth_type: 'oauth', authorized: false }));
        case `POST /api/connectors/${ID}/authorize`:
          return json(200, { url: 'https://auth.example/authorize?state=x' });
      }
      return fail(404, 'not_found', req.url);
    });
    render(ConnectorsPage);
    await settle();
    $('[data-add-connector]')!.click();
    flushSync();
    type('[data-connector-url]', 'https://mcp.notion.com/mcp');
    $<HTMLFormElement>('#connector-form')!.requestSubmit();
    await settle();
    expect(log.find((r) => r.method === 'POST' && r.url === '/api/connectors')?.body).toEqual({
      name: 'notion.com', url: 'https://mcp.notion.com/mcp', description: '', auth_type: 'none',
    });
    expect(log.find((r) => r.method === 'PATCH')?.body).toEqual({ auth_type: 'oauth' });
    expect(go).toHaveBeenCalledWith('https://auth.example/authorize?state=x');
  });

  it('loads the tools after a login, without starting another one', async () => {
    const go = vi.spyOn(browser, 'go').mockImplementation(() => {});
    history.replaceState(null, '', `/connectors?connected=1&connector=${ID}`);
    setHandler((req) => {
      if (req.method === 'GET') return json(200, { connectors: [connector({ auth_type: 'oauth' })], secrets: true });
      return fail(409, 'connector_auth_required', 'the server requires authorization');
    });
    render(ConnectorsPage);
    await settle();
    expect(calls()).toContain(`POST /api/connectors/${ID}/refresh`);
    expect(calls()).not.toContain(`POST /api/connectors/${ID}/authorize`);
    expect(go).not.toHaveBeenCalled();
    expect(location.search).toBe('');
    expect(ui.toasts.at(-1)?.text).toContain('로그인(인증)이 필요합니다');
  });

  it('never opens a login address that is not http(s)', async () => {
    const go = vi.spyOn(browser, 'go').mockImplementation(() => {});
    setHandler(() => json(200, { url: 'javascript:alert(1)' }));
    await expect(connectors.connect(connector({ auth_type: 'oauth', authorized: false }))).rejects.toThrow();
    expect(go).not.toHaveBeenCalled();
  });

  it('shows the tools and saves a permission', async () => {
    setHandler((req) => {
      if (req.method === 'GET') return json(200, { connectors: [connector({ tools: TOOLS, tools_at: '2026-12-17T00:00:00Z' })], secrets: false });
      return json(200, connector({ tools: TOOLS, tools_at: '2026-12-17T00:00:00Z', tool_modes: { create_note: 'off' } }));
    });
    render(ConnectorsPage);
    await settle();
    expect($('[data-connector-status]')?.textContent).toBe('연결됨');
    $('[data-tools-toggle]')!.click();
    flushSync();
    expect(document.querySelectorAll('[data-tool]')).toHaveLength(2);
    type('[data-tool="create_note"] select', 'off');
    await settle();
    expect(log.at(-1)?.body).toEqual({ tool_modes: { create_note: 'off' } });
    expect($<HTMLSelectElement>('[data-tool="create_note"] select')!.value).toBe('off');
    // Without a server key only servers without credentials can be added.
    $('[data-add-connector]')!.click();
    flushSync();
    expect($('[data-no-key]')).not.toBeNull();
  });
});

describe('connector calls in an answer', () => {
  const call = (over: Record<string, unknown>) => ({ i: 1, type: 'mcp_call', action: 'call', status: 'waiting', server: 'notes', server_name: 'Notes', tool: 'create_note', tool_title: 'Create a note', input: '{"text":"hi"}', approval: APPROVAL, ...over });

  it('asks for approval and sends the decision once', async () => {
    setHandler(() => new Response(null, { status: 204 }));
    render(ConnectorCall, { part: call({}) });
    expect($('[data-mcp-input]')?.textContent).toBe('{\n  "text": "hi"\n}');
    $('[data-allow]')!.click();
    $('[data-allow]')!.click();
    await settle();
    expect(log).toHaveLength(1);
    expect(log[0].url).toBe(`/api/tool-approvals/${APPROVAL}`);
    expect(log[0].body).toEqual({ decision: 'allow', always: false });
    expect($<HTMLButtonElement>('[data-deny]')!.disabled).toBe(true);
  });

  it('can allow a tool for good, and lets the user retry after a failure', async () => {
    setHandler(() => fail(500, 'internal', 'boom'));
    render(ConnectorCall, { part: call({}) });
    $('[data-always]')!.click();
    await settle();
    expect(log[0].body).toEqual({ decision: 'allow', always: true });
    expect($<HTMLButtonElement>('[data-allow]')!.disabled).toBe(false);
  });

  it('shows results as text and folds finished calls', () => {
    render(ConnectorCall, { part: call({ status: 'done', approval: undefined, output: '<img src=x onerror=alert(1)>' }) });
    expect($('[data-mcp-approval]')).toBeNull();
    expect($('[data-mcp-output]')).toBeNull();
    $('[data-mcp-call] button')!.click();
    flushSync();
    expect($('[data-mcp-output]')?.textContent).toBe('<img src=x onerror=alert(1)>');
    expect($('img')).toBeNull();
  });

  it('is not an answer by itself and is left out of copies', () => {
    const parts = [{ i: 0, type: 'text', text: 'Let me see.' }, call({ status: 'done' }), { i: 2, type: 'text', text: 'Done.' }] as Part[];
    expect(textProjection({ content: 'x', parts })).toBe('Let me see.\n\nDone.');
    expect(messageVisible({ content: '', parts: [parts[1]] } as Message)).toBe(false);
  });
});

describe('connectors of a chat', () => {
  const caps = (client_tools: boolean): ModelCaps => ({ images: false, pdf: false, gif: false, thinking_display: false, efforts: [], web_search: false, web_fetch: false, code_execution: false, client_tools });
  beforeEach(() => {
    connectors.list = [connector(), connector({ id: ID.replace('1', '2'), name: 'Login', slug: 'login', auth_type: 'oauth', authorized: false })];
    connectors.loaded = true;
    models.providers = [{ id: 'p', name: 'P', models: [{ id: 'm', name: 'M', caps: caps(true) }, { id: 'plain', name: 'Plain', caps: caps(false) }] }];
    chat.openDraft();
    chat.draft.provider = 'p';
    chat.draft.model = 'm';
    chat.draft.settings = {};
  });

  it('new chats use the connected ones, unless turned off', () => {
    expect(chat.settings.connectors).toEqual([ID]);
    render(ToolsPopover);
    $('[data-tools-button]')!.click();
    flushSync();
    const sw = $<HTMLInputElement>('[data-toggle="connector-notes"]')!;
    expect(sw.checked).toBe(true);
    expect($<HTMLInputElement>('[data-toggle="connector-login"]')!.disabled).toBe(true);
    sw.click();
    flushSync();
    expect(chat.settings.connectors).toEqual([]);
    expect(connectors.defaults).toEqual([]);
    chat.draft.settings = {}; // the next new chat
    expect(chat.settings.connectors).toBeUndefined();
    expect(localStorage.getItem('connectorsOff')).toBe(JSON.stringify([ID]));
    connectors.setDefault(ID, true);
  });

  it('a model without function calling cannot use them', () => {
    chat.draft.model = 'plain';
    render(ToolsPopover);
    $('[data-tools-button]')!.click();
    flushSync();
    expect($<HTMLInputElement>('[data-toggle="connector-notes"]')!.disabled).toBe(true);
    expect($('[data-connector-section]')?.textContent).toContain('도구 호출을 지원하지 않습니다');
  });

  it('guests have none', () => {
    mode.setGuest('abcdefghijk2');
    expect(chat.settings.connectors).toBeUndefined();
  });
});
