// One conversation as shown in the chat view; the chat store (chat.svelte.ts)
// keeps these views and runs the turns.
import { api, ApiError, AuthError } from '../api';
import { errText, requestDetail } from '../errors';
import { preloadLibsFor } from '../markdown.svelte';
import type { Conversation, ConversationDetail, Message } from '../types';
import { AttachmentList, attachKey, editAttachKey } from './attachments.svelte';
import { conversations } from './conversations.svelte';
import { draftKey, editKey, loadDraft, saveDraft, saveDraftNow } from './drafts';
import { dismissTurnErrors } from './turn';
import { ui } from './ui.svelte';

const POLL_BASE_MS = 1000;
const POLL_MAX_MS = 15000;
/** Messages per page when opening a conversation / loading older ones (C3). */
export const MESSAGE_PAGE = 100;

type EditState = { messageId: string; text: string };

/**
 * A retry (regenerate) of a failed or interrupted answer failed again and
 * the server restored that answer: client-only, so the otherwise unchanged
 * message can say so (with the new error). Cleared by the next turn.
 */
export type RetryFailure = { messageId: string; at: number; error: string; kind?: string };

/** State of one conversation as shown in the chat view. */
export class ChatView {
  /** '' = draft (not created yet). */
  id = $state('');
  conversation = $state<Conversation | null>(null);
  messages = $state<Message[]>([]);
  /** Older messages exist on the server (C3). */
  hasMoreBefore = $state(false);
  loadingOlder = $state(false);
  olderError = $state('');
  /** The first load of this view is in flight (nothing to show yet). */
  loading = $state(false);
  loadError = $state('');
  /** The server answered 404: the conversation does not exist (deleted, or a wrong address). */
  notFound = $state(false);
  /** See RetryFailure. */
  retryFailed = $state<RetryFailure | null>(null);
  /** Ids of this view's turn-error toasts (runTurn dismisses them when a later turn completes). */
  errorToasts: number[] = [];
  /** The last turn of this view failed (also a quietly restored retry); for the hidden-tab title. */
  lastTurnFailed = $state(false);
  /** The "대화를 불러오지 못했습니다" toast of this view (0: none); gone once a load works. */
  #loadToast = 0;
  /** A stream started from this tab is running (or its conversation is being created). */
  streaming = $state(false);
  /**
   * A turn is in progress, including the reconciliation after an early stop
   * or a failed start. New sends/regenerations wait for it to clear, so a
   * rollback can never land after a newer turn.
   */
  busy = $state(false);
  #draftText = $state('');
  #edit = $state<EditState | null>(null);
  /** Unsent attachments of the composer (persisted per draft). */
  attachments: AttachmentList;
  /** Attachments of the open editor of the last user message. */
  editAttachments: AttachmentList;
  abort: AbortController | null = null;
  /** See TurnView.stopRequest. */
  stopRequest: Promise<unknown> | null = null;
  /** Bumped by every refresh and local turn; stale refresh responses are dropped. */
  #gen = 0;
  /** Aborts the fetch of a refresh that a newer one superseded. */
  #refreshAbort: AbortController | null = null;
  #pollTimer: ReturnType<typeof setTimeout> | undefined;
  #pollAttempt = 0;
  #onVisible: (() => void) | null = null;
  /** Whether this view is the one shown (the store's current view): only that one polls. */
  #isCurrent: (v: ChatView) => boolean;

