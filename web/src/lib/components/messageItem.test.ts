// MessageItem: Korean answer errors with kind-specific actions, a retry
// that failed again, the waiting status and its one-time hint announcement,
// grouped tool calls, expanded tool-call rows and long user messages.
import '../../test/setupDom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount, type Component } from 'svelte';
import MessageItem from './MessageItem.svelte';
import SearchLine from './parts/SearchLine.svelte';
import { chat } from '../state/chat.svelte';
import { ui } from '../state/ui.svelte';
import { models } from '../state/models.svelte';
import { mode } from '../mode.svelte';
import type { Message } from '../types';

const msg = (over: Partial<Message> = {}): Message => ({
  id: 'a1', conversation_id: '', parent_id: null, role: 'assistant', content: '', provider: 'anthropic', model: 'haiku',
  status: 'complete', error: '', input_tokens: null, output_tokens: null, created_at: new Date().toISOString(), updated_at: new Date().toISOString(),
  ...over,
});

let target: HTMLElement;
let comp: ReturnType<typeof mount> | undefined;
const render = (props: Record<string, unknown>, C: unknown = MessageItem) => {
  comp = mount(C as Component<Record<string, unknown>>, { target, props });
  flushSync();
};
const $ = (sel: string) => target.querySelector<HTMLElement>(sel);

beforeEach(() => {
  target = document.createElement('div');
  document.body.appendChild(target);
  models.providers = [
    { id: 'anthropic', name: 'Claude', models: [{ id: 'haiku', name: 'Haiku', caps: { images: true, pdf: false, gif: false, thinking_display: true, efforts: [], web_search: true, web_fetch: false, code_execution: false } }] },
  ];
  models.loaded = true;
  chat.openDraft();
});
afterEach(() => {
  if (comp) unmount(comp);
  comp = undefined;
  target.remove();
  chat.current.retryFailed = null;
  mode.setGuest('');
  vi.useRealTimers();
});

describe('text split at citations', () => {
  const cells = ['| 항목 | A | B |\n|---|---|---|\n| AA 종합 지수 | ', '**64.8**', ' | ', '61.6', ' |\n| Vals 종합 지수 | ', '70.03%', ' | ', '**71.74%**', ' |\n\n끝 ', '~~취소~~', '는 **굵게', '** 끝'];
  const parts: Message['parts'] = [
    { i: 0, type: 'tool_call', tool: 'web_search', status: 'done' },
    { i: 1, type: 'sources', web: [{ url: 'https://ex.com', title: 'Ex' }] },
    ...cells.map((text, k) => ({ i: k + 2, type: 'text' as const, text })),
  ];

  it('renders the answer as one document', () => {
    render({ message: msg({ content: cells.join(''), parts }), isLast: true });
    expect(target.querySelectorAll('.markdown').length).toBe(1);
    expect([...target.querySelectorAll('tr')].map((r) => [...r.children].map((c) => c.textContent))).toEqual([
      ['항목', 'A', 'B'],
      ['AA 종합 지수', '64.8', '61.6'],
      ['Vals 종합 지수', '70.03%', '71.74%'],
    ]);
    expect($('.markdown > p')?.textContent).toBe('끝 취소는 굵게 끝');
    expect($('del')?.textContent).toBe('취소');
    expect([...target.querySelectorAll('.markdown > p strong')].map((e) => e.textContent)).toEqual(['굵게']);
  });

  it('is still the streaming text after a late sources part (one caret)', () => {
    render({ message: msg({ status: 'streaming', content: 'ab', parts: [{ i: 0, type: 'text', text: 'a' }, { i: 1, type: 'text', text: 'b' }, { i: 2, type: 'sources', web: [] }] }), isLast: true, busy: true });
    expect(target.querySelectorAll('.streaming-caret').length).toBe(1);
    expect($('.streaming-caret')?.textContent?.trim()).toBe('ab');
    expect($('.caret-only')).toBeNull();
  });
});

