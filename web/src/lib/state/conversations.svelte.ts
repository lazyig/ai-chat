import { api, type ConversationInput } from '../api';
import { errText } from '../errors';
import { RetryLoop } from '../retryLoop';
import type { Conversation } from '../types';

const PAGE_SIZE = 50;
/** Page size while loading everything for a title search (the server's maximum). */
const SEARCH_PAGE_SIZE = 200;

/**
 * Fixed-width UTC sort key of an RFC 3339 timestamp at full precision
 * (Postgres has microseconds; Date.parse would drop them): "YYYY-MM-DDTHH:MM:SS"
 * in UTC plus the fraction padded to 9 digits, so keys compare lexically.
 */
export function timeKey(ts: string): string {
  const m = /^(.*T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/.exec(ts);
  if (!m) return ts;
  const secs = Date.parse(m[1] + m[3]);
  if (Number.isNaN(secs)) return ts;
  return new Date(secs).toISOString().slice(0, 19) + (m[2] ?? '').padEnd(9, '0').slice(0, 9);
}

/** Same order as the server: updated_at desc, then id desc. */
export function byRecent(a: Conversation, b: Conversation): number {
  return compareKeys(timeKey(a.updated_at), a.id, timeKey(b.updated_at), b.id);
}

function compareKeys(ka: string, ida: string, kb: string, idb: string): number {
  if (ka !== kb) return ka < kb ? 1 : -1;
  return ida < idb ? 1 : ida > idb ? -1 : 0;
}

/** Sorts by recency, computing each sort key once (not per comparison). */
export function sortByRecent(items: Conversation[]): Conversation[] {
  return items
    .map((c) => ({ c, k: timeKey(c.updated_at) }))
    .sort((a, b) => compareKeys(a.k, a.c.id, b.k, b.c.id))
    .map((x) => x.c);
}

/** List rows don't carry the system prompt (C4); never keep a stale one. */
function listRow(c: Conversation): Conversation {
  if (!('system_prompt' in c)) return c;
  const { system_prompt: _, ...rest } = c;
  return rest;
}

type Field = keyof ConversationInput;
const FIELDS: Field[] = ['title', 'provider', 'model', 'system_prompt'];
const fieldKey = (id: string, f: Field) => id + '\u0000' + f;

class ConversationsState {
  items = $state<Conversation[]>([]);
  loaded = $state(false);
  error = $state('');
  /** Cursor of the next page; null when everything is loaded. */
  nextCursor = $state<string | null>(null);
  loadingMore = $state(false);
  moreError = $state('');
  #gen = 0;
  /** A failed first page is retried with backoff (e.g. a start during a rolling update). */
  #retry = new RetryLoop(() => this.load());
  /** Per conversation: the tail of its PATCH chain (PATCHes run one at a time). */
  #patchChain = new Map<string, Promise<unknown>>();
  /**
   * Local field changes, for telling whether a server read is older than
   * them. Keys are id + NUL + field. `#latest`: clock value of the newest
   * PATCH of a field while it is outstanding (deleted when it settles).
   * `#changedAt`: clock value of the field's last local change (PATCH start
   * or settle). A read started at revision R must not overwrite a field
   * that is outstanding or changed after R.
   */
  #latest = new Map<string, number>();
  #changedAt = new Map<string, number>();
  #clock = 0;
  /**
   * Conversations deleted from this tab: a list read that raced the delete
   * (or the open view's copy, ensureListed) must not bring them back.
   */
  #gone = new Set<string>();
  /** Told about rows a list read showed to be deleted elsewhere (onDeleted). */
  #deletedListeners: ((ids: string[]) => void)[] = [];

  /** Calls `fn` with the ids of listed conversations that a list read showed were deleted elsewhere. */
  onDeleted(fn: (ids: string[]) => void) {
    this.#deletedListeners.push(fn);
  }

  /**
   * Replaces the rows with a fresh first page (`rows`, ending at `last`;
   * `complete`: the whole list) plus `keep`, and reports the known rows
   * that should have been on that page but are not: deleted elsewhere.
   */
  #replaceTop(rows: Conversation[], last: Conversation | undefined, complete: boolean, keep: Conversation[] = []) {
    const fresh = new Set(rows.map((c) => c.id));
    const lastKey = last ? timeKey(last.updated_at) : '';
    const deleted = this.items
      .filter((c) => !fresh.has(c.id) && (complete || !last || compareKeys(timeKey(c.updated_at), c.id, lastKey, last.id) <= 0))
      .map((c) => c.id);
    this.items = keep.length ? sortByRecent([...rows, ...keep]) : rows;
    if (deleted.length) for (const fn of this.#deletedListeners) fn(deleted);
  }

  get hasMore(): boolean {
    return this.nextCursor !== null;
  }

  /** (Re)loads the first page. */
  async load() {
    const gen = ++this.#gen;
    const rev = this.revision();
    try {
      const page = await api.listConversations({ limit: PAGE_SIZE });
      if (gen !== this.#gen) return;
      const rows = this.#live(page.conversations).map((c) => this.protect(listRow(c), rev));
      this.#replaceTop(rows, page.conversations.at(-1), page.next_cursor === null);
      this.nextCursor = page.next_cursor;
      this.error = '';
      this.#retry.succeeded();
    } catch (e) {
      if (gen === this.#gen) {
        this.error = errText(e);
        this.#retry.failed();
      }
    } finally {
      if (gen === this.#gen) this.loaded = true;
    }
  }

  /**
   * Re-reads the first page and merges it (after the tab was hidden or
   * offline): rows on it are updated, rows that should be on it but are not
   * were deleted elsewhere, and older pages already loaded are kept.
   */
  async refreshTop() {
    if (!this.loaded || this.error) return this.load();
    const gen = this.#gen;
    const rev = this.revision();
    try {
      const page = await api.listConversations({ limit: PAGE_SIZE });
      if (gen !== this.#gen) return;
      const rows = this.#live(page.conversations).map((c) => this.protect(listRow(c), rev));
      if (page.next_cursor === null) {
        this.#replaceTop(rows, page.conversations.at(-1), true);
        this.nextCursor = null;
        return;
      }
      const fresh = new Set(rows.map((c) => c.id));
      const last = page.conversations.at(-1)!;
      const lastKey = timeKey(last.updated_at);
      // Keep known rows that sort after the page's last row (older pages).
      const older = this.items.filter((c) => !fresh.has(c.id) && compareKeys(timeKey(c.updated_at), c.id, lastKey, last.id) > 0);
      this.#replaceTop(rows, last, false, older);
    } catch {
      /* keep the list; the next refresh retries */
    }
  }

  /** Appends the next page (no-op while loading or at the end). */
  async loadMore(limit = PAGE_SIZE) {
    const cursor = this.nextCursor;
    if (!cursor || this.loadingMore || !this.loaded) return;
    const gen = this.#gen;
    this.loadingMore = true;
    try {
      const page = await api.listConversations({ limit, cursor });
      if (gen !== this.#gen) return;
      this.#merge(page.conversations);
      this.nextCursor = page.next_cursor;
      this.moreError = '';
    } catch (e) {
      if (gen === this.#gen) this.moreError = errText(e);
    } finally {
      this.loadingMore = false;
    }
  }

  /** Loads every remaining page (used while searching titles). */
  async loadAll() {
    while (this.hasMore && !this.moreError) {
      const before = this.nextCursor;
      await this.loadMore(SEARCH_PAGE_SIZE);
      if (this.nextCursor === before) break; // superseded or failed
    }
  }

  /** Adds rows from an older page; rows already known (moved up meanwhile) win. */
  #merge(rows: Conversation[]) {
    const known = new Set(this.items.map((c) => c.id));
    const fresh = this.#live(rows).filter((c) => !known.has(c.id)).map(listRow);
    if (fresh.length) this.items = sortByRecent([...this.items, ...fresh]);
  }

  #live(rows: Conversation[]): Conversation[] {
    return this.#gone.size ? rows.filter((c) => !this.#gone.has(c.id)) : rows;
  }

  /** Insert or replace a conversation and keep the list sorted by updated_at. */
  upsert(c: Conversation) {
    if (this.#gone.has(c.id)) return;
    const rest = this.items.filter((x) => x.id !== c.id);
    rest.push(listRow(c));
    this.items = sortByRecent(rest);
  }

  /**
   * Merges fields into a listed conversation in place (no-op if it isn't
   * listed). `updated_at` is ignored: changing the title or the settings
   * (a PATCH) must not move the row; only turns do (upsert).
   */
  merge(id: string, fields: Partial<Conversation>) {
    const i = this.items.findIndex((c) => c.id === id);
    if (i < 0) return;
    const { updated_at: _, ...rest } = fields;
    this.items[i] = listRow({ ...this.items[i], ...rest });
  }

  /**
   * Lists the open conversation `c` when its page is not loaded yet (an old
   * conversation opened by its address), so the sidebar can show it as
   * active. Only for rows that sort after the last loaded one: a missing
   * row inside the loaded range was deleted elsewhere. When its page
   * arrives, #merge keeps this row.
   */
  ensureListed(c: Conversation) {
    if (!this.loaded || this.error || !this.hasMore || this.#gone.has(c.id)) return;
    if (this.items.some((x) => x.id === c.id)) return;
    const last = this.items.at(-1);
    if (last && compareKeys(timeKey(c.updated_at), c.id, timeKey(last.updated_at), last.id) <= 0) return;
    this.upsert(c);
  }

  /**
   * PATCHes a conversation. PATCHes of one conversation run one at a time,
   * in call order, so the server applies them in that order. Resolves with
   * the response and the fields of `input` that no later PATCH has changed
   * since (`current`): only those may be applied from this response, or
   * rolled back if it failed.
   */
  patch(id: string, input: ConversationInput): Promise<{ conversation: Conversation; current: Field[] }> {
    const fields = Object.keys(input) as Field[];
    const seqs = new Map<Field, number>();
    for (const f of fields) {
      const n = ++this.#clock;
      seqs.set(f, n);
      this.#latest.set(fieldKey(id, f), n);
      this.#changedAt.set(fieldKey(id, f), n);
    }
    // Fields no later PATCH has changed since; this PATCH settles them.
    const settle = () => {
      const current = fields.filter((f) => this.#latest.get(fieldKey(id, f)) === seqs.get(f));
      for (const f of current) {
        this.#latest.delete(fieldKey(id, f));
        this.#changedAt.set(fieldKey(id, f), ++this.#clock);
      }
      return current;
    };
    const prev = this.#patchChain.get(id) ?? Promise.resolve();
    const run = prev.then(() => api.updateConversation(id, input));
    const tail = run.catch(() => {});
    this.#patchChain.set(id, tail);
    void tail.then(() => {
      if (this.#patchChain.get(id) === tail) this.#patchChain.delete(id);
    });
    return run.then(
      (conversation) => ({ conversation, current: settle() }),
      (e) => {
        throw Object.assign(e instanceof Error ? e : new Error(String(e)), { current: settle() });
      },
    );
  }

  /** The current local revision; take it when a server read starts. */
  revision(): number {
    return this.#clock;
  }

  /**
   * The field of this conversation was changed locally after `rev` (or a
   * PATCH of it is still outstanding): a read started at `rev` is older.
   */
  changedSince(id: string, field: Field, rev: number): boolean {
    const k = fieldKey(id, field);
    return this.#latest.has(k) || (this.#changedAt.get(k) ?? -1) > rev;
  }

  /** A PATCH of this field of this conversation is still outstanding. */
  pending(id: string, field: Field): boolean {
    return this.#latest.has(fieldKey(id, field));
  }

  /** Drops the change tracking of a conversation (deleted or evicted). */
  forgetFields(id: string) {
    for (const f of FIELDS) {
      if (this.#latest.has(fieldKey(id, f))) continue; // still outstanding
      this.#changedAt.delete(fieldKey(id, f));
    }
  }

  /** Keeps local values of fields changed after `rev` in a row read from the server. */
  protect(row: Conversation, rev: number): Conversation {
    const local = this.items.find((c) => c.id === row.id);
    if (!local) return row;
    let out = row;
    for (const f of FIELDS) {
      if (f !== 'system_prompt' && this.changedSince(row.id, f, rev) && local[f] !== row[f]) out = { ...out, [f]: local[f] };
    }
    return out;
  }

  /**
   * Updates the title of a listed conversation in place (keeps its
   * position), only if it still shows `expected`: a rename made meanwhile
   * is newer than the read that produced `title`.
   */
  setTitle(id: string, title: string, expected: string) {
    const i = this.items.findIndex((c) => c.id === id);
    if (i >= 0 && this.items[i].title === expected) this.items[i] = { ...this.items[i], title };
  }

  /** Renames; resolves with the saved title (or the newer one if renamed again meanwhile). */
  async rename(id: string, title: string): Promise<Conversation> {
    const prev = this.items.find((c) => c.id === id)?.title;
    this.merge(id, { title });
    try {
      const { conversation, current } = await this.patch(id, { title });
      if (current.includes('title')) this.merge(id, { title: conversation.title });
      return conversation;
    } catch (e) {
      const cur = (e as { current?: Field[] }).current ?? [];
      if (prev !== undefined && cur.includes('title')) this.merge(id, { title: prev });
      throw e;
    }
  }

  async remove(id: string) {
    await api.deleteConversation(id);
    this.#drop(id);
  }

  /**
   * Removes an empty conversation this tab just created (its first message
   * never started): the row goes at once, the DELETE runs quietly. If the
   * DELETE fails the conversation stays on the server, and the next full
   * load lists it again.
   */
  async discard(id: string): Promise<void> {
    this.#drop(id);
    try {
      await api.deleteConversation(id);
    } catch {
      this.#gone.delete(id);
    }
  }

  #drop(id: string) {
    this.#gone.add(id);
    this.items = this.items.filter((x) => x.id !== id);
    this.forgetFields(id);
  }
}

export const conversations = new ConversationsState();

/** Lower-cased whitespace-separated terms of a title search. */
function searchTerms(query: string): string[] {
  return query.toLowerCase().split(/\s+/).filter(Boolean);
}

/** Case-insensitive title filter (whitespace-separated terms must all match). */
export function filterByTitle(items: Conversation[], query: string): Conversation[] {
  const terms = searchTerms(query);
  if (terms.length === 0) return items;
  return items.filter((c) => {
    const t = (c.title || '새 대화').toLowerCase();
    return terms.every((term) => t.includes(term));
  });
}

export type TitlePart = { text: string; match: boolean };

/** Splits `title` into runs that match a term of `query` (highlighted) and the rest. */
export function highlightTitle(title: string, query: string): TitlePart[] {
  const terms = searchTerms(query);
  if (!terms.length || !title) return [{ text: title, match: false }];
  const lower = title.toLowerCase();
  // Lower-casing can change the length (rare non-ASCII cases): don't highlight then.
  if (lower.length !== title.length) return [{ text: title, match: false }];
  const hit = new Array<boolean>(title.length).fill(false);
  for (const term of terms) {
    for (let i = lower.indexOf(term); i >= 0; i = lower.indexOf(term, i + 1)) hit.fill(true, i, i + term.length);
  }
  const parts: TitlePart[] = [];
  for (let i = 0; i < title.length; ) {
    let j = i;
    while (j < title.length && hit[j] === hit[i]) j++;
    parts.push({ text: title.slice(i, j), match: hit[i] });
    i = j;
  }
  return parts;
}

export type Group = { label: string; items: Conversation[] };

/**
 * Groups conversations by updated_at in the local time of `now`: 오늘 /
 * 어제 / 지난 7일 / 지난 30일, then one group per calendar month ("10월",
 * with the year when it is not the current one: "2025년 12월"). `items`
 * are expected newest first; groups come out newest first.
 */
export function groupByDate(items: Conversation[], now = new Date()): Group[] {
  const y = now.getFullYear();
  const m = now.getMonth();
  const d = now.getDate();
  // Calendar arithmetic (not 24h steps) so DST changes don't shift a boundary.
  const today = new Date(y, m, d).getTime();
  const yesterday = new Date(y, m, d - 1).getTime();
  const week = new Date(y, m, d - 7).getTime();
  const month = new Date(y, m, d - 30).getTime();
  const fixed: Group[] = [
    { label: '오늘', items: [] },
    { label: '어제', items: [] },
    { label: '지난 7일', items: [] },
    { label: '지난 30일', items: [] },
  ];
  // Month groups keyed by year * 12 + month, for ordering.
  const months = new Map<number, Group>();
  const unknown: Group = { label: '이전', items: [] };
  for (const c of items) {
    const at = new Date(c.updated_at);
    const t = at.getTime();
    if (t >= today) fixed[0].items.push(c);
    else if (t >= yesterday) fixed[1].items.push(c);
    else if (t >= week) fixed[2].items.push(c);
    else if (t >= month) fixed[3].items.push(c);
    else if (Number.isNaN(t)) unknown.items.push(c);
    else {
      const key = at.getFullYear() * 12 + at.getMonth();
      let g = months.get(key);
      if (!g) {
        const label = at.getFullYear() === y ? `${at.getMonth() + 1}월` : `${at.getFullYear()}년 ${at.getMonth() + 1}월`;
        months.set(key, (g = { label, items: [] }));
      }
      g.items.push(c);
    }
  }
  const older = [...months.entries()].sort((a, b) => b[0] - a[0]).map(([, g]) => g);
  return [...fixed, ...older, unknown].filter((g) => g.items.length > 0);
}
