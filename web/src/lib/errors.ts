import { formatCredits } from './share/credits';
import { formatWait, mode, rateLimitCause } from './mode.svelte';

export { rateLimitCause };

/** Text that already reads Korean (server messages written for the UI are kept). */
export const isKorean = (s: string) => /[\uAC00-\uD7A3]/.test(s);

const OFFLINE_TEXT = '오프라인 상태입니다. 네트워크 연결을 확인해 주세요.';
const NETWORK_TEXT = '서버에 연결할 수 없습니다. 네트워크 연결을 확인해 주세요.';

const offline = () => typeof navigator !== 'undefined' && navigator.onLine === false;

/**
 * fetch/XHR failed before any response (offline, DNS, connection reset).
 * The browser's text ("Failed to fetch", "Load failed", …) stays in `raw`.
 */
export class ConnectionError extends Error {
  readonly raw: string;
  constructor(cause?: unknown) {
    super(offline() ? OFFLINE_TEXT : NETWORK_TEXT);
    this.name = 'ConnectionError';
    this.raw = cause instanceof Error ? cause.message : cause == null ? '' : String(cause);
  }
}

/** The browser's text of a failed fetch (TypeError; differs per engine). */
const FETCH_FAILED = /^(failed to fetch|load failed|networkerror when attempting to fetch resource\.?|network ?error|the network connection was lost\.?)$/i;

/** Human-readable text of any thrown value (a raw fetch failure reads as the Korean network text). */
export function errText(e: unknown): string {
  if (e instanceof TypeError && FETCH_FAILED.test(e.message)) return new ConnectionError(e).message;
  return e instanceof Error ? e.message : String(e);
}

/**
 * Secondary line of error toasts: "요청 ID …", and for the owner the
 * server's original text and status when the message was translated.
 */
export function requestDetail(e: unknown): string | undefined {
  const x = e as { requestId?: unknown; raw?: unknown; status?: unknown; message?: unknown } | null;
  const parts: string[] = [];
  const id = x?.requestId;
  if (typeof id === 'string' && id) parts.push(`요청 ID ${id}`);
  // A connection failure's raw text is the browser's ("Failed to fetch"): it adds nothing.
  if (mode.owner && !(e instanceof ConnectionError) && typeof x?.raw === 'string' && x.raw && !(typeof x.message === 'string' && x.message.includes(x.raw))) {
    const st = typeof x.status === 'number' && x.status > 0 && !x.raw.startsWith(String(x.status)) ? `${x.status} ` : '';
    parts.push(st + x.raw);
  }
  return parts.length ? parts.join(' · ') : undefined;
}

// ---- Owner API errors (HTTP) ----

const SERVER_ERROR = '서버 오류가 발생했습니다. 잠시 후 다시 시도해 주세요.';
const SERVER_UNAVAILABLE = '서버에 일시적으로 연결할 수 없습니다. 잠시 후 다시 시도해 주세요.';

/** Bytes as KB/MB (limits in error details). */
function size(n: number): string {
  if (n >= 1 << 20) return `${+(n / (1 << 20)).toFixed(n >= 10 << 20 ? 0 : 1)}MB`;
  if (n >= 1 << 10) return `${Math.round(n / (1 << 10))}KB`;
  return `${n}B`;
}

/** A pixel count in Korean units: 25000000 → "2,500만", 1500000 → "150만". */
function megapixels(n: number): string {
  return n >= 10000 ? `${Math.round(n / 10000).toLocaleString('ko-KR')}만` : n.toLocaleString('ko-KR');
}

/** A Korean lead with the server's specific (English) reason kept in parentheses. */
const withRaw = (lead: string, raw: string) => (raw ? `${lead} (${raw}).` : `${lead}.`);

/**
 * Client wording of an owner API error ('' = keep `raw`): by code, else by
 * HTTP status. Server text that is already Korean is kept; `raw` stays on
 * the error for the detail line.
 */
