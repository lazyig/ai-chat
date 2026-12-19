import { tick } from 'svelte';
import { SvelteMap } from 'svelte/reactivity';
import { api, apiPath, AuthError } from '../api';
import { mode } from '../mode.svelte';
import { clampSettings, offeredOptions } from '../modelOptions';
import { errText, requestDetail, streamErrorText } from '../errors';
import { router } from '../router.svelte';
import { load, save } from '../storage';
import type { AttachmentMeta, Conversation, ConversationSettings, Message } from '../types';
import { textProjection } from '../parts';
import { AttachmentList, blockText, type Chip } from './attachments.svelte';
import { ChatView } from './chatView.svelte';
import { connectors } from './connectors.svelte';
import { conversations } from './conversations.svelte';
import { draftKey, editKey, saveDraftNow, syspromptKey } from './drafts';
import { models } from './models.svelte';
import { lastServerId, runTurn, tempAssistantMessage, tempUserMessage, type TurnResult } from './turn';
import { copyText, focusComposer, ui } from './ui.svelte';
import { conversationMarkdown, downloadText, exportFileName, fetchAllMessages } from '../export';

/** What a conversation's row in the sidebar shows besides its title (chat.activity). */
export type Activity = 'streaming' | 'done' | 'error';

/** A conversation a first send created (#send); `pushed`: it pushed the conversation's address. */
type Created = { id: string; systemPrompt: string; settings: ConversationSettings; pushed: boolean };

const LAST_MODEL_KEY = 'lastModel';
/** The effort and thinking display chosen last (owner only): new chats start with them. */
const LAST_OPTIONS_KEY = 'lastOptions';
const MAX_VIEWS = 20;
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const defaultToolSettings = (): ConversationSettings => ({ web_search: true, code_execution: true });

type LastOptions = Pick<ConversationSettings, 'effort' | 'show_thinking'>;

function loadLastOptions(): LastOptions {
  if (mode.guest) return {};
  try {
    const o = JSON.parse(load(LAST_OPTIONS_KEY) || 'null') as Record<string, unknown> | null;
    const out: LastOptions = {};
    if (typeof o?.effort === 'string' && ['low', 'medium', 'high', 'max'].includes(o.effort)) out.effort = o.effort as LastOptions['effort'];
    if (o?.show_thinking === true) out.show_thinking = true;
    return out;
  } catch {
    return {};
  }
}

/** Remembers the effort / thinking display of `patch` (the keys it sets). */
function rememberOptions(patch: ConversationSettings) {
  if (mode.guest || (!('effort' in patch) && !('show_thinking' in patch))) return;
  const next: LastOptions = { ...loadLastOptions() };
  if ('effort' in patch) next.effort = patch.effort || undefined;
  if ('show_thinking' in patch) next.show_thinking = patch.show_thinking || undefined;
  save(LAST_OPTIONS_KEY, JSON.stringify(next));
}

/**
 * Settings of a new chat: the documented tool defaults plus the last chosen
 * effort and thinking display. Kept as chosen; what the selected model does
 * not offer is left out when they are read (offeredOptions), so switching
 * back to a model that offers them brings them back.
 */
function newChatSettings(): ConversationSettings {
  const s = defaultToolSettings();
  const last = loadLastOptions();
  if (last.effort) s.effort = last.effort;
  if (last.show_thinking) s.show_thinking = true;
  return s;
}

/** Touch: moving the focus to the composer would pop up the keyboard. */
const coarsePointer = () => typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches;

/**
 * A turn was started from a control that is now gone (the action row and
 * notices hide while generating, the message editor closes): once the DOM
 * has caught up, put the keyboard focus on the composer instead of leaving
 * it on <body>. Not on touch, and not when the focus already went elsewhere.
 */
function keepFocusAfterStart() {
  if (typeof document === 'undefined' || coarsePointer()) return;
  void tick().then(() =>
    requestAnimationFrame(() => {
      const a = document.activeElement;
      if (!a || a === document.body || !a.isConnected) focusComposer();
    }),
  );
}