describe('answer errors', () => {
  it('shows the Korean headline, the server text under 자세히 (owner) and kind actions', () => {
    render({ message: msg({ status: 'error', error: 'Anthropic: the API is overloaded (529)', error_kind: 'overloaded' }), isLast: true, onRegenerate: () => {} });
    const n = $('[data-notice]')!;
    const headline = n.querySelector('span.text-danger')?.textContent ?? '';
    expect(headline).toMatch(/[가-힣]/);
    expect(headline).not.toMatch(/overloaded/);
    expect($('[data-error-detail]')?.textContent).toContain('Anthropic: the API is overloaded (529)');
    expect([...n.querySelectorAll('button')].map((b) => b.textContent?.trim())).toEqual(['다시 시도', '다른 모델로…']);
  });

  it('offers no retry for an auth error, and hides the detail from guests', () => {
    mode.setGuest('lid');
    render({ message: msg({ status: 'error', error: 'invalid x-api-key', error_kind: 'auth' }), isLast: true, onRegenerate: () => {} });
    expect($('[data-error-detail]')).toBeNull();
    expect([...$('[data-notice]')!.querySelectorAll('button')].map((b) => b.textContent?.trim())).not.toContain('다시 시도');
  });

  it('says that a retry failed again, with the new error', () => {
    chat.current.retryFailed = { messageId: 'a1', at: Date.now(), error: 'the model only thought and did not produce an answer', kind: 'thinking_only' };
    render({ message: msg({ status: 'error', error: 'mock: simulated upstream error', error_kind: 'provider' }), isLast: true, onRegenerate: () => {} });
    expect($('[data-retry-failed]')?.textContent).toContain('다시 시도했지만 실패했습니다');
    expect($('[data-error-detail]')?.textContent).toContain('only thought');
  });
});

describe('waiting for the first token', () => {
  it('shows the caret, then the elapsed time, then the hint', () => {
    vi.useFakeTimers();
    render({ message: msg({ id: 'tmp-1', status: 'streaming' }), isLast: true });
    expect($('.caret-only')).not.toBeNull();
    vi.advanceTimersByTime(3000);
    flushSync();
    expect($('[data-wait-status]')?.textContent).toContain('응답을 기다리는 중 · 3초');
    expect($('.wait-status-hint')).toBeNull();
    vi.advanceTimersByTime(18000);
    flushSync();
    expect($('.wait-status-hint')?.textContent).toContain('모델이 생각 중일 수 있어요');
  });

  it('is gone once a part shows', () => {
    render({ message: msg({ status: 'streaming', parts: [{ i: 0, type: 'text', text: '안녕' }] }), isLast: true });
    expect($('[data-wait-status]')).toBeNull();
  });

  it('is announced once through the app-wide live region, not as a status inside the transcript', () => {
    vi.useFakeTimers();
    const spy = vi.spyOn(ui, 'announce');
    chat.openDraft();
    const m: Message = {
      id: 'tmp-w', conversation_id: '', parent_id: null, role: 'assistant', content: '', provider: 'anthropic', model: 'haiku',
      status: 'streaming', error: '', input_tokens: null, output_tokens: null, created_at: new Date().toISOString(), updated_at: new Date().toISOString(),
    };
    render({ message: m, isLast: true });
    vi.advanceTimersByTime(19_000);
    flushSync();
    expect(spy).not.toHaveBeenCalledWith(expect.stringContaining('생각 중'));
    vi.advanceTimersByTime(3_000);
    flushSync();
    expect($('.wait-status-hint')).not.toBeNull();
    expect($('.wait-status-hint')!.getAttribute('role')).toBeNull();
    vi.advanceTimersByTime(5_000);
    flushSync();
    expect(spy.mock.calls.filter(([t]) => t.includes('생각 중'))).toHaveLength(1);
    spy.mockRestore();
  });
});

describe('tool calls', () => {
  it('groups adjacent calls into one row (closed when done), keeping data-tool-call rows', () => {
    render({
      message: msg({
        content: '답',
        parts: [
          { i: 0, type: 'tool_call', tool: 'web_search', input: { query: 'a' }, status: 'done' },
          { i: 1, type: 'tool_call', tool: 'web_search', input: { query: 'b' }, status: 'error', error: 'too_many_requests' },
          { i: 2, type: 'tool_call', tool: 'web_fetch', input: { url: 'https://example.com/' }, status: 'done' },
          { i: 3, type: 'text', text: '답' },
        ],
      }),
    });
    const g = $('[data-tool-group]')!;
    const btn = g.querySelector('button')!;
    expect(btn.textContent?.replace(/\s+/g, ' ')).toContain('웹 검색 2회 · 페이지 1개 읽음');
    expect(btn.textContent).toContain('1개 오류');
    expect(btn.getAttribute('aria-expanded')).toBe('false');
    expect(g.querySelectorAll('[data-tool-call]').length).toBe(3);
    btn.click();
    flushSync();
    expect(btn.getAttribute('aria-expanded')).toBe('true');
  });

  it('is open while a call runs', () => {
    render({
      message: msg({
        status: 'streaming',
        parts: [
          { i: 0, type: 'tool_call', tool: 'web_search', input: { query: 'a' }, status: 'done' },
          { i: 1, type: 'tool_call', tool: 'web_search', input: { query: 'b' }, status: 'running' },
        ],
      }),
      isLast: true,
    });
    expect($('[data-tool-group] button')?.getAttribute('aria-expanded')).toBe('true');
  });
});

