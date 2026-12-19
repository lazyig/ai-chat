// One generation turn (send, regenerate or edit) over SSE, and the recovery
// paths when it does not end cleanly. Extracted from the chat store; the
// store prepares the optimistic state and reacts to the result.
import { api, ApiError, AuthError, streamSSE, type NoticeDetail, type StreamEvent, type TurnBody } from '../api';
import { checkBuild } from '../build';
import { errText, quotaCappedText, requestDetail, shareKindText, streamErrorText, toolsLimitedText, TOO_LONG_KINDS } from '../errors';
import { guestHooks, mode } from '../mode.svelte';
import { PartsBuilder } from '../parts';
import type { AttachmentMeta, Conversation, Message } from '../types';
import { conversations } from './conversations.svelte';
import { ui, type ToastAction } from './ui.svelte';

/** What runTurn needs from a chat view (see ChatView in chatView.svelte.ts). */
export interface TurnView {
  id: string;
  conversation: Conversation | null;
  messages: Message[];
  streaming: boolean;
  abort: AbortController | null;
  refresh(opts?: { poll?: boolean; quiet?: boolean }): Promise<Message[] | null>;
  mergeConversation(c: Conversation, rev: number): void;
  /** Ids of this view's turn-error toasts; dismissed once a later turn completes. */
  errorToasts?: number[];
  /** The server answered 404 to a refresh (the conversation is gone). */
  notFound?: boolean;
  /**
   * The stop request of the user's stop (chat.stop), awaited before the
   * server's state is read back; cleared by runTurn.
   */
  stopRequest?: Promise<unknown> | null;
  /**
   * Set when a turn ends (before `streaming` turns false): it failed, also
   * when the server restored the previous answer (which looks unchanged).
   */
  lastTurnFailed?: boolean;
}

export interface TurnSpec {
  path: string;
  body: TurnBody;
  /** Undoes the optimistic changes; called when the turn did not start. */
  undo: () => void;
  /** The optimistic user message to replace with the server's. */
  tempUserId?: string;
  /** The optimistic assistant placeholder to replace with the server's (tempAssistantMessage). */
  tempAssistantId?: string;
  /**
   * A restored error is shown by the caller next to the restored message
   * (TurnResult.error), so no toast (except for too-long conversations,
   * whose toast offers to continue in a new chat).
   */
  quietRestore?: boolean;
  /** The user text of this turn (to recognise it in the server's state). */
  text?: string;
  /** Offered as "다시 시도" when the turn failed before starting. */
  retry?: () => void;
  /** Starts a new chat with this turn's prompt (too-long conversations). */
  continueInNewChat?: () => void;
}

