// The share policy model on the client (design 2.1, 2.2): defaults, the
// numeric field table (drives the form and the checks), local validation
// that mirrors the server's (the server's /policy/validate stays the
// authority), and expiry presets.
import { sixDecimals } from './credits';
import type { AttachmentKind, ModelRef, Policy, PolicyIssue } from './types';
import type { Effort } from '../types';

/** The 2.1 example values: the form's defaults when the server's /defaults is unavailable. */
export function defaultPolicy(model: ModelRef = { provider: '', model: '' }): Policy {
  const allowed = model.provider && model.model ? [{ ...model }] : [];
  return {
    v: 1,
    limits: {
      link: {
        turns: 200,
        input_tokens: 2_000_000,
        output_tokens: 300_000,
        web_searches: 50,
        web_fetches: 30,
        code_exec_turns: 30,
        sessions: 20,
        attach_bytes: 104_857_600,
        credits: null,
      },
      session: { turns: 40, input_tokens: 400_000, output_tokens: 60_000, web_searches: 15, web_fetches: 10, code_exec_turns: 10, conversations: 10, credits: null },
      turn: {
        max_output_tokens: 4096,
        max_input_tokens: 100_000,
        max_message_chars: 20_000,
        max_web_searches: 3,
        max_web_fetches: 2,
        max_continuations: 3,
        max_credits: null,
      },
      rate: { session_turns_per_minute: 4, session_turns_per_hour: 40, link_turns_per_minute: 20 },
      concurrency: { session_streams: 1, link_streams: 2 },
    },
    models: { allowed, default: { ...model }, guest_can_choose: true },
    features: {
      attachments: true,
      attachment_types: ['image', 'pdf', 'text', 'office'],
      max_attachments_per_message: 5,
      web_search: true,
      web_fetch: true,
      code_execution: true,
      show_thinking: true,
      max_effort: 'high',
      fast: false,
      regenerate: true,
      edit: true,
      delete_conversations: true,
    },
    system_prompt: '',
    welcome: '',
  };
}

export const clonePolicy = (p: Policy): Policy => JSON.parse(JSON.stringify(p)) as Policy;

export type Unit = 'count' | 'tokens' | 'chars' | 'mb' | 'credits';

export interface NumField {
  /** Path in the policy ("limits.link.turns"). */
  path: string;
  label: string;
  min: number;
  max: number;
  /** null allowed (= no limit at this scope). */
  nullable?: boolean;
  unit: Unit;
  hint?: string;
}

const MiB = 1 << 20;

export const LINK_FIELDS: NumField[] = [
  { path: 'limits.link.turns', label: '대화 턴', min: 1, max: 1e6, unit: 'count', hint: '보낸 시도 수(응답 실패 포함)' },
  { path: 'limits.link.input_tokens', label: '입력 토큰', min: 1, max: 1e10, unit: 'tokens' },
  { path: 'limits.link.output_tokens', label: '출력 토큰', min: 1, max: 1e9, unit: 'tokens' },
  { path: 'limits.link.web_searches', label: '웹 검색', min: 0, max: 1e6, unit: 'count', hint: '0이면 검색 불가' },
  { path: 'limits.link.web_fetches', label: '페이지 읽기', min: 0, max: 1e6, unit: 'count' },
  { path: 'limits.link.code_exec_turns', label: '코드 실행 턴', min: 0, max: 1e6, unit: 'count' },
  { path: 'limits.link.sessions', label: '사용자(세션) 수', min: 1, max: 1e5, unit: 'count' },
  { path: 'limits.link.attach_bytes', label: '첨부 용량', min: 0, max: 1 << 30, unit: 'mb', hint: '0이면 첨부 불가' },
  { path: 'limits.link.credits', label: '크레딧', min: 0.000001, max: 1e6, nullable: true, unit: 'credits', hint: '선택. 1 크레딧 ≈ $1 기준의 상대값' },
];