  constructor(id = '', isCurrent: (v: ChatView) => boolean = () => false) {
    this.id = id;
    this.#isCurrent = isCurrent;
    this.#draftText = loadDraft(draftKey(id));
    this.attachments = new AttachmentList(attachKey(id), () => this.id);
    this.editAttachments = new AttachmentList(id ? editAttachKey(id) : null, () => this.id);
    if (id) {
      try {
        const e = JSON.parse(loadDraft(editKey(id)) || 'null') as EditState | null;
        if (e && typeof e.messageId === 'string' && typeof e.text === 'string') this.#edit = e;
      } catch {
        /* ignore */
      }
    }
    // Editor chips without an open editor are leftovers.
    if (!this.#edit) this.editAttachments.clear();
  }

  /** Unsent text in the composer for this conversation (or the draft); persisted. */
  get draftText(): string {
    return this.#draftText;
  }
  set draftText(t: string) {
    this.#draftText = t;
    saveDraft(draftKey(this.id), t);
  }

  /**
   * Open editor of the last user message. Kept here, not in the message
   * component: an edit removes that message optimistically (destroying its
   * component), and a failed edit must bring the editor back with the text.
   */
  get edit(): EditState | null {
    return this.#edit;
  }
  set edit(e: EditState | null) {
    this.#edit = e;
    if (!e) this.editAttachments.clear();
    this.saveEdit();
  }
  /** Persists the editor (its text is edited in place through bind:value). */
  saveEdit() {
    if (this.id) saveDraft(editKey(this.id), this.#edit ? JSON.stringify(this.#edit) : '');
  }

  /**
   * The draft became conversation `id`: move text typed meanwhile from the
   * home draft to the conversation's (cancelling pending writes of the old key).
   */
  adoptId(id: string) {
    const old = draftKey(this.id);
    this.id = id;
    saveDraftNow(old, '');
    saveDraftNow(draftKey(id), this.#draftText);
    this.attachments.rekey(attachKey(id));
    this.editAttachments.rekey(id ? editAttachKey(id) : null);
  }

  /**
   * Closes this view's error toasts (turn errors and a failed load): their
   * retry offers only work while it is open, and it is no longer (another
   * conversation was opened, or it was deleted).
   */
  dismissToasts() {
    dismissTurnErrors(this);
    this.#dismissLoadToast();
  }

  #dismissLoadToast() {
    if (this.#loadToast) ui.dismiss(this.#loadToast);
    this.#loadToast = 0;
  }

  /**
   * An answer is being generated: by this tab's stream, or on the server
   * without it (the stream was cut off, e.g. the app went to the
   * background, or another tab started it). Sending waits; stop works.
   */
  get generating(): boolean {
    if (this.streaming) return true;
    const last = this.messages.at(-1);
    return !!last && last.role === 'assistant' && last.status === 'streaming';
  }

  /** Drafts are ready; existing conversations only once loaded. */
  get ready(): boolean {
    return !this.id || this.conversation !== null;
  }

  /** Invalidate any in-flight refresh (a newer local state wins). */
  invalidate() {
    this.#gen++;
    this.#refreshAbort?.abort();
    this.#refreshAbort = null;
    // The superseded refresh no longer clears it.
    this.loading = false;
    this.#cancelPoll();
  }

  #cancelPoll() {
    clearTimeout(this.#pollTimer);
    if (this.#onVisible) document.removeEventListener('visibilitychange', this.#onVisible);
    this.#onVisible = null;
  }

  /**
   * Polls while a generation runs elsewhere (another tab/pod, or the server
   * is finishing after an abort or recovering from a crash), and retries
   * after transient failures. Backs off to POLL_MAX_MS; pauses while the
   * tab is hidden.
   */
  #schedulePoll() {
    this.#cancelPoll();
    const delay = Math.min(POLL_BASE_MS * 2 ** this.#pollAttempt, POLL_MAX_MS);
    if (delay < POLL_MAX_MS) this.#pollAttempt++;
    const poll = () => {
      if (this.#isCurrent(this)) void this.refresh({ poll: true, quiet: true });
    };
    this.#pollTimer = setTimeout(() => {
      if (!document.hidden) return poll();
      this.#onVisible = () => {
        if (document.hidden) return;
        this.#cancelPoll();
        poll();
      };
      document.addEventListener('visibilitychange', this.#onVisible);
    }, delay);
  }

  /**
   * Takes over the conversation fields from a server read started at
   * revision `rev` (conversations.revision()), except fields changed
   * locally since then (a PATCH outstanding or completed after the read
   * began: the read is older than them).
   */
  mergeConversation(c: Conversation, rev: number) {
    const local = this.conversation;
    const next: Conversation = { ...(local ?? {}), ...c };
    if (local && local.id === c.id) {
      for (const f of ['title', 'provider', 'model', 'system_prompt', 'settings'] as const) {
        if (conversations.changedSince(c.id, f, rev)) (next as unknown as Record<string, unknown>)[f] = local[f];
      }
      if (!('system_prompt' in c) && 'system_prompt' in local) next.system_prompt = local.system_prompt;
      if (!('settings' in c) && 'settings' in local) next.settings = local.settings;
    }
    this.conversation = next;
  }

  #apply(d: ConversationDetail, rev: number) {
    let msgs = d.messages;
    let more = d.has_more_before;
    // Keep older pages loaded earlier when the latest page joins up with them.
    const first = msgs[0];
    if (first && this.messages.length) {
      const i = this.messages.findIndex((m) => m.id === first.id);
      if (i > 0) {
        msgs = [...this.messages.slice(0, i), ...msgs];
        more = this.hasMoreBefore;
      }
    }
    // A row the server is still generating may be behind what this tab
    // already showed (it saves about once a second): keep the longer text.
    msgs = msgs.map((m) => {
      if (m.status !== 'streaming') return m;
      const old = this.messages.find((x) => x.id === m.id);
      return old && old.content.length > m.content.length && old.content.startsWith(m.content) ? { ...m, content: old.content, parts: old.parts ?? m.parts } : m;
    });
    this.mergeConversation(d.conversation, rev);
    this.messages = msgs;
    this.hasMoreBefore = more;
    // A persisted editor whose message is gone (edited elsewhere) is dropped.
    if (this.#edit && !more && !msgs.some((m) => m.id === this.#edit!.messageId)) this.edit = null;
  }

  /**
   * (Re)load the latest page from the server. Keeps showing cached messages
   * meanwhile. Returns the fetched messages (even if a newer local state
   * superseded them in the view), or null if nothing was fetched.
   * `quiet`: background refresh, no toast on failure.
   */
  async refresh(opts: { poll?: boolean; quiet?: boolean } = {}): Promise<Message[] | null> {
    if (!this.id || this.streaming) return null;
    if (!opts.poll) this.#pollAttempt = 0;
    const gen = ++this.#gen;
    this.#cancelPoll();
    this.#refreshAbort?.abort();
    const ac = new AbortController();
    this.#refreshAbort = ac;
    const firstLoad = this.messages.length === 0 && !this.conversation;
    this.loading = firstLoad;
    const rev = conversations.revision();
    try {
      const d = await api.getConversation(this.id, { limit: MESSAGE_PAGE, signal: ac.signal });
      // Render once with highlighting/math instead of re-rendering when
      // the libraries arrive.
      if (firstLoad) await preloadLibsFor(d.messages.map((m) => m.content));
      if (gen !== this.#gen || this.streaming) return d.messages; // superseded in the view
      const prev = this.messages.at(-1);
      this.#apply(d, rev);
      this.loadError = '';
      this.notFound = false;
      this.#dismissLoadToast();
      // The server marks streams with an expired heartbeat as interrupted
      // on read, so polling ends even if the generating server crashed.
      // While the answer grows (saved about once a second), poll at the
      // base rate; back off once it stalls.
      const cur = d.messages.at(-1);
      if (cur?.status === 'streaming') {
        if (prev?.id === cur.id && prev.updated_at !== cur.updated_at) this.#pollAttempt = 0;
        this.#schedulePoll();
      }
      return d.messages;
    } catch (e) {
      if (gen !== this.#gen || e instanceof AuthError) return null;
      if (e instanceof ApiError && e.status === 404) {
        // Also on a quiet re-read: it was deleted elsewhere (another tab).
        this.notFound = true;
        this.loadError = '대화를 찾을 수 없습니다.';
        this.#dismissLoadToast(); // the page says so instead
      } else if (opts.poll || this.messages.at(-1)?.status === 'streaming') {
        this.#schedulePoll(); // transient: keep polling with backoff
      } else if (this.messages.length === 0) {
        this.loadError = errText(e);
      } else if (!opts.quiet) {
        this.#dismissLoadToast();
        this.#loadToast = ui.showError('대화를 불러오지 못했습니다: ' + errText(e), { label: '다시 시도', run: () => void this.refresh() }, requestDetail(e));
      }
    } finally {
      if (gen === this.#gen) {
        this.loading = false;
        this.#refreshAbort = null;
      }
    }
    return null;
  }

  /** Prepends the page before the oldest loaded message. Returns whether anything was added. */
  async loadOlder(): Promise<boolean> {
    const before = this.messages[0]?.id;
    if (!this.hasMoreBefore || this.loadingOlder || !before || before.startsWith('tmp-')) return false;
    this.loadingOlder = true;
    try {
      const d = await api.getConversation(this.id, { limit: MESSAGE_PAGE, before });
      if (this.messages[0]?.id !== before) return false; // the view was replaced meanwhile
      await preloadLibsFor(d.messages.map((m) => m.content), 300);
      const known = new Set(this.messages.map((m) => m.id));
      const older = d.messages.filter((m) => !known.has(m.id));
      this.messages = [...older, ...this.messages];
      this.hasMoreBefore = d.has_more_before && older.length > 0;
      this.olderError = '';
      return older.length > 0;
    } catch (e) {
      if (!(e instanceof AuthError)) this.olderError = errText(e);
      return false;
    } finally {
      this.loadingOlder = false;
    }
  }
}
