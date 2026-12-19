import { createSSEParser } from './sse';
import { ui } from './state/ui.svelte';
import { guestHooks, mode, TERMINAL_CODES } from './mode.svelte';
import { apiErrorText, ConnectionError, shareErrorText } from './errors';
import type { Quota } from './share/types';
import type {
  AttachmentMeta,
  Conversation,
  ConversationDetail,
  ConversationPage,
  ConversationSettings,
  Message,
  ModelsResponse,
  Part,
} from './types';

/** Error codes of JSON error bodies ({"error", "code"}). */
export type ErrorCode =
  | 'bad_request'
  | 'not_found'
  | 'busy'
  | 'stale'
  | 'conversation_too_large'
  | 'message_too_large'
  | 'unsupported_media_type'
  | 'internal'
  | 'request_too_large'
  | 'unauthorized'
  | 'forbidden'
  | 'attachment_expired'
  | 'attachment_needs_code_execution'
  | 'too_many_attachments'
  | 'attachment_too_large'
  | 'bad_image'
  | 'storage_full'
  | 'attachments_disabled'
  | 'length_required'
  | 'gone'
  // Share links (design 7.5)
  | 'guest_session_required'
  | 'session_revoked'
  | 'link_not_found'
  | 'share_unavailable'
  | 'share_disabled'
  | 'link_revoked'
  | 'link_expired'
  | 'quota_exhausted'
  | 'rate_limited'
  | 'context_budget_exceeded'
  | 'forbidden_by_policy'
  | 'no_model_available'
  | 'invalid_policy'
  | 'invalid_weights'
  | 'link_not_active'
  | 'conflict'
  // Connectors
  | 'connector_auth_required'
  | 'connector_failed'
  | 'connector_no_key'
  | '';

// ---- API base (design 8.1): '/api' for the owner, '/api/guest/{lid}' for a guest ----

let apiBase = '/api';

/** Sets the base of the chat API paths (the guest app calls it once). */
export function setApiBase(base: string) {
  apiBase = base.replace(/\/+$/, '');
}

/** The full path of a chat API endpoint (`p` starts with '/'). */
export function apiPath(p: string): string {
  return apiBase + p;
}

export class ApiError extends Error {
  /** The server's original message (`message` may be the client's Korean wording). */
  raw: string;
  constructor(
    public status: number,
    message: string,
    public code: ErrorCode = '',
    /** X-Request-Id of the response (for debugging). */
    public requestId = '',
    /** Extra fields of the JSON error body (e.g. attachment_ids for attachment_expired). */
    public details: Record<string, unknown> = {},
  ) {
    super(message);
    this.raw = message;
  }

  /** Ids the server reported as gone (409 attachment_expired); [] when not given. */
  get attachmentIds(): string[] {
    const ids = this.details.attachment_ids;
    return Array.isArray(ids) ? ids.filter((x): x is string => typeof x === 'string') : [];
  }

  /** The `detail` object of the error body (share links, 7.5); {} when absent. */
  get detail(): Record<string, unknown> {
    const d = this.details.detail;
    return d && typeof d === 'object' && !Array.isArray(d) ? (d as Record<string, unknown>) : {};
  }

  /** Seconds to wait (429 rate_limited: detail.retry_after or the Retry-After header); 0 when unknown. */
  get retryAfter(): number {
    const v = Number(this.detail.retry_after ?? this.details.retry_after_header);
    return Number.isFinite(v) && v > 0 ? Math.ceil(v) : 0;
  }
}

/** The fields of a JSON error body besides error/code. */
function extraFields(data: unknown): Record<string, unknown> {
  if (!data || typeof data !== 'object' || Array.isArray(data)) return {};
  const { error: _e, code: _c, ...rest } = data as Record<string, unknown>;
  return rest;
}

/**
 * The OAuth proxy no longer lets requests through (its session expired):
 * requests are redirected to the login page or answered with its HTML.
 * Sets ui.authExpired, which shows the re-login banner.
 */
export class AuthError extends Error {
  constructor() {
    super('세션이 만료되었습니다');
  }
}

function authExpired(): AuthError {
  ui.authExpired = true;
  return new AuthError();
}

const isJSON = (res: Response) => /^application\/(?:[\w.+-]+\+)?json\b/i.test(res.headers.get('content-type') ?? '');

/**
 * Detects a response that did not come from the app: a redirect (manual
 * mode turns it into an opaque response), or a 401/403 from the proxy
 * (the app's own errors are JSON). Returns an AuthError or null.
 */