export const SESSION_FIELDS: NumField[] = [
  { path: 'limits.session.turns', label: '대화 턴', min: 1, max: 1e6, nullable: true, unit: 'count' },
  { path: 'limits.session.input_tokens', label: '입력 토큰', min: 1, max: 1e10, nullable: true, unit: 'tokens' },
  { path: 'limits.session.output_tokens', label: '출력 토큰', min: 1, max: 1e9, nullable: true, unit: 'tokens' },
  { path: 'limits.session.web_searches', label: '웹 검색', min: 0, max: 1e6, nullable: true, unit: 'count' },
  { path: 'limits.session.web_fetches', label: '페이지 읽기', min: 0, max: 1e6, nullable: true, unit: 'count' },
  { path: 'limits.session.code_exec_turns', label: '코드 실행 턴', min: 0, max: 1e6, nullable: true, unit: 'count' },
  { path: 'limits.session.conversations', label: '만들 수 있는 대화', min: 1, max: 1e5, nullable: true, unit: 'count' },
  { path: 'limits.session.credits', label: '크레딧', min: 0.000001, max: 1e6, nullable: true, unit: 'credits' },
];

export const TURN_FIELDS: NumField[] = [
  { path: 'limits.turn.max_output_tokens', label: '응답 최대 출력 토큰', min: 256, max: 64000, unit: 'tokens', hint: '모델 한도로 다시 줄어듭니다' },
  { path: 'limits.turn.max_input_tokens', label: '요청 최대 입력 토큰', min: 1000, max: 1e6, unit: 'tokens' },
  { path: 'limits.turn.max_message_chars', label: '메시지 최대 글자 수', min: 1, max: 200000, unit: 'chars' },
  { path: 'limits.turn.max_web_searches', label: '응답당 웹 검색', min: 0, max: 100, unit: 'count' },
  { path: 'limits.turn.max_web_fetches', label: '응답당 페이지 읽기', min: 0, max: 100, unit: 'count' },
  { path: 'limits.turn.max_continuations', label: '응답당 도구 연속 실행 횟수', min: 0, max: 100, unit: 'count', hint: '도구를 오래 쓰다 멈춘 답을 이어 가는 최대 횟수입니다' },
  { path: 'limits.turn.max_credits', label: '응답당 최대 크레딧', min: 0.000001, max: 1e4, nullable: true, unit: 'credits', hint: '남은 크레딧과 함께 출력·도구를 줄입니다' },
];

export const RATE_FIELDS: NumField[] = [
  { path: 'limits.rate.session_turns_per_minute', label: '세션 분당 턴', min: 1, max: 1e4, nullable: true, unit: 'count' },
  { path: 'limits.rate.session_turns_per_hour', label: '세션 시간당 턴', min: 1, max: 1e5, nullable: true, unit: 'count' },
  { path: 'limits.rate.link_turns_per_minute', label: '링크 분당 턴', min: 1, max: 1e4, nullable: true, unit: 'count' },
];

export const CONCURRENCY_FIELDS: NumField[] = [
  { path: 'limits.concurrency.session_streams', label: '세션 동시 생성', min: 1, max: 16, unit: 'count', hint: '서버 상한으로 다시 검사합니다' },
  { path: 'limits.concurrency.link_streams', label: '링크 동시 생성', min: 1, max: 16, unit: 'count' },
];

export const ATTACHMENTS_PER_MESSAGE: NumField = {
  path: 'features.max_attachments_per_message',
  label: '메시지당 첨부 수',
  min: 1,
  max: 20,
  unit: 'count',
};

export const ALL_NUM_FIELDS = [...LINK_FIELDS, ...SESSION_FIELDS, ...TURN_FIELDS, ...RATE_FIELDS, ...CONCURRENCY_FIELDS];

export const ATTACHMENT_KINDS: { kind: AttachmentKind; label: string }[] = [
  { kind: 'image', label: '이미지' },
  { kind: 'pdf', label: 'PDF' },
  { kind: 'text', label: '텍스트·코드' },
  { kind: 'office', label: '오피스 파일' },
];

export const EFFORTS: { value: Effort; label: string }[] = [
  { value: '', label: '모델 기본값만' },
  { value: 'low', label: 'Low까지' },
  { value: 'medium', label: 'Medium까지' },
  { value: 'high', label: 'High까지' },
  { value: 'max', label: 'Max까지' },
];

export const SYSTEM_PROMPT_MAX = 100_000;
export const WELCOME_MAX = 2000;
export const MAX_ALLOWED_MODELS = 20;