export interface TurnResult {
  /** The turn started on the server (for sends: the user message was saved). */
  started: boolean;
  /** It failed and the server restored the previous state (regenerate/edit). */
  restored?: boolean;
  titlePending: boolean;
  /** The error code when the server refused to start the turn (e.g. attachment_expired). */
  code?: string;
  /** attachment_expired: the attachment ids the server reported as gone ([] = not reported). */
  expiredIds?: string[];
  /**
   * The server answered the request with an HTTP error: it definitely did
   * not start the turn (unlike a network failure or a stop, which may race it).
   */
  refused?: boolean;
  /** The SSE error event of a turn that started (its client-side text and kind). */
  error?: { text: string; kind?: string };
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const RECONCILE_DELAYS = [300, 1000, 3000];

/** Guest turn error kinds after which the link/session state is re-checked (7.6). */
const RECHECK_KINDS = new Set(['link_revoked', 'link_check_failed']);

/**
 * expected_last_message_id (C2): the last message this tab knows that has a
 * server id (never a temp id), or "" when the conversation is empty.
 */
export function lastServerId(messages: Message[]): string {
  for (let i = messages.length - 1; i >= 0; i--) if (!messages[i].id.startsWith('tmp-')) return messages[i].id;
  return '';
}

/** An optimistic user message shown until the server confirms the turn. */
export function tempUserMessage(conversationId: string, text: string, base?: Message, attachments?: AttachmentMeta[]): Message {
  const now = new Date().toISOString();
  return {
    conversation_id: conversationId, parent_id: null, provider: '', model: '', status: 'complete', error: '',
    input_tokens: null, output_tokens: null,
    ...base,
    id: 'tmp-' + Math.random().toString(36).slice(2),
    role: 'user', content: text, created_at: now, updated_at: now,
    parts: null,
    attachments: attachments?.length ? attachments : undefined,
  };
}

/**
 * An optimistic assistant row shown (as the "generating" caret) from the
 * moment a turn is sent until the server's message event replaces it.
 */
export function tempAssistantMessage(conversationId: string, provider = '', model = ''): Message {
  const now = new Date().toISOString();
  return {
    id: 'tmp-' + Math.random().toString(36).slice(2),
    conversation_id: conversationId, parent_id: null, role: 'assistant', content: '', provider, model,
    status: 'streaming', error: '', input_tokens: null, output_tokens: null, created_at: now, updated_at: now,
    parts: null,
  };
}

/** Error toast of a turn of `v` (remembered, so a later successful turn can dismiss it). */
function turnError(v: TurnView, text: string, action?: ToastAction, detail?: string): number {
  const id = ui.showError(text, action, detail);
  if (v.errorToasts) v.errorToasts.push(id);
  return id;
}

/** A turn of `v` completed (or `v` is no longer shown): its error toasts and their retry offers are stale. */
export function dismissTurnErrors(v: Pick<TurnView, 'errorToasts'>) {
  if (!v.errorToasts?.length) return;
  for (const id of v.errorToasts) ui.dismiss(id);
  v.errorToasts.length = 0;
}

/** A batched streaming increment: text of part i (i undefined: older server) or thinking text. */
type Op = { kind: 'text' | 'part'; i: number | undefined; text: string };

/**
 * Runs one SSE turn on `v` (which the caller marked busy/streaming and
 * changed optimistically). Every way a turn can end goes through here:
 *   - `done`/`error` event: finished; nothing to reconcile.
 *   - ended after `message` without `done`/`error` (stop, dropped
 *     connection): the turn started; keep the shown text and reconcile with
 *     the server (refresh polls while the row is still streaming). A
 *     dropped connection does not stop the generation: the server goes on
 *     and the poll shows the answer; only the stop endpoint ends it.
 *   - failed before `message`: undo the optimistic state, then
 *       AuthError: nothing more (the banner asks to log in again);
 *       409 stale/busy: refresh (the conversation changed elsewhere, or is
 *         generating there) and tell the user;
 *       other HTTP errors: the server changed nothing; toast (with retry);
 *       network error, stop, or a proxy's 5xx without an app error code:
 *         the server may or may not have started the turn; take its state
 *         as the truth (retrying the read).
 */
export async function runTurn(v: TurnView, ac: AbortController, spec: TurnSpec): Promise<TurnResult> {
  v.streaming = true;
  v.abort = ac;
  const rev = conversations.revision();
  let asst: Message | null = null;
  let gotMessage = false;
  let finished = false;
  let restored = false;
  /** The final state shown may not be the server's: reload after the stream. */
  let mustReload = false;
  let titlePending = false;
  let turnErr: TurnResult['error'];
  let pending: Op[] = [];
  let raf = 0;
  let builder: PartsBuilder | null = null;
  // Deltas (text and thinking) are batched and applied at most once per
  // animation frame so the markdown is re-rendered at display rate, not per
  // token. Structural events flush the batch first (design 4.5).
  const flush = () => {
    if (raf) cancelAnimationFrame(raf);
    raf = 0;
    if (builder) {
      for (const op of pending) {
        if (op.kind === 'text') builder.text(op.i, op.text);
        else builder.delta(op.i!, op.text);
      }
    }
    pending = [];
  };
  const queue = (op: Op) => {
    const last = pending.at(-1);
    if (last && last.kind === op.kind && last.i === op.i) last.text += op.text;
    else pending.push(op);
    if (!raf) raf = requestAnimationFrame(flush);
  };
  const settle = (m: Message | null, err?: string) => {
    flush();
    if (!asst) return;
    if (m) Object.assign(asst, m);
    else if (err !== undefined) {
      // The server could not persist the final state; show it as failed.
      asst.status = 'error';
      asst.error = err;
    }
  };

  const onEvent = (ev: StreamEvent) => {
    switch (ev.type) {
      case 'message': {
        gotMessage = true;
        v.mergeConversation(ev.conversation, rev);
        conversations.upsert(conversations.protect(ev.conversation, rev));
        if (spec.tempUserId && ev.user_message) {
          const i = v.messages.findIndex((m) => m.id === spec.tempUserId);
          if (i >= 0) v.messages[i] = ev.user_message;
        }
        const row = { ...ev.assistant_message, parts: ev.assistant_message.parts ?? null };
        const k = spec.tempAssistantId ? v.messages.findIndex((m) => m.id === spec.tempAssistantId) : -1;
        if (k >= 0) v.messages[k] = row;
        else v.messages.push(row);
        // Read back through the (proxied) array: the live object.
        asst = v.messages[k >= 0 ? k : v.messages.length - 1];
        builder = new PartsBuilder(asst);
        checkBuild(ev.build);
        break;
      }
      case 'delta':
        if (ev.text) queue({ kind: 'text', i: ev.i, text: ev.text });
        break;
      case 'part_start':
        flush();
        builder?.start(ev.i, ev.part);
        break;
      case 'part_delta':
        if (ev.text) queue({ kind: 'part', i: ev.i, text: ev.text });
        break;
      case 'part_end':
        flush();
        builder?.end(ev.i, ev.part);
        break;
      case 'notice':
        flush();
        onNotice(asst, ev.kind, ev.detail);
        break;
      case 'file':
        flush();
        if (asst && ev.attachment && !asst.attachments?.some((a) => a.id === ev.attachment.id)) {
          asst.attachments = [...(asst.attachments ?? []), ev.attachment];
          asst.file_count = (asst.file_count ?? 0) + 1;
        }
        break;
      case 'done':
        finished = true;
        if (ev.quota) guestHooks.quota?.(ev.quota);
        settle(ev.assistant_message);
        titlePending = !!ev.title_pending;
        dismissTurnErrors(v);
        ui.announce('응답 완료');
        break;
      case 'error': {
        finished = true;
        if (ev.quota) guestHooks.quota?.(ev.quota);
        else if (ev.kind === 'quota_exhausted') guestHooks.refreshQuota?.();
        if (ev.kind && RECHECK_KINDS.has(ev.kind)) guestHooks.recheck?.();
        // Guest kinds get the client wording (design 8.2).
        if (ev.kind && shareKindText(ev.kind) && mode.guest) ev.error = shareKindText(ev.kind);
        const tooLong = !!ev.kind && TOO_LONG_KINDS.has(ev.kind);
        turnErr = { text: ev.error, kind: ev.kind || undefined };
        // Toasts get the Korean headline; the owner also sees the server's text.
        const et = streamErrorText(ev.kind, ev.error);
        const toast = (action?: ToastAction) => turnError(v, et.headline, action, mode.owner ? et.detail : undefined);
        if (ev.restored) {
          // The previous answer (or user message) is back on the server and
          // the placeholder is gone; assistant_message is stale.
          restored = true;
          mustReload = true;
          settle(null);
          if (tooLong || !spec.quietRestore) toast(tooLong ? continueAction(spec) : undefined);
        } else {
          // Includes output_too_large: the answer was saved (complete, error
          // "output_too_large") and is shown with a note, not as a failure.
          settle(ev.assistant_message, ev.error);
          if (asst && ev.kind) asst.error_kind = ev.kind;
          if (asst && mode.guest && ev.kind && shareKindText(ev.kind) && asst.status === 'error') asst.error = ev.error;
          // Final save failed (internal / lease_lost): the server's state is unknown.
          if (!ev.assistant_message) mustReload = true;
          if (!asst || tooLong) toast(tooLong ? continueAction(spec) : undefined);
        }
        ui.announce(ev.assistant_message?.error === 'output_too_large' ? '응답 완료' : '응답 오류');
        break;
      }
    }
  };

  let failure: unknown = null;
  try {
    await streamSSE(spec.path, spec.body, ac.signal, onEvent);
  } catch (e) {
    failure = e;
  }
  flush();
  const a = asst as Message | null;
  const stopped = ac.signal.aborted;
  if (a && a.status === 'streaming' && stopped) {
    // Stopped: the server stores "interrupted" with the partial content
    // (reconciled below). A dropped connection keeps "streaming": the
    // server goes on generating.
    a.status = 'interrupted';
  }
  v.lastTurnFailed = restored || a?.status === 'error' || (!gotMessage && !!failure && !stopped);
  v.streaming = false;
  v.abort = null;
  // The stop request answers once the server stored the stopped answer.
  const stopRequest = v.stopRequest;
  v.stopRequest = null;
  if (stopped && stopRequest) await stopRequest.catch(() => undefined);

  if (gotMessage) {
    if (failure instanceof AuthError) return { started: true, titlePending };
    if (!finished) await reconcile(v, stopped ? null : failure);
    else if (mustReload) await refreshWithRetry(v, 0);
    if (stopped) await stopLeftover(v);
    return { started: true, restored, titlePending, error: turnErr };
  }

  // Not confirmed by the server: undo the optimistic state first; a
  // successful refresh below replaces it with the server's anyway.
  spec.undo();
  if (failure instanceof AuthError) return { started: false, titlePending: false };

  // A 5xx without the app's error code came from a proxy (502/504: the
  // backend crashed or timed out), maybe after the server had saved the
  // turn: as uncertain as a network failure, so the server's state decides.
  const ambiguous = failure instanceof ApiError && failure.status >= 500 && !failure.code;
  if (failure instanceof ApiError && !ac.signal.aborted && !ambiguous) {
    if (failure.code === 'rate_limited' || failure.code === 'quota_exhausted') {
      // Guest limits: sending stays blocked (countdown / exhausted quota); no retry offer.
      if (failure.code === 'rate_limited') {
        mode.rateLimitedUntil = Date.now() + (failure.retryAfter || 10) * 1000;
        mode.rateLimitScope = typeof failure.detail?.scope === 'string' ? failure.detail.scope : '';
      }
      else guestHooks.refreshQuota?.();
      // A guest's rate limit is told once, by the composer's countdown.
      if (!(mode.guest && failure.code === 'rate_limited')) turnError(v, failure.message, undefined, requestDetail(failure));
    } else if (mode.guest && mode.terminal) {
      // The link or session ended: the terminal page explains it.
    } else if (failure.code === 'stale' || failure.code === 'busy') {
      turnError(
        v,
        failure.code === 'stale'
          ? '다른 곳에서 대화가 바뀌어 새로 불러왔습니다. 확인 후 다시 보내 주세요.'
          : failure.status === 429
            ? '동시에 생성 중인 응답이 너무 많습니다. 잠시 후 다시 시도해 주세요.'
            : '이 대화는 다른 곳에서 응답을 생성 중입니다. 끝나면 다시 시도해 주세요.',
        undefined,
        requestDetail(failure),
      );
      await v.refresh({ quiet: true });
    } else if (failure.code === 'conversation_too_large' || failure.code === 'context_budget_exceeded') {
      turnError(v, failure.message, continueAction(spec), requestDetail(failure));
    } else if (failure.code === 'attachment_expired') {
      turnError(v, '첨부가 만료되었거나 더 이상 없습니다. 다시 첨부해 주세요.', undefined, requestDetail(failure));
    } else {
      const retryable = failure.status >= 500 || failure.status === 429;
      turnError(v, failure.message, retryable && spec.retry ? { label: '다시 시도', run: spec.retry } : undefined, requestDetail(failure));
    }
    return { started: false, refused: true, titlePending: false, code: failure.code, expiredIds: failure.attachmentIds };
  }

  // A network failure or a stop before the server answered: it may or may
  // not have started the turn (another tab may have changed it too). Give
  // it a moment, then take the server's state as the truth.
  let failToast = 0;
  if (failure && !ac.signal.aborted) {
    failToast = turnError(v, errText(failure), spec.retry ? { label: '다시 시도', run: spec.retry } : undefined, ambiguous ? requestDetail(failure) : undefined);
  }
  const before = new Set(v.messages.map((m) => m.id));
  let fetched = await refreshWithRetry(v);
  if (!fetched) return { started: false, titlePending: false };
  if (stopped) fetched = (await stopLeftover(v)) ?? fetched;
  const started = spec.text !== undefined
    ? fetched.some((m) => !before.has(m.id) && m.role === 'user' && m.content === spec.text)
    : fetched.some((m) => !before.has(m.id) && m.role === 'assistant');
  // It did start (the server's state shows it): the failure and its retry offer are moot.
  if (started && failToast) {
    ui.dismiss(failToast);
    if (v.errorToasts) v.errorToasts = v.errorToasts.filter((id) => id !== failToast);
  }
  return { started, titlePending: false };
}

const OMIT_REASONS: Record<string, string> = {
  unsupported: '이 모델이 지원하지 않는 형식',
  too_large: '이 모델에 보내기에는 너무 큼',
  request_limit: '요청 한도 초과',
  missing: '파일을 찾을 수 없음',
  unavailable: '첨부 저장소를 사용할 수 없음',
};

/** SSE notice: omitted attachments are told right away; the applied effort is kept for a tooltip. */
function onNotice(asst: Message | null, kind: string, detail?: NoticeDetail) {
  if (kind === 'attachments_omitted') {
    const items = detail?.items ?? [];
    const names = items.map((it) => it.filename || '첨부').join(', ');
    const code = items.find((it) => it.reason)?.reason;
    const reason = code ? (OMIT_REASONS[code] ?? code) : '';
    const head = items.length ? `첨부 ${items.length}개를 이 모델에 보내지 못해 생략했습니다: ${names}` : '일부 첨부를 이 모델에 보내지 못해 생략했습니다';
    ui.toast(head + (reason ? ` (${reason})` : ''));
  } else if (kind === 'tools_effective') {
    // effort "" with a requested effort: this model did not apply it at all.
    if (asst && typeof detail?.effort === 'string') {
      asst.effective_effort = detail.effort;
      asst.effective_effort_for = typeof detail.requested_effort === 'string' ? detail.requested_effort : undefined;
    }
    if (asst && (detail?.web_search !== undefined || detail?.web_fetch !== undefined || detail?.code_execution !== undefined || detail?.connectors !== undefined)) {
      asst.effective_tools = { ...asst.effective_tools };
      if (detail?.connectors === false) asst.effective_tools.connectors = false;
      if (typeof detail?.web_search === 'string' || detail?.web_search === false) asst.effective_tools.web_search = detail.web_search;
      if (detail?.web_fetch === false) asst.effective_tools.web_fetch = false;
      if (detail?.code_execution === false) asst.effective_tools.code_execution = false;
    }
  } else if (kind === 'files_failed') {
    const n = typeof detail?.count === 'number' ? detail.count : 1;
    ui.toast(`생성된 파일 ${n}개를 저장하지 못했습니다`);
  } else if (kind === 'pause_limit') {
    ui.toast(
      detail?.reason === 'tool_rounds'
        ? '커넥터 도구를 너무 여러 번 사용해 중단되었습니다'
        : detail?.reason === 'too_large'
        ? '도구 결과가 너무 커서 중단되었습니다'
        : detail?.reason === 'quota'
          ? '남은 사용 한도 때문에 도구 실행을 이어 가지 못했습니다'
          : detail?.reason === 'input_budget'
            ? '도구 결과가 이 링크의 입력 한도를 넘어 중단되었습니다'
            : detail?.reason === 'tool_steps'
              ? '이번 응답에 허용된 도구 사용 횟수를 넘어 중단되었습니다'
              : detail?.reason === 'binary_fetch'
                ? 'PDF 같은 파일은 공유 링크에서 읽을 수 없어 중단되었습니다'
                : '도구 실행이 너무 길어 중단되었습니다',
    );
  } else if (kind === 'quota_capped') {
    ui.toast(quotaCappedText(detail ?? {}));
  } else if (kind === 'tools_limited') {
    ui.toast(toolsLimitedText(detail ?? {}));
  }
}

function continueAction(spec: TurnSpec): ToastAction | undefined {
  return spec.continueInNewChat ? { label: '새 채팅에서 계속', run: spec.continueInNewChat } : undefined;
}

/** After a stream that ended without done/error: let the server catch up, then show its state. */
async function reconcile(v: TurnView, failure: unknown) {
  if (failure) ui.toast('연결이 끊겼습니다. 응답은 서버에서 계속 만들어지며 다시 불러옵니다.');
  await refreshWithRetry(v);
}

/**
 * After the user's stop: a turn the stop request could not reach (it was
 * still starting, or the conversation was being created) may be generating
 * on the server. Stop it too, and show the result. Returns the messages
 * read back, if it stopped something.
 */
async function stopLeftover(v: TurnView): Promise<Message[] | null> {
  const last = v.messages.at(-1);
  if (!v.id || !last || last.role !== 'assistant' || last.status !== 'streaming' || last.id.startsWith('tmp-')) return null;
  try {
    const r = await api.stopTurn(v.id, last.id);
    if (!r.stopped) return null;
  } catch {
    return null;
  }
  return v.refresh({ quiet: true });
}

async function refreshWithRetry(v: TurnView, firstDelay = RECONCILE_DELAYS[0]): Promise<Message[] | null> {
  for (const [i, delay] of RECONCILE_DELAYS.entries()) {
    await sleep(i === 0 ? firstDelay : delay);
    if (ui.authExpired) return null;
    const fetched = await v.refresh({ quiet: true });
    if (fetched) return fetched;
    // Deleted (here, or in another tab, whose page now says so): nothing to recover.
    if (v.notFound) return null;
  }
  if (!ui.authExpired) {
    turnError(v, '서버 상태를 확인하지 못했습니다.', { label: '다시 불러오기', run: () => void v.refresh() });
  }
  return null;
}