function checkAuth(res: Response): AuthError | null {
  if (res.type === 'opaqueredirect' || (res.status === 0 && res.type !== 'basic')) return notTheApp();
  if ((res.status === 401 || res.status === 403) && !isJSON(res)) return notTheApp();
  return null;
}

/**
 * A response that did not come from the app. In the owner app it means the
 * proxy session expired. A guest page never falls back to the owner login
 * (design 1.2): the share route is not served, so the link is unusable here.
 */
function notTheApp(): AuthError {
  if (!mode.guest) return authExpired();
  guestHooks.terminal?.('share_unavailable', {});
  return new AuthError();
}

/** fetch() that rejects with ConnectionError (Korean text) when no response arrived; aborts stay AbortError. */
async function send(path: string, init: RequestInit): Promise<Response> {
  try {
    return await fetch(path, init);
  } catch (e) {
    if (init.signal?.aborted || (e instanceof DOMException && e.name === 'AbortError')) throw e;
    throw new ConnectionError(e);
  }
}

async function request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  // Mutating requests always carry Content-Type: application/json (the
  // server's CSRF guard rejects anything else with 415).
  const res = await send(path, {
    method,
    headers: method !== 'GET' ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
    signal,
    redirect: 'manual',
    cache: 'no-store',
  });
  const auth = checkAuth(res);
  if (auth) throw auth;
  if (!res.ok) throw await errorOrAuth(res);
  if (res.status === 204) return undefined as T;
  // A 200 that isn't JSON is the proxy's login page (or the SPA fallback).
  if (!isJSON(res)) throw notTheApp();
  return (await res.json()) as T;
}

/** The app's own 401 (no identity header) also means the proxy session is gone. */
async function errorOrAuth(res: Response): Promise<ApiError | AuthError> {
  const err = await toError(res);
  return checkError(err);
}

/**
 * Owner: the app's 401 means the proxy session is gone. Guest: a terminal
 * code (link expired, revoked, session gone, ...) switches the page to the
 * terminal screen; the error is still returned so the caller stops.
 */
export function checkError(err: ApiError): ApiError | AuthError {
  if (mode.guest) {
    if (TERMINAL_CODES.has(err.code)) guestHooks.terminal?.(err.code, err.detail);
    return err;
  }
  return err.status === 401 && err.code === 'unauthorized' ? authExpired() : err;
}

export async function toError(res: Response): Promise<ApiError> {
  let msg = `${res.status} ${res.statusText}`.trim();
  let code: ErrorCode = '';
  let details: Record<string, unknown> = {};
  try {
    const data = await res.json();
    if (data && typeof data.error === 'string') msg = data.error;
    if (data && typeof data.code === 'string') code = data.code as ErrorCode;
    details = extraFields(data);
  } catch {
    /* not JSON */
  }
  // Older servers send no code: infer the ones the client acts on.
  if (!code && res.status === 409) code = 'busy';
  if (!code && res.status === 404) code = 'not_found';
  const retry = res.headers.get('Retry-After');
  if (retry) details.retry_after_header = retry;
  return localize(new ApiError(res.status, msg, code, res.headers.get('X-Request-Id') ?? '', details));
}

/**
 * Gives the error the client's Korean wording: share codes (design 8.2,
 * with details like the retry time), then owner codes and bare HTTP
 * statuses. The server's text stays in `raw`.
 */
function localize(err: ApiError): ApiError {
  const mapped = shareErrorText(err.code, err.detail, err.retryAfter) || apiErrorText(err.code, err.status, err.raw, err.detail);
  if (mapped) err.message = mapped;
  return err;
}

export interface ConversationInput {
  title?: string;
  provider?: string;
  model?: string;
  system_prompt?: string;
  /** Partial; the server merges the keys (PATCH). */
  settings?: ConversationSettings;
}

/** Accepts both the paged shape and the old flat one ({...conversation, messages}). */
function normalizeDetail(raw: unknown): ConversationDetail {
  const r = raw as Partial<ConversationDetail> & Conversation & { messages?: Message[] };
  if (r && typeof r === 'object' && r.conversation && typeof r.conversation === 'object') {
    return { conversation: r.conversation, messages: r.messages ?? [], has_more_before: !!r.has_more_before };
  }
  const { messages = [], ...conversation } = r;
  return { conversation: conversation as Conversation, messages, has_more_before: false };
}