class ChatStore {
  #views = new SvelteMap<string, ChatView>();
  /** Finished turns of conversations that were not open (chat.activity). */
  #unseen = new SvelteMap<string, 'done' | 'error'>();
  /** The new-chat view: keeps its draft while other conversations are open. */
  #home: ChatView = new ChatView('', (v) => this.current === v);
  current = $state<ChatView>(this.#home);
  /** Settings for a not-yet-created conversation. */
  draft = $state<{ provider: string; model: string; systemPrompt: string; settings: ConversationSettings }>({
    provider: '',
    model: '',
    systemPrompt: '',
    settings: defaultToolSettings(),
  });
  #lastResync = 0;

  constructor() {
    const last = load(LAST_MODEL_KEY);
    if (last) {
      const [provider, model] = last.split('\u0000');
      this.draft.provider = provider ?? '';
      this.draft.model = model ?? '';
    }
    this.draft.settings = newChatSettings();
    conversations.onDeleted(this.#dropUnseen);
  }

  /**
   * 'streaming' while a turn of conversation `id` runs in this tab;
   * 'done' / 'error' when one finished while it was not open (until it is
   * opened); null otherwise. Reactive.
   */
  activity(id: string): Activity | null {
    if (this.#views.get(id)?.streaming) return 'streaming';
    return this.#unseen.get(id) ?? null;
  }

  /** Conversations with an unseen finished turn (tab title, menu button dot). */
  get unseenCount(): number {
    return this.#unseen.size;
  }

  /** Provider/model shown in the selector for the current view. */
  get selected(): { provider: string; model: string } {
    const v = this.current;
    const c = v.conversation;
    if (c && c.provider) return { provider: c.provider, model: c.model };
    if (v.id && !c) {
      // Still loading: the sidebar row already knows the model.
      const row = conversations.items.find((x) => x.id === v.id);
      if (row?.provider) return { provider: row.provider, model: row.model };
    }
    if (mode.canChooseModel && this.draft.provider && models.has(this.draft.provider, this.draft.model)) return this.draft;
    return { provider: models.defaultProvider, model: models.defaultModel };
  }

  /**
   * Tools/thinking settings of the current view (the draft's for a new
   * chat; none while an existing conversation loads: the list row has no
   * settings, so the UI shows placeholders until view.ready).
   */
  get settings(): ConversationSettings {
    const v = this.current;
    if (v.conversation) return v.conversation.settings ?? {};
    return v.id ? {} : this.#draftSettings();
  }

  /**
   * The new chat's settings as shown and sent: the owner's remembered
   * effort / thinking only where the selected model offers them, and, unless
   * chosen, the connectors new chats use (guests are clamped by the link
   * policy instead, clampSettings).
   */
  #draftSettings(): ConversationSettings {
    if (mode.guest) return this.draft.settings;
    const { provider, model } = this.selected;
    const st = offeredOptions(this.draft.settings, models.caps(provider, model));
    if (st.connectors || !connectors.defaults.length) return st;
    return { ...st, connectors: connectors.defaults };
  }

  /** Turns a connector on or off in the current view, and for new chats. */
  setConnector(id: string, on: boolean) {
    const ids = (this.settings.connectors ?? []).filter((x) => x !== id);
    if (on) ids.push(id);
    connectors.setDefault(id, on);
    return this.setSettings({ connectors: ids });
  }

  /** Changes settings (merged); PATCHes an existing conversation (optimistic, reverted on failure). */
  async setSettings(patch: ConversationSettings) {
    const v = this.current;
    const c = v.conversation;
    if (v.id && !c) return; // still loading: the controls are placeholders
    rememberOptions(patch);
    if (!c) {
      this.draft.settings = { ...this.draft.settings, ...patch };
      return;
    }
    // Remembered for new chats: the new-chat view follows at once (not only after a reload).
    if (!mode.guest && ('effort' in patch || 'show_thinking' in patch)) {
      const d: ConversationSettings = { ...this.draft.settings };
      if ('effort' in patch) {
        if (patch.effort) d.effort = patch.effort;
        else delete d.effort;
      }
      if ('show_thinking' in patch) {
        if (patch.show_thinking) d.show_thinking = true;
        else delete d.show_thinking;
      }
      this.draft.settings = d;
    }
    const prev = c.settings ?? {};
    v.conversation = { ...c, settings: { ...prev, ...patch } };
    const keys = Object.keys(patch) as (keyof ConversationSettings)[];
    // Applies `from` for the keys of this change that still hold the value it
    // set: a later change (another PATCH, or a turn that carried the
    // settings) must not be clobbered by this response.
    const settleKeys = (from: ConversationSettings) => {
      if (v.conversation?.id !== c.id) return;
      const cur: ConversationSettings = { ...(v.conversation.settings ?? {}) };
      for (const k of keys) if (cur[k] === patch[k]) (cur as Record<string, unknown>)[k] = from[k];
      v.conversation = { ...v.conversation, settings: cur };
    };
    try {
      const { conversation } = await conversations.patch(c.id, { settings: patch });
      settleKeys(conversation.settings ?? patch);
      if (v.conversation?.id === c.id) v.conversation = { ...v.conversation, updated_at: conversation.updated_at };
      conversations.merge(c.id, { updated_at: conversation.updated_at });
    } catch (e) {
      settleKeys(prev);
      if (!(e instanceof AuthError)) ui.showError('설정을 저장하지 못했습니다: ' + errText(e), undefined, requestDetail(e));
    }
  }

  /**
   * The current view's settings for a turn body (undefined when there are
   * none). Guests send only what the model offers under the policy.
   */
  #turnSettings(): ConversationSettings | undefined {
    let st = this.settings;
    if (mode.guest) st = clampSettings(st, models.caps(this.selected.provider, this.selected.model));
    return Object.keys(st).length ? { ...st } : undefined;
  }

  /**
   * provider/model for a request body. A guest who may not choose the model
   * sends none (the server applies the link's model rules, design 2.5).
   */
  #modelFields(provider: string, model: string): { provider?: string; model?: string } {
    if (!mode.canChooseModel) return {};
    return { provider: provider || undefined, model: model || undefined };
  }