/** Reads a dotted path of the policy. */
export function getPath(p: Policy, path: string): unknown {
  let cur: unknown = p;
  for (const k of path.split('.')) {
    if (cur === null || typeof cur !== 'object') return undefined;
    cur = (cur as Record<string, unknown>)[k];
  }
  return cur;
}

/** Writes a dotted path of the policy (in place). */
export function setPath(p: Policy, path: string, value: unknown) {
  const keys = path.split('.');
  let cur = p as unknown as Record<string, unknown>;
  for (const k of keys.slice(0, -1)) cur = cur[k] as Record<string, unknown>;
  cur[keys.at(-1)!] = value;
}

/** Display value of a field (MB for attach_bytes). */
export function toDisplay(f: NumField, v: number | null): number | null {
  if (v === null) return null;
  return f.unit === 'mb' ? Math.round((v / MiB) * 100) / 100 : v;
}

/** Stored value from a display value (bytes for attach_bytes; NaN stays NaN for validation). */
export function fromDisplay(f: NumField, v: number | null): number | null {
  if (v === null) return null;
  return f.unit === 'mb' ? Math.round(v * MiB) : v;
}

const fmt = (n: number) => n.toLocaleString('ko-KR', { maximumFractionDigits: 6 });

function checkNumber(f: NumField, v: unknown, out: PolicyIssue[]) {
  if (v === null || v === undefined) {
    if (!f.nullable) out.push({ path: f.path, message: '값을 입력하세요 (필수)' });
    return;
  }
  if (typeof v !== 'number' || !Number.isFinite(v)) return void out.push({ path: f.path, message: '숫자를 입력하세요' });
  if (f.unit === 'credits') {
    if (!sixDecimals(v)) return void out.push({ path: f.path, message: '소수점 아래 6자리까지 입력할 수 있습니다' });
  } else if (!Number.isInteger(v)) return void out.push({ path: f.path, message: '정수를 입력하세요' });
  if (v < f.min || v > f.max) {
    const lo = toDisplay(f, f.min)!;
    const hi = toDisplay(f, f.max)!;
    out.push({ path: f.path, message: `${fmt(lo)}–${fmt(hi)}${f.unit === 'mb' ? 'MB' : ''} 사이여야 합니다` });
  }
}

export interface Validation {
  errors: PolicyIssue[];
  warnings: string[];
}

/**
 * Local checks of 2.2 (ranges, required finite link limits, cross-field
 * rules). `maxAttachments`: the server's per-message cap when known.
 */
export function validatePolicy(p: Policy, opts: { maxAttachments?: number } = {}): Validation {
  const errors: PolicyIssue[] = [];
  const warnings: string[] = [];
  for (const f of ALL_NUM_FIELDS) checkNumber(f, getPath(p, f.path), errors);
  checkNumber({ ...ATTACHMENTS_PER_MESSAGE, max: opts.maxAttachments || ATTACHMENTS_PER_MESSAGE.max }, p.features.max_attachments_per_message, errors);

  const allowed = p.models.allowed;
  if (allowed.length === 0) errors.push({ path: 'models.allowed', message: '허용 모델을 하나 이상 고르세요' });
  if (allowed.some((m) => m.provider === 'openai')) errors.push({ path: 'models.allowed', message: 'OpenAI는 소유자만 사용할 수 있습니다' });
  if (allowed.length > MAX_ALLOWED_MODELS) errors.push({ path: 'models.allowed', message: `허용 모델은 ${MAX_ALLOWED_MODELS}개까지입니다` });
  if (allowed.length && !allowed.some((m) => m.provider === p.models.default.provider && m.model === p.models.default.model)) {
    errors.push({ path: 'models.default', message: '기본 모델은 허용 모델 중 하나여야 합니다' });
  }
  if (p.features.attachment_types.includes('office') && !p.features.code_execution) {
    errors.push({ path: 'features.attachment_types', message: '오피스 파일 첨부에는 코드 실행이 필요합니다' });
  }
  if (p.features.web_fetch && !p.features.web_search) {
    errors.push({ path: 'features.web_fetch', message: '페이지 읽기는 웹 검색을 켜야 쓸 수 있습니다' });
  }
  if (p.features.attachments && p.features.attachment_types.length === 0) {
    errors.push({ path: 'features.attachment_types', message: '첨부 형식을 하나 이상 고르거나 첨부를 끄세요' });
  }
  if (p.system_prompt.length > SYSTEM_PROMPT_MAX) errors.push({ path: 'system_prompt', message: `${fmt(SYSTEM_PROMPT_MAX)}자까지 입력할 수 있습니다` });
  if (p.welcome.length > WELCOME_MAX) errors.push({ path: 'welcome', message: `${fmt(WELCOME_MAX)}자까지 입력할 수 있습니다` });

  // Warnings (2.2): a session limit above the link's never binds.
  for (const f of SESSION_FIELDS) {
    const key = f.path.split('.').pop()!;
    const s = getPath(p, f.path);
    const l = (p.limits.link as Record<string, number>)[key];
    if (typeof s === 'number' && typeof l === 'number' && s > l) warnings.push(`세션 ${f.label} 한도(${fmt(s)})가 링크 한도(${fmt(l)})보다 큽니다`);
  }
  if (p.features.attachments && p.limits.link.attach_bytes === 0) warnings.push('첨부를 켰지만 링크 첨부 용량이 0이라 첨부할 수 없습니다');
  if (p.features.web_search && p.limits.link.web_searches === 0) warnings.push('웹 검색을 켰지만 링크 웹 검색 한도가 0입니다');
  return { errors, warnings };
}