export const api = {
  models: () => request<ModelsResponse>('GET', apiPath('/models')),
  listConversations: (opts: { limit?: number; cursor?: string } = {}) => {
    const q = new URLSearchParams();
    if (opts.limit) q.set('limit', String(opts.limit));
    if (opts.cursor) q.set('cursor', opts.cursor);
    const qs = q.toString();
    return request<ConversationPage>('GET', apiPath('/conversations') + (qs ? '?' + qs : ''));
  },
  createConversation: (input: ConversationInput) => request<Conversation>('POST', apiPath('/conversations'), input),
  /** The latest page of messages, or the page before `before` (a message id). */
  getConversation: async (id: string, opts: { limit?: number; before?: string; signal?: AbortSignal } = {}) => {
    const q = new URLSearchParams();
    if (opts.limit) q.set('limit', String(opts.limit));
    if (opts.before) q.set('before', opts.before);
    const qs = q.toString();
    const raw = await request<unknown>('GET', apiPath(`/conversations/${id}`) + (qs ? '?' + qs : ''), undefined, opts.signal);
    return normalizeDetail(raw);
  },
  updateConversation: (id: string, input: ConversationInput) =>
    request<Conversation>('PATCH', apiPath(`/conversations/${id}`), input),
  deleteConversation: (id: string) => request<void>('DELETE', apiPath(`/conversations/${id}`)),
  /**
   * Stops the answer being generated (a disconnect does not: the server
   * keeps generating). `messageId`: only that answer, never a newer turn.
   * `stopped: false`: nothing (matching) was running here.
   */
  stopTurn: (id: string, messageId?: string) =>
    request<{ stopped: boolean }>('POST', apiPath(`/conversations/${id}/stop`), messageId ? { message_id: messageId } : {}),
};

/** A JSON request to any path (the share APIs use it; same CSRF headers and error handling). */
export function requestJSON<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  return request<T>(method, path, body, signal);
}

// ---- SSE over fetch (EventSource cannot POST) ----

/** SSE `error` event kinds (C5). */
export type ErrorKind =
  | 'context_too_long'
  | 'auth'
  | 'rate_limit'
  | 'overloaded'
  | 'provider'
  | 'conversation_too_large'
  | 'lease_lost'
  | 'timeout'
  | 'output_too_large'
  | 'pause_limit'
  | 'pause_too_large'
  | 'internal'
  | 'thinking_only'
  | 'empty'
  | 'output_limit'
  // Guest turns (design 7.6)
  | 'quota_exhausted'
  | 'input_count_failed'
  | 'context_budget_exceeded'
  | 'link_revoked'
  | 'link_check_failed';

export type StreamEvent =
  | { type: 'message'; conversation: Conversation; user_message: Message | null; assistant_message: Message; build?: string }
  /** Text increment; `i` is the text part's index (absent from older servers). */
  | { type: 'delta'; text: string; i?: number }
  | { type: 'part_start'; i: number; part: { type: Part['type'] } & Record<string, unknown> }
  | { type: 'part_delta'; i: number; text: string }
  /** A whole part (also a part that arrives only as part_end: insert). */
  | { type: 'part_end'; i: number; part: Part }
  | {
      type: 'notice';
      kind: 'attachments_omitted' | 'tools_effective' | 'pause_limit' | 'files_failed' | 'quota_capped' | 'tools_limited' | string;
      detail?: NoticeDetail;
    }
  /** A generated file of part i was stored (also listed by that part / a file part). */
  | { type: 'file'; i: number; attachment: AttachmentMeta }
  | { type: 'usage'; input_tokens: number; output_tokens: number }
  /** quota: guest turns (7.6). */
  | { type: 'done'; assistant_message: Message; title_pending?: boolean; quota?: Quota }
  | {
      type: 'error';
      error: string;
      kind?: ErrorKind;
      assistant_message: Message | null;
      /** A failed regenerate/edit: the server restored the previous state; reload it. */
      restored?: boolean;
      quota?: Quota;
    };

/** Body fields shared by send, regenerate and edit (C2). */
export interface TurnBody {
  provider?: string;
  model?: string;
  expected_last_message_id?: string;
  content?: string;
  message_id?: string;
  attachment_ids?: string[];
  /** The conversation settings to use (merged into the conversation with the turn). */
  settings?: ConversationSettings;
}

export interface NoticeDetail {
  items?: { id?: string; filename?: string; reason?: string }[];
  effort?: string;
  requested_effort?: string;
  [key: string]: unknown;
}

/**
 * Uploads one file as a raw body (POST /api/attachments) with progress.
 * Rejects with ApiError (JSON errors), AuthError (proxy intercepted the
 * request) or a DOMException 'AbortError' when `signal` aborts.
 */