export function apiErrorText(code: string, status: number, raw: string, detail: Record<string, unknown> = {}): string {
  if (raw && isKorean(raw)) return '';
  switch (code) {
    case 'internal':
      return status === 502 || status === 503 || status === 504 ? SERVER_UNAVAILABLE : SERVER_ERROR;
    case 'not_found':
      return '찾을 수 없습니다. 이미 삭제되었을 수 있습니다.';
    case 'busy':
      if (status === 429 || status === 503) return '서버가 바쁩니다. 잠시 후 다시 시도해 주세요.';
      return /upload/i.test(raw) ? '업로드가 진행 중입니다. 잠시 후 다시 시도해 주세요.' : '이 대화는 다른 곳에서 응답을 생성 중입니다. 끝나면 다시 시도해 주세요.';
    case 'stale':
      return '다른 곳에서 대화가 바뀌었습니다. 새로 불러온 뒤 다시 시도해 주세요.';
    case 'message_too_large':
      return '메시지가 너무 깁니다. 줄여서 다시 보내 주세요.';
    case 'conversation_too_large':
      return '대화가 너무 커져 더 보낼 수 없습니다. 새 대화에서 계속해 주세요.';
    case 'request_too_large':
      return '요청이 너무 큽니다.';
    case 'unsupported_media_type':
      return withRaw('지원하지 않는 형식입니다', raw);
    case 'too_many_attachments':
      return withRaw('한 메시지에 첨부할 수 있는 개수나 용량을 넘었습니다', raw);
    case 'attachment_too_large': {
      const max = Number(detail.max);
      return max > 0 ? `파일이 너무 큽니다 (최대 ${size(max)}).` : '파일이 너무 큽니다.';
    }
    case 'bad_image':
      return withRaw('이미지를 읽을 수 없거나 크기가 너무 큽니다', raw);
    case 'storage_full':
      return '첨부 저장 공간이 가득 찼습니다. 오래된 대화를 지워 주세요.';
    case 'attachments_disabled':
      return '이 서버에서는 첨부를 사용할 수 없습니다.';
    case 'attachment_expired':
      return '첨부가 만료되었거나 더 이상 없습니다. 다시 첨부해 주세요.';
    case 'attachment_needs_code_execution':
      return '이 첨부는 코드 실행을 켜야 사용할 수 있습니다.';
    case 'length_required':
      return '파일 크기를 알 수 없어 올리지 못했습니다.';
    case 'gone':
      return '파일을 찾을 수 없습니다.';
    case 'forbidden':
      return '요청이 거부되었습니다. 페이지를 새로 고친 뒤 다시 시도해 주세요.';
    case 'unauthorized':
      return '세션이 만료되었습니다. 다시 로그인해 주세요.';
    // Specific server text (validation messages; the policy/weights forms show their field errors).
    case 'bad_request':
      return withRaw('요청을 처리할 수 없습니다', raw);
    case 'invalid_policy':
    case 'invalid_weights':
      return '';
  }
  if (code) return '';
  // No code: a proxy or an older server.
  if (status === 502 || status === 503 || status === 504) return SERVER_UNAVAILABLE;
  if (status >= 500) return SERVER_ERROR;
  if (status === 429) return '요청이 너무 많습니다. 잠시 후 다시 시도해 주세요.';
  if (status === 413) return '요청이 너무 큽니다.';
  if (status === 404) return '찾을 수 없습니다. 이미 삭제되었을 수 있습니다.';
  if (status >= 400) return `요청을 처리하지 못했습니다 (HTTP ${status}).`;
  return '';
}

// ---- Answer (SSE) errors ----

export interface StreamErrorText {
  /** Korean headline for the answer's error. */
  headline: string;
  /** The server's original text (owner-only display is the caller's choice). */
  detail?: string;
  /** Running the same request again may help. */
  retry: boolean;
  /** Trying another model may help. */
  otherModel: boolean;
}

/**
 * Kinds whose fix is a fresh conversation (SSE context_too_long / HTTP 413
 * conversation_too_large; guest input budget context_budget_exceeded).
 */
export const TOO_LONG_KINDS = new Set(['context_too_long', 'conversation_too_large', 'context_budget_exceeded']);

type KindText = [headline: string, retry: boolean, otherModel: boolean];