  get systemPrompt(): string {
    const v = this.current;
    if (v.conversation) return v.conversation.system_prompt ?? '';
    // An existing conversation still loading: not the new-chat draft's prompt.
    return v.id ? '' : this.draft.systemPrompt;
  }

  open(id: string) {
    let v = this.#views.get(id);
    if (!v) {
      v = new ChatView(id, (v) => this.current === v);
      this.#views.set(id, v);
    }
    this.#switchTo(v);
    this.#unseen.delete(id);
    void v.refresh();
    this.#evict();
  }

  openDraft() {
    if (this.#home.id) this.#home = new ChatView('', (v) => this.current === v);
    this.#switchTo(this.#home);
  }

  /**
   * Makes `v` the current view. The previous view's error toasts go: their
   * retry offers only work there (its composer keeps a failed text).
   */
  #switchTo(v: ChatView) {
    const prev = this.current;
    if (prev !== v) prev.dismissToasts();
    this.current = v;
  }

  /**
   * Opens the new-chat view with `text` in the composer (too-long
   * conversations, C5) and the turn's attachments as new chips: they are
   * bound to the old conversation, so they are downloaded and uploaded
   * again (AttachmentList.addStored).
   */
  continueInNewChat(text: string, attachments: AttachmentMeta[] = []) {
    this.openDraft();
    router.navigate('/');
    const home = this.current;
    if (text) home.draftText = home.draftText.trim() ? home.draftText + '\n\n' + text : text;
    home.attachments.addStored(attachments);
    ui.toast('새 채팅에서 이어서 보낼 수 있습니다. 필요하면 앞의 맥락을 요약해 덧붙이세요.');
  }

  /**
   * "새 대화 시작" on a conversation that does not exist (view.notFound):
   * opens the new chat with the text typed into the missing conversation's
   * composer, and forgets that conversation.
   */
  newChatFromMissing() {
    const v = this.current;
    if (!v.id) return;
    const text = v.draftText;
    this.forget(v.id); // opens the new chat (replacing the address)
    const home = this.current;
    if (text.trim()) home.draftText = home.draftText.trim() ? home.draftText + '\n\n' + text : text;
  }

  forget(id: string) {
    const v = this.#views.get(id);
    v?.abort?.abort();
    v?.invalidate();
    this.#views.delete(id);
    this.#unseen.delete(id);
    v?.dismissToasts();
    conversations.forgetFields(id);
    saveDraftNow(draftKey(id), '');
    saveDraftNow(editKey(id), '');
    saveDraftNow(syspromptKey(id), '');
    v?.attachments.clear();
    v?.editAttachments.clear();
    if (this.current.id === id) {
      this.openDraft();
      router.navigate('/', { replace: true });
    }
  }