describe('tool call rows', () => {
  it('an expanded row keeps the error suffix inline after the query, breaking between words', () => {
    render({ part: { i: 0, type: 'tool_call', tool: 'web_search', input: { query: 'pg_stat_statements slow query' }, status: 'error', error: 'max_uses_exceeded' }, wrap: true }, SearchLine);
    const row = $('[data-tool-call]')!;
    const q = [...row.children].find((c) => c.textContent?.includes('pg_stat_statements'))!;
    expect(q.textContent).toContain('(오류: 사용 횟수 초과)');
    expect(q.className).not.toContain('anywhere');
  });

  it('an expanded fetch row still breaks the URL anywhere', () => {
    render({ part: { i: 0, type: 'tool_call', tool: 'web_fetch', input: { url: 'https://example.com/a/very/long/path' }, status: 'done' }, wrap: true }, SearchLine);
    expect($('a')!.className).toContain('[overflow-wrap:anywhere]');
  });
});

describe('long user messages', () => {
  it('offers 더 보기 for many lines, nothing for short ones', () => {
    render({ message: msg({ id: 'u1', role: 'user', content: Array.from({ length: 30 }, (_, i) => 'line ' + i).join('\n') }) });
    const t = $('[data-clamp-toggle]')!;
    expect(t.getAttribute('aria-expanded')).toBe('false');
    expect(t.textContent).toContain('30줄');
    expect($('.msg-clamp')).not.toBeNull();
    t.click();
    flushSync();
    expect($('.msg-clamp')).toBeNull();
    expect(t.textContent?.trim()).toBe('접기');
    unmount(comp!);
    comp = undefined;
    render({ message: msg({ id: 'u2', role: 'user', content: 'short' }) });
    expect($('[data-clamp-toggle]')).toBeNull();
  });
});

describe('sandbox file links in assistant Markdown', () => {
  const path = '/mnt/data/charts/my report.png';
  const text = '![chart](sandbox:/mnt/data/charts/my%20report.png)\n\n[Download](sandbox:/mnt/data/charts/my%20report.png)\n\n![unbound](sandbox:/mnt/data/other/my%20report.png)';
  const attachment = (id: string) => ({ id, filename: 'my report.png', mime_type: 'image/png', size_bytes: 123, width: 50, height: 50 });
  const answer = (id: string): Message => msg({
    provider: 'openai',
    content: text,
    parts: [{ i: 0, type: 'text', text }, { i: 1, type: 'file', attachment_id: id, sandbox_path: path }],
    attachments: [attachment(id)],
  });

  it('renders the stored raster inline and downloads the same file after reload', () => {
    render({ message: answer('first'), isLast: true });
    expect($('.markdown img[alt="chart"]')?.getAttribute('src')).toBe('/api/attachments/first');
    expect($('.markdown a[href="/api/attachments/first?download=1"]')?.textContent).toBe('Download');
    expect($('.markdown img[alt="unbound"]')).toBeNull();
    unmount(comp!);
    comp = undefined;
    target.innerHTML = '';
    render({ message: JSON.parse(JSON.stringify(answer('second'))), isLast: true });
    // Cached Markdown must never contain another message's attachment.
    expect($('.markdown img[alt="chart"]')?.getAttribute('src')).toBe('/api/attachments/second');
    expect($('.markdown a[href="/api/attachments/first?download=1"]')).toBeNull();
  });

  it('does not resolve a missing, foreign or ambiguous attachment', () => {
    const m = answer('one');
    m.parts!.push({ i: 2, type: 'file', attachment_id: 'two', sandbox_path: path });
    m.attachments!.push(attachment('two'));
    render({ message: m, isLast: true });
    expect($('.markdown img[alt="chart"]')).toBeNull();
    expect($('.markdown a[href^="/api/attachments/"]')).toBeNull();
    unmount(comp!);
    comp = undefined;
    target.innerHTML = '';
    render({ message: { ...answer('one'), attachments: [attachment('other')] }, isLast: true });
    expect($('.markdown img[alt="chart"]')).toBeNull();
    expect($('.markdown a[href^="/api/attachments/"]')).toBeNull();
  });

  it('downloads non-images instead of embedding them as images', () => {
    const m = answer('csv');
    m.attachments = [{ id: 'csv', filename: 'report.csv', mime_type: 'text/csv', size_bytes: 99, width: null, height: null }];
    render({ message: m, isLast: true });
    expect($('.markdown img[alt="chart"]')).toBeNull();
    expect($('.markdown a[href="/api/attachments/csv?download=1"]')).not.toBeNull();
  });
});