function kindText(kind: string): KindText | null {
  switch (kind) {
    case 'context_too_long':
      return ['대화가 이 모델이 한 번에 읽을 수 있는 길이를 넘었습니다. 새 대화에서 계속하거나 다른 모델을 써 보세요.', false, true];
    case 'auth':
      return ['API 키 또는 권한 문제로 응답하지 못했습니다.', false, true];
    case 'rate_limit':
      return ['모델 사용 한도에 걸렸습니다. 잠시 후 다시 시도하거나 다른 모델을 써 보세요.', true, true];
    case 'overloaded':
      return ['모델이 혼잡합니다. 잠시 후 다시 시도하거나 다른 모델을 써 보세요.', true, true];
    case 'timeout':
    case 'idle':
      return ['모델의 응답이 너무 오래 걸려 중단되었습니다.', true, true];
    case 'provider':
      return ['모델 제공자 쪽 오류로 응답하지 못했습니다.', true, true];
    case 'unsupported':
      return ['이 모델에서 지원하지 않는 기능을 요청했습니다.', false, true];
    case 'attachment':
      return ['첨부를 처리하지 못했습니다.', false, true];
    case 'thinking_only':
      return ['모델이 생각만 하고 답을 내지 못했습니다.', true, true];
    case 'output_limit':
      return ['답을 쓰기 전에 출력 토큰 한도에 닿았습니다. 생각이 길었을 수 있으니 effort를 낮추거나 다른 모델을 써 보세요.', true, true];
    case 'empty':
      return ['모델이 아무 응답도 보내지 않았습니다.', true, true];
    case 'lease_lost':
      return ['응답을 저장하지 못했습니다. 다른 곳에서 대화가 바뀌었을 수 있습니다.', true, false];
    case 'internal':
      return ['서버 오류로 응답을 저장하지 못했습니다.', true, false];
    case 'output_too_large':
      return ['응답이 너무 길어 중간에 잘렸습니다.', false, false];
    case 'conversation_too_large':
      return ['대화가 너무 커져 더 보낼 수 없습니다. 새 대화에서 계속해 주세요.', false, false];
    case 'pause_limit':
      return ['도구 실행 단계가 너무 많아 중단되었습니다.', true, false];
    case 'pause_too_large':
      return ['도구 실행 결과가 너무 커서 이어서 진행하지 못했습니다.', true, false];
    default:
      return null;
  }
}

/** Guest SSE kinds: whether retrying the same request may help. */
const SHARE_KIND_RETRY: Record<string, boolean> = { input_count_failed: true, link_check_failed: true };

/**
 * Korean headline and actions for an answer error (SSE error kind, or the
 * stored message's error_kind). Guest kinds keep their own wording. Old
 * rows without a kind whose error is a kind name ("pause_limit") use it.
 * Unknown kinds: the server's text (generic when empty).
 */
export function streamErrorText(kind: string | undefined, raw: string | undefined): StreamErrorText {
  const text = (raw ?? '').trim();
  const k = kind || (kindText(text) ? text : '');
  const detail = text && text !== k ? text : undefined;
  const share = k ? shareKindText(k) : '';
  if (share) return { headline: share, detail: detail !== share ? detail : undefined, retry: !!SHARE_KIND_RETRY[k], otherModel: false };
  const known = kindText(k);
  // The server's own Korean wording wins (no detail line then).
  if (text && isKorean(text)) return { headline: text, retry: known ? known[1] : true, otherModel: known ? known[2] : false };
  if (known) return { headline: known[0], detail, retry: known[1], otherModel: known[2] };
  return { headline: text || '응답을 생성하지 못했습니다.', retry: true, otherModel: false };
}

// ---- Upload errors ----

/**
 * Short Korean text of an upload failure (a chip): by `detail.reason`, then
 * the code, then the HTTP status. retry only when sending the same file
 * again may work (network, 429/503 busy, other 5xx except a full store).
 */
