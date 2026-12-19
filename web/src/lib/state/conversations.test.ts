import { beforeEach, describe, expect, it, vi } from 'vitest';
import { byRecent, conversations, filterByTitle, groupByDate, highlightTitle, sortByRecent, timeKey } from './conversations.svelte';
import type { Conversation, ConversationPage } from '../types';

// The store's API calls, answered per test.
const api = vi.hoisted(() => ({
  list: [] as ((opts: { limit?: number; cursor?: string }) => Promise<unknown>)[],
  deleted: [] as string[],
  deleteResult: (): Promise<void> => Promise.resolve(),
  update: (_id: string, _input: unknown): Promise<unknown> => Promise.reject(new Error('unset')),
  limits: [] as (number | undefined)[],
}));
vi.mock('../api', async (orig) => {
  const real = await orig<typeof import('../api')>();
  return {
    ...real,
    api: {
      ...real.api,
      listConversations: (opts: { limit?: number; cursor?: string } = {}) => {
        api.limits.push(opts.limit);
        const next = api.list.shift();
        return next ? next(opts) : Promise.reject(new Error('no page'));
      },
      deleteConversation: (id: string) => {
        api.deleted.push(id);
        return api.deleteResult();
      },
      updateConversation: (id: string, input: unknown) => api.update(id, input),
    },
  };
});

const conv = (id: string, updated_at: string, title = id): Conversation => ({
  id, title, provider: '', model: '', created_at: updated_at, updated_at,
});

describe('timeKey', () => {
  it('normalises offsets to UTC and keeps microseconds', () => {
    expect(timeKey('2026-10-21T09:00:00.123456+09:00')).toBe('2026-10-21T00:00:00123456000');
    expect(timeKey('2026-10-21T00:00:00Z')).toBe('2026-10-21T00:00:00000000000');
  });
  it('orders sub-millisecond differences', () => {
    expect(timeKey('2026-01-01T00:00:00.0000011Z') > timeKey('2026-01-01T00:00:00.000001Z')).toBe(true);
  });
  it('returns unparseable input unchanged', () => {
    expect(timeKey('nope')).toBe('nope');
  });
});

describe('byRecent / sortByRecent', () => {
  it('sorts by updated_at desc, then id desc', () => {
    const a = conv('a', '2026-01-01T00:00:00.000001Z');
    const b = conv('b', '2026-01-01T00:00:00.000002Z');
    const c = conv('c', '2026-01-01T09:00:00.000001+09:00'); // same instant as a
    expect([a, b, c].sort(byRecent).map((x) => x.id)).toEqual(['b', 'c', 'a']);
    expect(sortByRecent([a, b, c]).map((x) => x.id)).toEqual(['b', 'c', 'a']);
  });
});

describe('groupByDate', () => {
  it('groups relative to the injected now (local time)', () => {
    const now = new Date(2026, 9, 21, 10, 0, 0);
    const at = (d: number, h = 12) => new Date(2026, 9, d, h).toISOString();
    const groups = groupByDate(
      [conv('t', at(21, 1)), conv('y', at(20, 23)), conv('w', at(15)), conv('o', at(1))],
      now,
    );
    expect(groups.map((g) => [g.label, g.items.map((c) => c.id)])).toEqual([
      ['오늘', ['t']],
      ['어제', ['y']],
      ['지난 7일', ['w']],
      ['지난 30일', ['o']],
    ]);
  });
  it('puts unparseable dates last', () => {
    expect(groupByDate([conv('x', 'nope')], new Date()).map((g) => g.label)).toEqual(['이전']);
  });
  it('omits empty groups', () => {
    expect(groupByDate([], new Date())).toEqual([]);
  });
  it('has 지난 30일, then one group per month (with the year when not the current one)', () => {
    const now = new Date(2026, 0, 20, 10); // 20 Jan 2026
    const at = (y: number, mo: number, d: number) => new Date(y, mo, d, 12).toISOString();
    const groups = groupByDate(
      [
        conv('w', at(2026, 0, 13)), // 7 days ago: still 지난 7일
        conv('m1', at(2026, 0, 12)),
        conv('m2', at(2025, 11, 22)), // 29 days ago
        conv('dec', at(2025, 11, 20)), // 31 days ago
        conv('dec1', at(2025, 11, 1)),
        conv('nov', at(2025, 10, 30)),
        conv('old', at(2024, 0, 5)),
      ],
      now,
    );
    expect(groups.map((g) => [g.label, g.items.map((c) => c.id)])).toEqual([
      ['지난 7일', ['w']],
      ['지난 30일', ['m1', 'm2']],
      ['2025년 12월', ['dec', 'dec1']],
      ['2025년 11월', ['nov']],
      ['2024년 1월', ['old']],
    ]);
  });
  it('labels months of the current year without the year, newest first', () => {
    const now = new Date(2026, 10, 30, 9);
    const at = (mo: number, d: number) => new Date(2026, mo, d, 12).toISOString();
    const groups = groupByDate([conv('oct', at(9, 15)), conv('mar', at(2, 1)), conv('oct2', at(9, 1))], now);
    expect(groups.map((g) => [g.label, g.items.map((c) => c.id)])).toEqual([
      ['10월', ['oct', 'oct2']],
      ['3월', ['mar']],
    ]);
  });
  it('puts the day boundaries at local midnight', () => {
    const now = new Date(2026, 2, 31, 0, 0, 5);
    const groups = groupByDate(
      [conv('a', new Date(2026, 2, 31, 0, 0, 0).toISOString()), conv('b', new Date(2026, 2, 30, 23, 59, 59).toISOString()), conv('c', new Date(2026, 2, 1, 0, 0, 0).toISOString()), conv('d', new Date(2026, 1, 28, 23, 0).toISOString())],
      now,
    );
    expect(groups.map((g) => [g.label, g.items.map((c) => c.id)])).toEqual([
      ['오늘', ['a']],
      ['어제', ['b']],
      ['지난 30일', ['c']],
      ['2월', ['d']],
    ]);
  });
});