  /** Keep at most MAX_VIEWS cached views (never evict busy ones). Drafts live in storage. */
  #evict() {
    if (this.#views.size <= MAX_VIEWS) return;
    for (const [id, v] of this.#views) {
      if (this.#views.size <= MAX_VIEWS) break;
      // Uploads in progress belong to the view's chips; keep it until they finish.
      if (v !== this.current && !v.busy && !v.streaming && !v.attachments.busy && !v.editAttachments.busy) {
        v.invalidate();
        this.#views.delete(id);
        conversations.forgetFields(id);
      }
    }
  }

  /**
   * Re-reads the current conversation and the sidebar (the tab became
   * visible again or came back online). Throttled.
   */
  resync() {
    const now = Date.now();
    if (now - this.#lastResync < 3000 || ui.authExpired) return;
    this.#lastResync = now;
    const v = this.current;
    if (v.id && !v.busy && !v.streaming) void v.refresh({ quiet: true });
    void conversations.refreshTop();
    if (models.error) void models.load();
  }

  /** Conversations deleted elsewhere (a list refresh dropped them): no unseen mark stays behind. */
  #dropUnseen = (ids: string[]) => {
    for (const id of ids) this.#unseen.delete(id);
  };

  async setModel(provider: string, model: string) {
    const v = this.current;
    const c = v.conversation;
    if (v.id && !c) return; // still loading: the selector is a placeholder
    save(LAST_MODEL_KEY, provider + '\u0000' + model);
    this.draft.provider = provider;
    this.draft.model = model;
    if (!c) return;
    const prev = { provider: c.provider, model: c.model };
    v.conversation = { ...c, provider, model };
    try {
      const { conversation, current } = await conversations.patch(c.id, { provider, model });
      const fields: Partial<Conversation> = { updated_at: conversation.updated_at };
      if (current.includes('provider')) fields.provider = conversation.provider;
      if (current.includes('model')) fields.model = conversation.model;
      if (v.conversation?.id === c.id) v.conversation = { ...v.conversation, ...fields };
      conversations.merge(c.id, fields);
    } catch (e) {
      const current = (e as { current?: string[] }).current ?? [];
      if (v.conversation?.id === c.id && current.includes('provider')) v.conversation = { ...v.conversation, ...prev };
      if (!(e instanceof AuthError)) ui.showError('모델을 바꾸지 못했습니다: ' + errText(e), undefined, requestDetail(e));
    }
  }

  async setSystemPrompt(text: string) {
    const v = this.current;
    if (!v.id) {
      this.draft.systemPrompt = text;
      return;
    }
    const c = v.conversation;
    if (!c) throw new Error('대화를 불러오는 중입니다');
    try {
      const { conversation, current } = await conversations.patch(c.id, { system_prompt: text });
      if (v.conversation?.id === c.id) {
        v.conversation = {
          ...v.conversation,
          updated_at: conversation.updated_at,
          ...(current.includes('system_prompt') ? { system_prompt: conversation.system_prompt ?? text } : {}),
        };
      }
      conversations.merge(c.id, { updated_at: conversation.updated_at });
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('시스템 프롬프트를 저장하지 못했습니다: ' + errText(e), undefined, requestDetail(e));
      throw e;
    }
  }

  /** Renames a conversation; the open view (if any) follows. */
  async rename(id: string, title: string) {
    const views = [...new Set([this.#views.get(id), this.current])].filter((v): v is ChatView => v?.conversation?.id === id);
    const before = new Map(views.map((v) => [v, v.conversation!.title]));
    for (const v of views) v.conversation = { ...v.conversation!, title };
    try {
      const c = await conversations.rename(id, title);
      for (const v of views) if (v.conversation?.title === title) v.conversation = { ...v.conversation, title: c.title };
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('이름을 바꾸지 못했습니다: ' + errText(e), undefined, requestDetail(e));
      // The previous title at once (also offline, where the re-read fails),
      // then the server's.
      for (const v of views) if (v.conversation?.id === id && v.conversation.title === title) v.conversation = { ...v.conversation, title: before.get(v)! };
      for (const v of views) void v.refresh({ quiet: true });
    }
  }

  /** Deletes a conversation (after confirmation). */
  async remove(id: string) {
    try {
      await conversations.remove(id);
      this.forget(id);
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('대화를 삭제하지 못했습니다: ' + errText(e), undefined, requestDetail(e));
    }
  }

  /** The whole conversation: from the open view when it has everything, else from the server. */
  async #wholeConversation(id: string): Promise<{ conversation: Conversation; messages: Message[] }> {
    // A cached view may be stale (changed in another tab): refresh it first.
    const v = this.#views.get(id);
    if (v?.conversation && !v.busy && !v.streaming && (await v.refresh({ quiet: true }))) {
      if (!v.hasMoreBefore && v.conversation?.system_prompt !== undefined) {
        return { conversation: v.conversation, messages: v.messages.filter((m) => !m.id.startsWith('tmp-')) };
      }
    }
    return fetchAllMessages(id);
  }

  /** Copies (`copy`) or downloads a conversation as Markdown. */
  async exportConversation(id: string, mode: 'copy' | 'download') {
    try {
      const { conversation, messages } = await this.#wholeConversation(id);
      const md = conversationMarkdown(conversation, messages, (p, m) => models.label(p, m));
      if (mode === 'download') {
        downloadText(exportFileName(conversation), md);
      } else if (await copyText(md)) {
        ui.toast('대화를 마크다운으로 복사했습니다');
      } else {
        ui.showError('복사하지 못했습니다');
      }
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('내보내지 못했습니다: ' + errText(e), undefined, requestDetail(e));
    }
  }

  /** Reserves `v` for a turn. Returns its abort controller, or null if it is busy. */
  #beginTurn(v: ChatView): AbortController | null {
    // An expired session would only fail the request (the banner tells why).
    if (v.busy || ui.authExpired) return null;
    v.busy = true; // reserve before any await
    v.streaming = true;
    v.retryFailed = null;
    v.invalidate();
    const ac = new AbortController();
    // Installed before creating a draft conversation so "stop" works during
    // that request too.
    v.abort = ac;
    return ac;
  }

  #endTurn(v: ChatView) {
    v.busy = false;
    v.streaming = false;
    v.abort = null;
  }

  /** Sends a user message. Returns false if it was not sent (the composer restores the text). */
  async send(text: string): Promise<boolean> {
    const v = this.current;
    // An existing conversation that hasn't loaded yet must not turn into a new one.
    if (v.busy || (!text.trim() && v.attachments.empty) || !v.attachments.ready || !v.ready || v.notFound || !ui.online || ui.authExpired) return false;
    if (!this.#containerFilesOK(v.attachments.chips)) return false;
    const ac = this.#beginTurn(v);
    if (!ac) return false;
    // The chips leave the composer with the text and come back if the turn did not start.
    const chips = v.attachments.take();
    let ok = false;
    try {
      ok = await this.#send(v, ac, text, chips);
      return ok;
    } finally {
      if (ok) AttachmentList.dispose(chips);
      else v.attachments.restore(chips);
      const expired = this.#expired.get(v);
      if (expired) {
        this.#expired.delete(v);
        v.attachments.markExpired(expired);
      }
      this.#endTurn(v);
    }
  }

  /**
   * Send-time check (docs 14): office files need code execution on a model
   * with a code execution container; otherwise tell why and don't send
   * (the server would refuse the turn the same way).
   */
  #containerFilesOK(chips: Chip[]): boolean {
    const { provider, model } = this.selected;
    const caps = models.caps(provider, model);
    const code = !!this.settings.code_execution;
    // Safety net: Send is already disabled with the same text (atts.blocked).
    const t = blockText(chips, caps, code);
    if (!t) return true;
    ui.showError(t);
    return false;
  }

  /** Views whose last turn was refused with 409 attachment_expired, with the ids reported gone. */
  #expired = new Map<ChatView, string[]>();

  /** Sends `text` again from a failed-send toast (takes it out of the composer if it is there). */
  async resend(v: ChatView, text: string) {
    if (this.current !== v) {
      ui.showError('다른 대화로 이동해 다시 보내지 않았습니다');
      return;
    }
    const restore = v.draftText === text;
    if (restore) v.draftText = '';
    const ok = await this.send(text);
    if (!ok && restore && !v.draftText) v.draftText = text;
  }

  async #send(v: ChatView, ac: AbortController, text: string, chips: Chip[]): Promise<boolean> {
    const metas = chips.map((c) => c.meta!).filter(Boolean);
    // Primitives, before any await: `selected` may be the mutable draft
    // object, and the selector can change while the conversation is created.
    const { provider, model } = this.selected;
    // The settings shown now travel with the turn (like provider/model), so
    // the turn uses them even while their PATCH is still outstanding.
    const settings = this.#turnSettings();
    const expected = lastServerId(v.messages);
    // Shown at once (also while a new conversation is created): the user's
    // message and the "generating" caret. The server's rows replace them.
    const temp = tempUserMessage(v.id, text, undefined, metas);
    const placeholder = tempAssistantMessage(v.id, provider, model);
    v.messages.push(temp, placeholder);
    const undo = () => {
      v.messages = v.messages.filter((m) => m.id !== temp.id && m.id !== placeholder.id);
    };
    /** The draft's prompt and settings this send moved to a conversation it created. */
    let created: Created | null = null;
    if (!v.id) {
      try {
        const draftSettings = mode.guest ? clampSettings(this.draft.settings, models.caps(provider, model)) : this.#draftSettings();
        const c = await api.createConversation({
          ...this.#modelFields(provider, model),
          // Guests have no system prompt (design 1.9): the key is never sent.
          system_prompt: (mode.owner && this.draft.systemPrompt) || undefined,
          settings: Object.keys(draftSettings).length ? draftSettings : undefined,
        });
        created = { id: c.id, systemPrompt: this.draft.systemPrompt, settings: this.draft.settings, pushed: false };
        v.adoptId(c.id);
        v.conversation = c;
        for (const m of v.messages) if (m.id === temp.id || m.id === placeholder.id) m.conversation_id = c.id;
        this.#views.set(c.id, v);
        this.draft.systemPrompt = '';
        this.draft.settings = newChatSettings();
        conversations.upsert(c);
        if (this.current === v) {
          const from = location.pathname;
          router.navigate(`/c/${c.id}`);
          created.pushed = location.pathname !== from;
        }
      } catch (e) {
        undo();
        if (!(e instanceof AuthError)) v.errorToasts.push(ui.showError('대화를 만들지 못했습니다: ' + errText(e), this.#retryAction(v, text), requestDetail(e)));
        return false;
      }
      if (ac.signal.aborted) {
        // Stopped while the conversation was being created: nothing was
        // sent, so the empty conversation goes again; the composer keeps the text.
        undo();
        this.#discardCreated(v, created);
        return false;
      }
    }

    const r = await runTurn(v, ac, {
      path: apiPath(`/conversations/${v.id}/messages`),
      body: {
        content: text,
        attachment_ids: metas.length ? metas.map((m) => m.id) : undefined,
        settings,
        ...this.#modelFields(provider, model),
        expected_last_message_id: expected,
      },
      tempUserId: temp.id,
      tempAssistantId: placeholder.id,
      text,
      undo,
      retry: this.#retryAction(v, text).run,
      continueInNewChat: () => this.continueInNewChat(text, metas),
    });
    if (r.code === 'attachment_expired') this.#expired.set(v, r.expiredIds ?? []);
    // The server refused the first message (an HTTP error, not a network
    // failure that may have raced it): don't leave an empty conversation.
    if (created && !r.started && r.refused) this.#discardCreated(v, created);
    this.#afterTurn(v, r);
    return r.started;
  }

  /**
   * The first turn of conversation `created` (made by this send) definitely
   * did not start: delete the empty conversation and turn `v` back into the
   * new-chat draft with the system prompt and settings it had; send()
   * restores the text and chips there. Only while `v` is still the new-chat
   * view and holds nothing bound to the conversation (chips added meanwhile).
   */
  #discardCreated(v: ChatView, created: Created | null) {
    if (!created || !mode.canDelete || mode.terminal || this.#home !== v || v.id !== created.id) return;
    if (v.messages.length || !v.attachments.empty || v.edit) return;
    const { id } = created;
    this.#views.delete(id);
    this.#unseen.delete(id);
    conversations.forgetFields(id);
    v.conversation = null;
    v.adoptId('');
    this.draft.systemPrompt = created.systemPrompt;
    this.draft.settings = created.settings;
    if (this.current === v) {
      // The entry this send pushed (/c/{id}) becomes '/' at once (the route
      // must not open the deleted conversation), then Back past it: the
      // '/' this send started from is the same page, so no dead Back stop.
      const pushedHere = created.pushed && location.pathname === router.href(`/c/${id}`);
      router.navigate('/', { replace: true });
      if (pushedHere) history.back();
    }
    // Quietly; the row is dropped at once and a racing list refresh can't bring it back.
    void conversations.discard(id);
  }

  #retryAction(v: ChatView, text: string) {
    return { label: '다시 시도', run: () => void this.resend(v, text) };
  }

  /** Replaces the trailing assistant message(s) with a new generation (optionally with another model). */
  regenerate(override?: { provider: string; model: string }): Promise<void> {
    return this.#regenerate(this.current, override);
  }

  async #regenerate(v: ChatView, override?: { provider: string; model: string }): Promise<void> {
    if (!v.conversation) return;
    const ac = this.#beginTurn(v);
    if (!ac) return;
    keepFocusAfterStart();
    try {
      const { provider, model } = override ?? this.selected;
      const expected = lastServerId(v.messages);
      const removed: Message[] = [];
      while (v.messages.at(-1)?.role === 'assistant') removed.unshift(v.messages.pop()!);
      // A retry of a failed / interrupted answer: if it fails again, say so on that answer.
      const failed = removed.at(-1);
      const retryOfFailed = failed?.status === 'error' || failed?.status === 'interrupted' ? failed.id : '';
      const placeholder = tempAssistantMessage(v.id, provider, model);
      v.messages.push(placeholder);
      const promptMsg = [...v.messages].reverse().find((m) => m.role === 'user');
      const prompt = promptMsg ? textProjection({ content: promptMsg.content, parts: null }) : '';
      const promptAtts = promptMsg?.attachments ?? [];
      const r = await runTurn(v, ac, {
        path: apiPath(`/conversations/${v.id}/regenerate`),
        body: { ...this.#modelFields(provider, model), settings: this.#turnSettings(), expected_last_message_id: expected },
        tempAssistantId: placeholder.id,
        quietRestore: !!retryOfFailed,
        undo: () => {
          v.messages = [...v.messages.filter((m) => m.id !== placeholder.id), ...removed];
        },
        // The same conversation, only if it still looks as it did (the
        // server also rejects a changed one through expected_last_message_id).
        retry: () => {
          if (this.current !== v || v.busy || lastServerId(v.messages) !== expected) {
            ui.showError('대화가 바뀌어 다시 시도하지 않았습니다');
            return;
          }
          void this.#regenerate(v, { provider, model });
        },
        continueInNewChat: prompt || promptAtts.length ? () => this.continueInNewChat(prompt, promptAtts) : undefined,
      });
      if (retryOfFailed && r.restored && r.error) this.#retryFailedAgain(v, retryOfFailed, r.error);
      this.#afterTurn(v, r);
    } finally {
      this.#endTurn(v);
    }
  }

  /**
   * Replaces the last user message with new text and generates a new answer
   * (the server deletes the old message and its answer in the same
   * transaction that starts the turn). Returns false if nothing was started;
   * the previous messages are then shown again.
   */
  async edit(messageId: string, text: string): Promise<boolean> {
    const v = this.current;
    const metas = v.editAttachments.metas;
    if (v.busy || !v.conversation || (!text.trim() && metas.length === 0) || !v.editAttachments.ready) return false;
    if (!this.#containerFilesOK(v.editAttachments.chips)) return false;
    const idx = v.messages.findIndex((m) => m.id === messageId);
    if (idx < 0 || v.messages.slice(idx + 1).some((m) => m.role === 'user')) {
      ui.showError('마지막 메시지만 수정할 수 있습니다 (더 새로운 메시지가 있습니다)');
      return false;
    }
    const ac = this.#beginTurn(v);
    if (!ac) return false;
    keepFocusAfterStart();
    try {
      const { provider, model } = this.selected;
      const expected = lastServerId(v.messages);
      const removed = v.messages.splice(idx);
      const temp = tempUserMessage(v.id, text, removed[0], metas);
      const placeholder = tempAssistantMessage(v.id, provider, model);
      v.messages.push(temp, placeholder);
      const r = await runTurn(v, ac, {
        path: apiPath(`/conversations/${v.id}/edit`),
        body: {
          message_id: messageId,
          content: text,
          attachment_ids: metas.map((m) => m.id),
          settings: this.#turnSettings(),
          ...this.#modelFields(provider, model),
          expected_last_message_id: expected,
        },
        tempUserId: temp.id,
        tempAssistantId: placeholder.id,
        text,
        // The open editor (v.edit) reappears on the restored message with the edited text.
        undo: () => {
          v.messages = [...v.messages.filter((m) => m.id !== temp.id && m.id !== placeholder.id), ...removed];
        },
        continueInNewChat: () => this.continueInNewChat(text, metas),
      });
      // Restored: the old message is back; keep the editor with the new text.
      if (r.started && !r.restored) v.edit = null;
      if (r.code === 'attachment_expired') v.editAttachments.markExpired(r.expiredIds);
      this.#afterTurn(v, r);
      return r.started;
    } finally {
      this.#endTurn(v);
    }
  }

  /**
   * Stops the answer being generated. A dropped connection does not stop
   * it on the server, so the stop is sent explicitly (only for the answer
   * shown, never a newer turn); this tab's stream is aborted at once and
   * the turn reads the final state back once the stop was answered.
   */
  stop() {
    const v = this.current;
    if (!v.generating) return;
    if (v.id) {
      const last = v.messages.at(-1);
      const msgId = last && last.role === 'assistant' && last.status === 'streaming' && !last.id.startsWith('tmp-') ? last.id : undefined;
      const req = api.stopTurn(v.id, msgId);
      if (v.streaming) v.stopRequest = req;
      else {
        // Generating without this tab's stream: show the stopped answer.
        void req.then(() => v.refresh({ quiet: true })).catch(() => undefined);
        return;
      }
    }
    v.abort?.abort();
  }

  #afterTurn(v: ChatView, r: TurnResult) {
    if (r.titlePending) void this.#pollTitle(v);
    // Finished while another conversation was open: mark it in the sidebar until opened.
    // A restored failure (a regenerate / edit / retry the server rolled
    // back) shows the old answer again, but the turn failed.
    const failed = !r.started || (!!r.restored && !!r.error) || v.messages.at(-1)?.status === 'error';
    if (v.id && this.current !== v && this.#views.get(v.id) === v) {
      this.#unseen.set(v.id, failed ? 'error' : 'done');
      // Finished in the background: its error toasts are not about the open
      // conversation (and their retry would not run there); they expire.
      for (const id of v.errorToasts) ui.unstick(id);
    }
  }

  /**
   * The retry of failed answer `messageId` failed again and the server
   * restored it: shown on that answer (with the new error) instead of a
   * toast, as the restored message alone looks exactly as before.
   */
  #retryFailedAgain(v: ChatView, messageId: string, err: { text: string; kind?: string }) {
    if (!v.messages.some((m) => m.id === messageId)) {
      // Not reloaded (the reload failed): fall back to the toast.
      const et = streamErrorText(err.kind, err.text);
      v.errorToasts.push(ui.showError(et.headline, undefined, mode.owner ? et.detail : undefined));
      return;
    }
    v.retryFailed = { messageId, at: Date.now(), error: err.text, kind: err.kind };
    if (this.current === v) ui.announce('다시 시도했지만 실패했습니다');
  }