export function uploadErrorText(err: unknown): { text: string; retry: boolean } {
  const e = err as { status?: unknown; code?: unknown; message?: unknown; raw?: unknown; detail?: unknown } | null;
  if (err instanceof ConnectionError || (err instanceof TypeError && FETCH_FAILED.test(err.message))) {
    return { text: offline() ? '오프라인이라 올리지 못했습니다' : '네트워크 오류로 올리지 못했습니다', retry: true };
  }
  const status = typeof e?.status === 'number' ? e.status : 0;
  if (!status) return { text: errText(err), retry: false };
  const code = typeof e?.code === 'string' ? e.code : '';
  const message = typeof e?.message === 'string' ? e.message : '';
  const detail = e?.detail && typeof e.detail === 'object' ? (e.detail as Record<string, unknown>) : {};
  const max = Number(detail.max);
  // Keep the message when it is Korean on purpose: a share code's wording or the server's own Korean text.
  const raw = typeof e?.raw === 'string' && e.raw ? e.raw : message;
  const kept = shareErrorText(code, detail) || isKorean(raw) ? message : '';
  const transient = status === 429 || (status >= 500 && status !== 507 && code !== 'storage_full' && code !== 'attachments_disabled');
  switch (String(detail.reason ?? '')) {
    case 'text_encoding':
      return { text: 'UTF-8 텍스트가 아닙니다. UTF-8로 저장한 뒤 다시 첨부하세요', retry: false };
    case 'text_binary':
      return { text: '텍스트 파일이 아닙니다', retry: false };
    case 'empty_file':
      return { text: '빈 파일입니다', retry: false };
    case 'type_mismatch':
      return { text: '파일 내용이 형식과 맞지 않습니다', retry: false };
    case 'image_dimensions': {
      // Too long a side, or too many pixels in all (detail.max_pixels): the reply does not say which.
      const pixels = Number(detail.max_pixels);
      const limits = [max > 0 ? `한 변 최대 ${max.toLocaleString('ko-KR')}px` : '', pixels > 0 ? `최대 ${megapixels(pixels)} 화소` : ''].filter(Boolean);
      return { text: limits.length ? `이미지가 너무 큽니다 (${limits.join(', ')})` : '이미지가 너무 큽니다', retry: false };
    }
    case 'bad_image':
      return { text: '이미지를 읽을 수 없습니다', retry: false };
    case 'too_large':
      return { text: max > 0 ? `파일이 너무 큽니다 (최대 ${size(max)})` : '파일이 너무 큽니다', retry: false };
    case 'storage_full':
      return { text: kept || '첨부 저장 공간이 가득 찼습니다', retry: false };
  }
  switch (code) {
    case 'busy':
      return { text: '업로드가 몰려 있습니다. 잠시 후 다시 시도하세요', retry: true };
    case 'attachment_too_large':
      return { text: max > 0 ? `파일이 너무 큽니다 (최대 ${size(max)})` : '파일이 너무 큽니다', retry: false };
    case 'bad_image':
      return { text: '이미지를 읽을 수 없거나 너무 큽니다', retry: false };
    case 'unsupported_media_type':
      return { text: kept || '지원하지 않는 형식이거나 내용이 형식과 맞지 않습니다', retry: false };
  }
  // Share codes and server text written in Korean keep their message.
  if (kept) return { text: kept, retry: transient };
  if (transient) return { text: status >= 500 ? '서버 오류로 올리지 못했습니다' : '요청이 많아 올리지 못했습니다', retry: true };
  // A bare 413 is a proxy's body size limit (nginx client_max_body_size).
  if (status === 413) return { text: '파일이 너무 큽니다', retry: false };
  return { text: '이 파일은 첨부할 수 없습니다', retry: false };
}

// ---- Share links (design 7.5, 7.6, 8.2) ----

/** Korean names of quota metrics (Quota keys). */
export const METRIC_LABEL: Record<string, string> = {
  turns: '대화 턴',
  input_tokens: '입력 토큰',
  output_tokens: '출력 토큰',
  web_searches: '웹 검색',
  web_fetches: '페이지 읽기',
  code_exec_turns: '코드 실행',
  conversations: '대화 수',
  sessions: '사용자(세션) 수',
  attach_bytes: '첨부 용량',
  credits: '크레딧',
};

const SCOPE_LABEL: Record<string, string> = { session: '내 세션', link: '이 링크', ip: '이 네트워크' };

/** "이 링크의 출력 토큰" for a quota_exhausted / exhausted detail. */
export function quotaWhat(detail: { scope?: unknown; metric?: unknown } | Record<string, unknown>): string {
  const scope = SCOPE_LABEL[String(detail.scope ?? '')] ?? '';
  const metric = METRIC_LABEL[String(detail.metric ?? '')] ?? '';
  if (scope && metric) return `${scope}의 ${metric}`;
  return metric || scope || '사용';
}

const STORAGE_SCOPE: Record<string, string> = { link: '이 링크', guests: '공유 전체', global: '서버 전체' };

/**
 * Client wording of the share error codes (HTTP), or '' for other codes
 * (their server message is kept). `retryAfter` in seconds (rate_limited).
 */