/** Issues of one path (and its children, e.g. "models.allowed.0"). */
export function issuesAt(issues: PolicyIssue[], path: string): PolicyIssue[] {
  return issues.filter((i) => i.path === path || i.path.startsWith(path + '.'));
}

/** Issues whose path no form field shows (listed in the summary). */
export function unplacedIssues(issues: PolicyIssue[], known: string[]): PolicyIssue[] {
  return issues.filter((i) => !known.some((k) => i.path === k || i.path.startsWith(k + '.')));
}

/** Every path the form shows a field for. */
export const FORM_PATHS = [
  ...ALL_NUM_FIELDS.map((f) => f.path),
  ATTACHMENTS_PER_MESSAGE.path,
  'models.allowed',
  'models.default',
  'models.guest_can_choose',
  'features',
  'system_prompt',
  'welcome',
];

// ---- Expiry (links: expires_at; templates: default_duration_seconds) ----

export type ExpiryPreset = 'none' | '1h' | '24h' | '7d' | '30d' | 'custom';

export const EXPIRY_PRESETS: { value: ExpiryPreset; label: string; seconds: number | null }[] = [
  { value: 'none', label: '만료 없음', seconds: null },
  { value: '1h', label: '1시간', seconds: 3600 },
  { value: '24h', label: '24시간', seconds: 86400 },
  { value: '7d', label: '7일', seconds: 7 * 86400 },
  { value: '30d', label: '30일', seconds: 30 * 86400 },
  { value: 'custom', label: '직접 입력', seconds: null },
];

/** The preset matching a duration in seconds ('custom' when none does). */
export function presetOf(seconds: number | null): ExpiryPreset {
  if (seconds === null) return 'none';
  return EXPIRY_PRESETS.find((p) => p.seconds === seconds)?.value ?? 'custom';
}

/** `expires_at` for a preset (custom: the local datetime-local value). Throws on an invalid/past custom value. */
export function expiresAtFor(preset: ExpiryPreset, customLocal: string, now = Date.now()): string | null {
  if (preset === 'none') return null;
  if (preset === 'custom') {
    const t = Date.parse(customLocal);
    if (!customLocal || Number.isNaN(t)) throw new Error('만료 시각을 입력하세요');
    if (t <= now) throw new Error('만료 시각은 지금 이후여야 합니다');
    return new Date(t).toISOString();
  }
  const s = EXPIRY_PRESETS.find((p) => p.value === preset)!.seconds!;
  return new Date(now + s * 1000).toISOString();
}

