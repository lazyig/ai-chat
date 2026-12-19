// App mode: the owner app, or guest mode on a share link (/s/{lid}, design
// 8.1). Decided from the URL when the module loads (before the router, the
// stores and storage are used), so every singleton sees the same mode. The
// guest-specific state the shared chat components read (policy, quota, rate
// limit, terminal state) lives here too, so they need not import the guest
// bootstrap.
import type { GuestPolicyView, Quota } from './share/types';

/**
 * /s/{lid} with any subpath: the server serves /s/{lid} and
 * /s/{lid}/c/{conversation id} (8.1); the router normalises the rest to the base.
 */
const GUEST_PATH = /^\/s\/([a-z2-7]{12})(?:\/|$)/;

/** The link id of a guest path ('' when the path is not a valid guest path). */
export function guestLidOf(pathname: string): string {
  return GUEST_PATH.exec(pathname)?.[1] ?? '';
}

/** Any /s/ path is guest mode (an invalid one ends on the "link not found" page, never the owner app). */
export function isGuestPath(pathname: string): boolean {
  return pathname === '/s' || pathname.startsWith('/s/');
}

/** Terminal states of a share link: the guest UI is replaced by an explanation (no owner login fallback). */
export type TerminalCode =
  | 'link_not_found'
  | 'link_expired'
  | 'link_revoked'
  | 'share_disabled'
  | 'share_unavailable'
  | 'session_revoked'
  | 'guest_session_required'
  | 'sessions_exhausted'
  | 'left';

/** Error codes of the guest API that end the guest session for this page (7.5). */
export const TERMINAL_CODES = new Set<string>([
  'link_not_found',
  'link_expired',
  'link_revoked',
  'share_disabled',
  'share_unavailable',
  'session_revoked',
  'guest_session_required',
]);

const initialPath = typeof location === 'undefined' ? '/' : location.pathname;

/**
 * The page runs in the Android app's WebView (its user agent ends with
 * "AIChatApp/<version>"). Only changes wording and offers the app's own
 * sign-in on the guest end pages; it grants nothing.
 */
export function isAppUserAgent(ua: string): boolean {
  return /\bAIChatApp\/\d/.test(ua);
}

/** Hands control back to the Android app (it intercepts the aichat-app: scheme). */
export function appNavigate(action: 'sign-in' | 'signed-out') {
  location.href = `aichat-app://${action}`;
}

class Mode {
  /** Guest mode (a share link page). */
  guest = $state(isGuestPath(initialPath));
  /** In the Android app (an app user's link): see isAppUserAgent. */
  app = $state(typeof navigator !== 'undefined' && isAppUserAgent(navigator.userAgent));
  /** The link id ('' in the owner app or on an invalid share path). */
  lid = $state(guestLidOf(initialPath));
  /** The link's policy as the guest sees it (null until /me answered). */
  policy = $state<GuestPolicyView | null>(null);
  quota = $state<Quota | null>(null);
  /** Plain-text welcome of the link (shown on the empty chat). */
  welcome = $state('');
  /** Label of the link (sidebar, tab title). */
  label = $state('');
  /** Epoch ms until which the app rate limit (429 rate_limited) blocks sending. */
  rateLimitedUntil = $state(0);
  /** detail.scope of that rate limit ('session' | 'link' | 'ip'; '' unknown). */
  rateLimitScope = $state('');
  /** Set when the link or session became unusable: the guest app shows the terminal page. */
  terminal = $state<TerminalCode | null>(null);
  /** Extra info for the terminal page (e.g. expired_at). */
  terminalDetail = $state<Record<string, unknown>>({});

  /** Owner-only UI (system prompt, share links) is shown. */
  get owner(): boolean {
    return !this.guest;
  }
  get canChooseModel(): boolean {
    return !this.guest || !!this.policy?.guest_can_choose_model;
  }
  get canRegenerate(): boolean {
    return !this.guest || !!this.policy?.regenerate;
  }
  get canEdit(): boolean {
    return !this.guest || !!this.policy?.edit;
  }
  get canDelete(): boolean {
    return !this.guest || !!this.policy?.delete_conversations;
  }

  /** For tests: switch the mode. */
  setGuest(lid: string) {
    this.guest = lid !== '';
    this.lid = lid;
  }
}

export const mode = new Mode();

/**
 * Hooks the guest app installs; the shared API and turn code call them
 * (no-ops in the owner app).
 */
export const guestHooks: {
  /** A response carried the current quota (SSE done/error). */
  quota?: (q: Quota) => void;
  /** The quota may have changed (quota_exhausted): re-read it. */
  refreshQuota?: () => void;
  /** The link/session state may have changed (SSE link_revoked): re-check /me. */
  recheck?: () => void;
  /** A guest API answered with a terminal code. */
  terminal?: (code: string, detail: Record<string, unknown>) => void;
} = {};

/** Seconds left of the rate limit (0: not limited). */
export function rateLimitLeft(until: number, now = Date.now()): number {
  return until > now ? Math.ceil((until - now) / 1000) : 0;
}

/**
 * A wait in seconds as Korean text: "45초", "8분 20초" (under 10 minutes,
 * exact for a countdown), "약 15분" below an hour, "약 1시간 30분" beyond.
 */
export function formatWait(sec: number): string {
  const s = Math.max(0, Math.ceil(sec));
  if (s < 60) return `${s}초`;
  if (s < 600) return s % 60 ? `${Math.floor(s / 60)}분 ${s % 60}초` : `${s / 60}분`;
  const m = Math.ceil(s / 60);
  if (m < 60) return `약 ${m}분`;
  return m % 60 ? `약 ${Math.floor(m / 60)}시간 ${m % 60}분` : `약 ${m / 60}시간`;
}

/**
 * Why a guest is rate limited (429 rate_limited detail.scope), as a
 * sentence. The ip limiters count a client's requests across all links.
 */
export function rateLimitCause(scope: unknown): string {
  switch (scope) {
    case 'session':
      return '짧은 시간에 보낼 수 있는 요청 수를 넘었습니다.';
    case 'link':
      return '지금 이 링크를 쓰는 사람이 많습니다.';
    case 'ip':
      return '같은 네트워크에서 최근 요청이 많습니다.';
    default:
      return '요청이 너무 많습니다.';
  }
}

/**
 * Why a guest cannot send now ('' = can send): no usable model, exhausted
 * quota, app rate limit (countdown with its cause; the scope defaults to
 * the last 429's), message longer than the policy allows.
 */
export function guestSendBlock(o: {
  noModel: boolean;
  exhausted: string;
  rateLeft: number;
  rateScope?: string;
  textLength: number;
  maxChars: number | null | undefined;
}): string {
  if (o.noModel) return '지금 사용할 수 있는 모델이 없습니다';
  if (o.exhausted) return o.exhausted;
  if (o.rateLeft > 0) return `${rateLimitCause(o.rateScope ?? mode.rateLimitScope)} ${formatWait(o.rateLeft)} 후에 보낼 수 있습니다`;
  if (o.maxChars && o.textLength > o.maxChars) return `메시지는 ${o.maxChars.toLocaleString('ko-KR')}자까지 보낼 수 있습니다`;
  return '';
}