describe('highlightTitle', () => {
  it('marks every occurrence of every term, case-insensitively', () => {
    expect(highlightTitle('Go 서버와 go 클라이언트', 'GO 클라')).toEqual([
      { text: 'Go', match: true },
      { text: ' 서버와 ', match: false },
      { text: 'go', match: true },
      { text: ' ', match: false },
      { text: '클라', match: true },
      { text: '이언트', match: false },
    ]);
  });
  it('merges overlapping matches and passes the title through without a query', () => {
    expect(highlightTitle('abcd', 'abc bcd')).toEqual([{ text: 'abcd', match: true }]);
    expect(highlightTitle('제목', '  ')).toEqual([{ text: '제목', match: false }]);
  });
});

describe('filterByTitle', () => {
  const items = [conv('1', 'x', 'Go 서버 설계'), conv('2', 'x', 'Svelte 상태'), conv('3', 'x', '')];
  it('matches all terms case-insensitively', () => {
    expect(filterByTitle(items, 'go 설계').map((c) => c.id)).toEqual(['1']);
    expect(filterByTitle(items, 'SVELTE').map((c) => c.id)).toEqual(['2']);
  });
  it('treats an empty title as "새 대화" and an empty query as everything', () => {
    expect(filterByTitle(items, '새 대화').map((c) => c.id)).toEqual(['3']);
    expect(filterByTitle(items, '  ')).toHaveLength(3);
  });
});

const page = (rows: Conversation[], next: string | null = null) => (): Promise<ConversationPage> =>
  Promise.resolve({ conversations: rows, next_cursor: next });