/** A datetime-local value ("YYYY-MM-DDTHH:MM", local time) for `iso` (or now + offset). */
export function toLocalInput(iso: string | null, fallbackOffsetMs = 7 * 86400_000): string {
  const d = iso ? new Date(iso) : new Date(Date.now() + fallbackOffsetMs);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** "7일", "24시간", "90분" for a template duration (null: 만료 없음). */
export function durationLabel(seconds: number | null): string {
  if (seconds === null) return '만료 없음';
  if (seconds % 86400 === 0) return `${seconds / 86400}일`;
  if (seconds % 3600 === 0) return `${seconds / 3600}시간`;
  return `${Math.round(seconds / 60)}분`;
}

// ---- Server messages (English) in the form's language ----

const fmtN = (s: string) => Number(s).toLocaleString('ko-KR', { maximumFractionDigits: 6 });

/** Korean text for the server's validation errors and warnings (unknown ones pass through). */
export function koMessage(msg: string): string {
  let m: RegExpExecArray | null;
  if (msg === 'required' || msg === 'required (may be empty)') return '필수 항목입니다';
  if (msg === 'unknown field') return '알 수 없는 항목입니다';
  if ((m = /^must be between (-?[\d.]+) and (-?[\d.]+)$/.exec(msg))) return `${fmtN(m[1])}–${fmtN(m[2])} 사이여야 합니다`;
  if (msg.startsWith('must be a decimal number')) return '소수점 아래 6자리까지의 숫자를 입력하세요';
  if ((m = /^model (\S+)\/(\S+) matches no credit weight; the highest weight is used \(([\d.]+) \/ ([\d.]+) credits/.exec(msg)))
    return `${m[2]}: 크레딧 가중치 표에 맞는 항목이 없어 가장 큰 가중치(입력 ${m[3]} / 출력 ${m[4]} 크레딧, 100만 토큰당)로 계산합니다`;
  if ((m = /^model (\S+)\/(\S+) cannot count input exactly/.exec(msg))) return `${m[2]}: 입력을 정확히 셀 수 없어 크레딧 한도가 있으면 게스트가 쓸 수 없습니다(입력 가중치가 0보다 클 때)`;
  if (msg.startsWith('every allowed model has credit weight 0')) return '허용 모델의 크레딧 가중치가 모두 0이라 크레딧 한도는 도구 사용만 셉니다';
  if (msg.startsWith('must be an integer')) return '정수를 입력하세요 (비울 수 없음)';
  if ((m = /^must list 1 to (\d+) models$/.exec(msg))) return `허용 모델은 1–${m[1]}개여야 합니다`;
  if (msg === 'provider openai is not available for guests') return 'OpenAI는 소유자만 사용할 수 있습니다';
  if (msg === 'must be one of the allowed models') return '기본 모델은 허용 모델 중 하나여야 합니다';
  if (msg === 'office files need code_execution') return '오피스 파일 첨부에는 코드 실행이 필요합니다';
  if (msg === 'web_fetch needs web_search') return '페이지 읽기는 웹 검색을 켜야 쓸 수 있습니다';
  if ((m = /^at most (\d+) characters$/.exec(msg))) return `${fmtN(m[1])}자까지 입력할 수 있습니다`;
  if (msg === 'none of the allowed models is available on this server now') return '허용 모델 중 지금 이 서버에서 쓸 수 있는 모델이 없습니다';
  if (msg === 'attachments are disabled on this server (no storage configured)') return '서버에 첨부 저장소가 없어 첨부를 쓸 수 없습니다';
  if ((m = /^model (\S+)\/(\S+): provider \S+ is not enabled on this server$/.exec(msg))) return `${m[2]}: 이 서버에서 ${m[1]} 프로바이더가 꺼져 있습니다`;
  if ((m = /^model (\S+)\/(\S+) is not in the provider's current model list$/.exec(msg))) return `${m[2]}: 프로바이더의 현재 모델 목록에 없습니다`;
  if (msg.startsWith('no tool can be enforced for guests')) return '허용 모델 전부에서 게스트 도구를 강제할 수 없어 게스트는 도구를 쓸 수 없습니다 (Anthropic의 웹 검색·페이지 읽기·코드 실행만 가능)';
  if ((m = /^limits\.session\.(\w+) \(([\d.]+)\) is above the link limit \(([\d.]+)\)/.exec(msg))) {
    const f = SESSION_FIELDS.find((x) => x.path === 'limits.session.' + m![1]);
    return `세션 ${f?.label ?? m[1]} 한도(${fmtN(m[2])})가 링크 한도(${fmtN(m[3])})보다 큽니다`;
  }
  return msg;
}