export function shareErrorText(code: string, detail: Record<string, unknown> = {}, retryAfter = 0): string {
  switch (code) {
    case 'guest_session_required':
      return '세션이 없거나 만료되었습니다. 처음 받은 링크를 다시 열어 주세요.';
    case 'session_revoked':
      return '링크 소유자가 이 세션을 종료했습니다.';
    case 'link_not_found':
      return '링크를 찾을 수 없습니다.';
    case 'share_unavailable':
      return '공유 기능을 사용할 수 없습니다.';
    case 'share_disabled':
      return '링크 소유자가 공유를 일시 중지했습니다.';
    case 'link_revoked':
      return '사용이 중지된 링크입니다.';
    case 'link_expired':
      return '만료된 링크입니다.';
    case 'quota_exhausted':
      return `${quotaWhat(detail)} 한도를 모두 사용했습니다.`;
    case 'rate_limited':
      return `${rateLimitCause(detail.scope)} ${retryAfter > 0 ? `${formatWait(retryAfter)} 후에` : '잠시 후'} 다시 시도해 주세요.`;
    case 'context_budget_exceeded': {
      const c = Number(detail.max_credits);
      if (detail.max_credits != null && Number.isFinite(c)) return `대화가 길어 이 링크의 응답당 크레딧 한도(${formatCredits(c)} 크레딧)를 넘습니다. 새 대화에서 계속해 주세요.`;
      const n = Number(detail.max_input_tokens);
      return `대화가 길어 이 링크의 입력 한도${Number.isFinite(n) && n > 0 ? `(${n.toLocaleString('ko-KR')} 토큰)` : ''}를 넘습니다. 새 대화에서 계속해 주세요.`;
    }
    case 'forbidden_by_policy':
      return typeof detail.field === 'string' && detail.field ? `이 링크에서 허용되지 않는 설정입니다 (${detail.field}).` : '이 링크에서 허용되지 않는 동작입니다.';
    case 'no_model_available':
      return '지금 사용할 수 있는 모델이 없습니다.';
    case 'storage_full': {
      const s = STORAGE_SCOPE[String(detail.scope ?? '')];
      return s ? `${s}의 첨부 저장 공간이 가득 찼습니다.` : '';
    }
    case 'link_not_active':
      return '활성 상태의 링크만 바꿀 수 있습니다.';
    case 'conflict':
      return '같은 이름의 템플릿이 이미 있습니다.';
    default:
      return '';
  }
}

/** SSE error kinds of guest turns (7.6): the client wording ('' = keep the server's). */
export function shareKindText(kind: string): string {
  switch (kind) {
    case 'quota_exhausted':
      return '남은 사용 한도가 부족해 응답을 시작하지 못했습니다. 사용량은 청구되지 않았습니다.';
    case 'input_count_failed':
      return '입력 크기를 확인하지 못했습니다. 잠시 후 다시 시도해 주세요.';
    case 'context_budget_exceeded':
      return '대화가 길어 이 링크의 입력 한도를 넘습니다. 새 대화에서 계속해 주세요.';
    case 'link_revoked':
      return '링크 사용이 중지되어 응답이 중단되었습니다.';
    case 'link_check_failed':
      return '링크 상태를 확인하지 못해 응답이 중단되었습니다.';
    default:
      return '';
  }
}

const TOOL_LABEL: Record<string, string> = { web_search: '웹 검색', web_fetch: '페이지 읽기', code_execution: '코드 실행' };
const LIMIT_REASON: Record<string, string> = { quota: '남은 한도 부족', policy: '링크 정책', provider: '이 모델에서 제한' };

/** Toast text of the SSE notice tools_limited (7.6). */
export function toolsLimitedText(detail: Record<string, unknown>): string {
  const tools = Array.isArray(detail.disabled) ? detail.disabled.map((t) => TOOL_LABEL[String(t)] ?? String(t)) : [];
  const reason = LIMIT_REASON[String(detail.reason ?? '')];
  const head = tools.length ? `이번 응답에서는 ${tools.join(', ')}을(를) 쓸 수 없습니다` : '이번 응답에서는 일부 도구 사용이 제한됩니다';
  return head + (reason ? ` (${reason})` : '');
}

/** Toast text of the SSE notice quota_capped (7.6). */
export function quotaCappedText(detail: Record<string, unknown>): string {
  const n = Number(detail.max_output_tokens);
  return Number.isFinite(n) && n > 0
    ? `남은 한도 때문에 이번 응답은 최대 ${n.toLocaleString('ko-KR')} 토큰까지 생성됩니다`
    : '남은 한도 때문에 이번 응답의 길이가 제한됩니다';
}