export function uploadAttachment(
  file: Blob,
  name: string,
  opts: {
    /** The resolved upload type (sent as Content-Type; the blob's own type may be empty, image/jpg, …). */
    mime?: string;
    conversationId?: string;
    onProgress?: (loaded: number, total: number) => void;
    signal?: AbortSignal;
  } = {},
): Promise<AttachmentMeta> {
  return new Promise((resolve, reject) => {
    const q = new URLSearchParams({ name });
    if (opts.conversationId) q.set('conversation_id', opts.conversationId);
    const xhr = new XMLHttpRequest();
    const path = apiPath('/attachments');
    xhr.open('POST', path + '?' + q.toString());
    xhr.setRequestHeader('Content-Type', opts.mime || file.type || 'application/octet-stream');
    xhr.setRequestHeader('X-AI-Chat-Upload', '1');
    xhr.responseType = 'text';
    const abort = () => xhr.abort();
    opts.signal?.addEventListener('abort', abort, { once: true });
    const done = () => opts.signal?.removeEventListener('abort', abort);
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) opts.onProgress?.(e.loaded, e.total);
    };
    xhr.onabort = () => {
      done();
      reject(new DOMException('upload aborted', 'AbortError'));
    };
    xhr.onerror = () => {
      done();
      reject(new ConnectionError('upload failed'));
    };
    xhr.onload = () => {
      done();
      const ct = xhr.getResponseHeader('content-type') ?? '';
      const json = /^application\/(?:[\w.+-]+\+)?json\b/i.test(ct);
      // A redirect to the login page ends as its HTML (XHR follows redirects).
      if (xhr.responseURL && new URL(xhr.responseURL, location.href).pathname !== path) return reject(notTheApp());
      if ((xhr.status === 401 || xhr.status === 403) && !json) return reject(notTheApp());
      let data: Record<string, unknown> | null = null;
      try {
        data = json ? (JSON.parse(xhr.responseText) as Record<string, unknown>) : null;
      } catch {
        data = null;
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        if (!data) return reject(notTheApp());
        return resolve(data as unknown as AttachmentMeta);
      }
      const msg = data && typeof data.error === 'string' ? data.error : `${xhr.status} ${xhr.statusText}`.trim();
      const code = (data && typeof data.code === 'string' ? data.code : '') as ErrorCode;
      const details = extraFields(data);
      const retry = xhr.getResponseHeader('Retry-After');
      if (retry) details.retry_after_header = retry;
      reject(checkError(localize(new ApiError(xhr.status, msg, code, xhr.getResponseHeader('X-Request-Id') ?? '', details))));
    };
    xhr.send(file);
  });
}

/** URL of a stored attachment (inline for raster images; `download` forces a download). */
export const attachmentURL = (id: string, download = false) => apiPath(`/attachments/${id}`) + (download ? '?download=1' : '');

/** The Gemini Search Suggestions document of a message (own CSP; shown in a sandboxed iframe). */
export const searchSuggestionURL = (messageId: string) => apiPath(`/messages/${encodeURIComponent(messageId)}/search-suggestion`);

/**
 * POSTs to an SSE endpoint and invokes onEvent for each event. Resolves when
 * the stream ends (normally or via abort). Rejects with ApiError for non-2xx
 * responses and AuthError when the proxy intercepted the request. An abort
 * resolves silently.
 */
export async function streamSSE(
  path: string,
  body: unknown,
  signal: AbortSignal,
  onEvent: (ev: StreamEvent) => void,
): Promise<void> {
  let res: Response;
  try {
    res = await send(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
      body: JSON.stringify(body ?? {}),
      signal,
      redirect: 'manual',
      cache: 'no-store',
    });
  } catch (e) {
    if (signal.aborted) return;
    throw e;
  }
  const auth = checkAuth(res);
  if (auth) throw auth;
  if (!res.ok) throw await errorOrAuth(res);
  if (!/^text\/event-stream\b/i.test(res.headers.get('content-type') ?? '') || !res.body) throw notTheApp();

  const parser = createSSEParser((ev) => onEvent(ev as unknown as StreamEvent));
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      parser.push(decoder.decode(value, { stream: true }));
    }
    parser.push(decoder.decode());
    parser.end();
  } catch (e) {
    if (signal.aborted) return;
    throw e instanceof TypeError ? new ConnectionError(e) : e;
  } finally {
    reader.releaseLock();
  }
}