  /**
   * The last user message when it can be edited now (no turn running, the
   * user may edit, no editor open): ArrowUp in an empty composer edits it.
   */
  get lastEditable(): Message | null {
    const v = this.current;
    if (v.busy || !v.conversation || !mode.canEdit || v.edit || v.notFound) return null;
    for (let i = v.messages.length - 1; i >= 0; i--) {
      const m = v.messages[i];
      if (m.role === 'user') return m.id.startsWith('tmp-') ? null : m;
    }
    return null;
  }

  /** Opens the editor of the current view's message `m` (with its attachments). */
  startEdit(m: Message) {
    const v = this.current;
    v.editAttachments.setFrom(m.attachments);
    v.edit = { messageId: m.id, text: m.content };
  }

  /** Opens the editor of the last user message; false when it cannot be edited now (lastEditable). */
  editLast(): boolean {
    const m = this.lastEditable;
    if (!m) return false;
    this.startEdit(m);
    return true;
  }

  /**
   * The server is generating a title in the background (done.title_pending):
   * re-read the conversation a few times until the title changes.
   */
  async #pollTitle(v: ChatView) {
    const id = v.id;
    const before = v.conversation?.title ?? '';
    // The server gives the job 20s (api.titleTimeout); the last read is
    // after that, at ~22.7s.
    for (const delay of [1200, 2500, 5000, 9000, 5000]) {
      await sleep(delay);
      if (v.id !== id || !this.#views.has(id) || ui.authExpired) return; // deleted / forgotten
      try {
        const { conversation: c } = await api.getConversation(id, { limit: 1 });
        if (c.title !== before) {
          // Only the title: the rest of the view may be newer than this read.
          if (v.conversation && v.conversation.title === before) v.conversation = { ...v.conversation, title: c.title };
          conversations.setTitle(id, c.title, before);
          return;
        }
      } catch {
        return;
      }
    }
  }
}

export const chat = new ChatStore();