describe('conversations store', () => {
  // The store is a singleton and remembers deleted ids: fresh ids per test.
  let run = 0;
  const k = (id: string) => `r${run}-${id}`;
  const t = (n: number) => `2026-01-${String(n).padStart(2, '0')}T00:00:00Z`;
  // Newest first, as the server sends them.
  let first: Conversation[] = [];

  beforeEach(async () => {
    run++;
    first = [conv(k('c9'), t(9)), conv(k('c8'), t(8)), conv(k('c7'), t(7))];
    api.list = [page(first, 'cur1')];
    api.deleted = [];
    api.limits = [];
    api.deleteResult = () => Promise.resolve();
    await conversations.load();
  });
  const ids = () => conversations.items.map((c) => c.id.replace(/^r\d+-/, ''));

  it('keeps a row in place when a PATCH (rename) bumps updated_at', async () => {
    api.update = (id) => Promise.resolve({ ...conv(id, t(20)), title: 'renamed' });
    await conversations.rename(k('c7'), 'renamed');
    expect(ids()).toEqual(['c9', 'c8', 'c7']);
    expect(conversations.items[2]).toMatchObject({ title: 'renamed', updated_at: t(7) });
    conversations.merge(k('c8'), { updated_at: t(21), model: 'm2' });
    expect(ids()).toEqual(['c9', 'c8', 'c7']);
    expect(conversations.items[1]).toMatchObject({ model: 'm2', updated_at: t(8) });
  });

  it('upsert (a turn) still moves the row to the top', () => {
    conversations.upsert(conv(k('c7'), t(30)));
    expect(ids()).toEqual(['c7', 'c9', 'c8']);
  });

  it('ensureListed adds an open conversation from a page not loaded yet, and the page then dedupes', async () => {
    conversations.ensureListed(conv(k('old'), t(2)));
    expect(ids()).toEqual(['c9', 'c8', 'c7', 'old']);
    api.list = [page([conv(k('c5'), t(5)), conv(k('old'), t(2)), conv(k('c1'), t(1))])];
    await conversations.loadMore();
    expect(ids()).toEqual(['c9', 'c8', 'c7', 'c5', 'old', 'c1']);
  });

  it('ensureListed ignores a row inside the loaded range (deleted elsewhere) and a fully loaded list', async () => {
    conversations.ensureListed(conv(k('gap'), '2026-01-08T00:00:00.5Z'));
    expect(ids()).toEqual(['c9', 'c8', 'c7']);
    api.list = [page(first)];
    await conversations.load();
    conversations.ensureListed(conv(k('old'), t(2)));
    expect(ids()).toEqual(['c9', 'c8', 'c7']);
  });

  it('discard drops the row at once and a racing list read does not bring it back', async () => {
    let release!: () => void;
    api.deleteResult = () => new Promise<void>((r) => (release = r));
    const p = conversations.discard(k('c9'));
    expect(ids()).toEqual(['c8', 'c7']);
    api.list = [page(first, 'cur1')];
    await conversations.refreshTop(); // read before the DELETE landed
    expect(ids()).toEqual(['c8', 'c7']);
    conversations.upsert(conv(k('c9'), t(40)));
    conversations.ensureListed(conv(k('c9'), t(1)));
    expect(ids()).toEqual(['c8', 'c7']);
    release();
    await p;
    expect(api.deleted).toEqual([k('c9')]);
  });

  it('a failed discard lets the next load list the conversation again', async () => {
    api.deleteResult = () => Promise.reject(new Error('500'));
    await conversations.discard(k('c9'));
    expect(ids()).toEqual(['c8', 'c7']);
    api.list = [page(first, 'cur1')];
    await conversations.load();
    expect(ids()).toEqual(['c9', 'c8', 'c7']);
  });

  it('remove deletes on the server first, then drops the row for good', async () => {
    await conversations.remove(k('c8'));
    expect(ids()).toEqual(['c9', 'c7']);
    api.list = [page(first, 'cur1')];
    await conversations.load();
    expect(ids()).toEqual(['c9', 'c7']);
  });

  it('reports rows a list read shows were deleted elsewhere, not older rows past its page', async () => {
    const seen: string[][] = [];
    conversations.onDeleted((d) => seen.push(d.map((id) => id.replace(/^r\d+-/, ''))));
    api.list = [page([conv(k('c5'), t(5))])];
    await conversations.loadMore(); // c5 is on an older page
    // c8 is gone; c5 sorts after the page's last row (c7): kept, not reported.
    api.list = [page([conv(k('c9'), t(9)), conv(k('c7'), t(7))], 'cur1')];
    await conversations.refreshTop();
    expect(ids()).toEqual(['c9', 'c7', 'c5']);
    expect(seen).toEqual([['c8']]);
    // The whole list: everything missing was deleted.
    api.list = [page([conv(k('c9'), t(9))])];
    await conversations.refreshTop();
    expect(seen).toEqual([['c8'], ['c7', 'c5']]);
    // A reload of the first page with more pages: rows past it are not reported.
    conversations.ensureListed(conv(k('old'), t(1)));
    api.list = [page([conv(k('c9'), t(9))], 'cur1')];
    await conversations.load();
    expect(seen).toEqual([['c8'], ['c7', 'c5']]);
  });

  it('loadAll (search) reads the remaining pages in large pages', async () => {
    api.list = [page([conv(k('c5'), t(5))], 'cur2'), page([conv(k('c4'), t(4))])];
    await conversations.loadAll();
    expect(ids()).toEqual(['c9', 'c8', 'c7', 'c5', 'c4']);
    expect(api.limits.slice(-2)).toEqual([200, 200]);
  });
});
