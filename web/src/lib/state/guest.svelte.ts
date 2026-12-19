// Guest mode bootstrap (design 8.1): take the link secret captured by
// /share-init.js, exchange it for a session cookie (G1), read the session
// (G3) and then run the normal chat UI against /api/guest/{lid}. Every
// failure ends on a terminal state of this page; nothing here ever leads to
// the owner login.
import { ApiError, AuthError, requestJSON, setApiBase } from '../api';
import { checkBuild } from '../build';
import { guestHooks, mode, type TerminalCode } from '../mode.svelte';
import type { GuestMe, GuestSession, Quota } from '../share/types';
import { conversations } from './conversations.svelte';
import { models } from './models.svelte';

export type Phase = 'loading' | 'ready' | 'retry' | 'error';

/** base64url secret (design: 43 characters; a little slack, the server validates). */
const SECRET_RE = /^[A-Za-z0-9_-]{16,128}$/;

/** Reads the secret share-init.js captured and removes it from window (design 1.4). */
export function takeSecret(): string | null {
  if (typeof window === 'undefined') return null;
  const s = window.__aichatShareSecret;
  try {
    delete window.__aichatShareSecret;
  } catch {
    window.__aichatShareSecret = undefined;
  }
  return typeof s === 'string' && s ? s : null;
}

const QUOTA_MIN_INTERVAL_MS = 2000;

class GuestState {
  phase = $state<Phase>('loading');
  session = $state<GuestSession | null>(null);
  /** Epoch ms when a rate-limited exchange may be retried. */
  retryUntil = $state(0);
  /** detail.scope of that rate limit (session / link / ip; '' when not given). */
  retryScope = $state('');
  /** The error of the 'error' phase (network etc.). */
  error = $state('');
  /** Kept in memory only, until the exchange succeeded (to retry after 429 / network errors). */
  #secret: string | null = null;
  #lastQuota = 0;
  #started = false;
  /** The one automatic retry when a rate limit's countdown ends. */
  #autoRetry: ReturnType<typeof setTimeout> | undefined;

  get base(): string {
    return `/api/guest/${mode.lid}`;
  }

  #terminal(code: TerminalCode, detail: Record<string, unknown> = {}) {
    mode.terminalDetail = detail;
    mode.terminal = code;
  }

  /** Starts the guest app once (GuestApp calls it on mount). */
  async start() {
    if (this.#started) return;
    this.#started = true;
    this.#installHooks();
    this.#secret = takeSecret();
    if (!mode.lid) return this.#terminal('link_not_found');
    setApiBase(this.base);
    if (this.#secret !== null && !SECRET_RE.test(this.#secret)) {
      this.#secret = null;
      return this.#terminal('link_not_found');
    }
    await this.#run();
  }

  /**
   * The link was opened again in this tab (share-init.js caught a new
   * fragment without a reload): start over with the new secret, also from a
   * terminal page.
   */
  reopen() {
    const s = takeSecret();
    if (s === null) return;
    mode.terminalDetail = {};
    mode.terminal = null;
    if (!mode.lid || !SECRET_RE.test(s)) return this.#terminal('link_not_found');
    this.#secret = s;
    void this.#run();
  }

  /** Retries after a rate limit or a network error. */
  retry() {
    clearTimeout(this.#autoRetry);
    if (mode.terminal) return;
    void this.#run();
  }

  async #run() {
    this.phase = 'loading';
    this.error = '';
    if (this.#secret !== null) {
      const ok = await this.#exchange(this.#secret);
      if (!ok) return;
      this.#secret = null;
    }
    await this.#loadMe(true);
  }

  /** G1: secret -> session cookie. Returns false when the page cannot go on (yet). */
  async #exchange(secret: string): Promise<boolean> {
    try {
      const r = await requestJSON<{ session: GuestSession }>('POST', `${this.base}/session`, { secret });
      this.session = r.session;
      return true;
    } catch (e) {
      return this.#bootError(e);
    }
  }

  /** G3 /me. `boot`: the first load (errors end the bootstrap). */
  async #loadMe(boot: boolean): Promise<boolean> {
    try {
      const me = await requestJSON<GuestMe>('GET', `${this.base}/me`);
      this.apply(me);
      if (boot) {
        this.phase = 'ready';
        void models.load();
        void conversations.load();
      }
      return true;
    } catch (e) {
      if (boot) return this.#bootError(e);
      return false;
    }
  }

  /** An error before the chat UI is up: terminal state, retry, or a plain error. */
  #bootError(e: unknown): false {
    if (mode.terminal) return false; // the API hook already ended the page
    if (e instanceof AuthError) {
      this.#terminal('share_unavailable');
    } else if (e instanceof ApiError) {
      if (e.code === 'quota_exhausted') this.#terminal('sessions_exhausted', e.detail);
      else if (e.code === 'rate_limited' || e.status === 429) {
        const wait = (e.retryAfter || 60) * 1000;
        this.retryUntil = Date.now() + wait;
        this.retryScope = typeof e.detail.scope === 'string' ? e.detail.scope : '';
        this.phase = 'retry';
        // Once the countdown ends, try once by itself (the button stays; a
        // new 429 starts a new countdown with the server's Retry-After).
        clearTimeout(this.#autoRetry);
        this.#autoRetry = setTimeout(() => {
          if (this.phase === 'retry' && !mode.terminal) this.retry();
        }, wait + 250);
      } else if (e.code === 'bad_request' || e.status === 404) this.#terminal('link_not_found');
      else {
        this.error = e.message;
        this.phase = 'error';
      }
    } else {
      this.error = e instanceof Error ? e.message : String(e);
      this.phase = 'error';
    }
    return false;
  }

  /** Takes over a /me response. */
  apply(me: GuestMe) {
    this.session = me.session;
    mode.policy = me.policy;
    mode.quota = me.quota;
    mode.welcome = me.link?.welcome ?? '';
    mode.label = me.link?.label ?? '';
    checkBuild(me.build);
  }

  /** G6: re-reads the quota (throttled; failures are ignored). */
  async refreshQuota(force = false) {
    if (this.phase !== 'ready' || mode.terminal) return;
    const now = Date.now();
    if (!force && now - this.#lastQuota < QUOTA_MIN_INTERVAL_MS) return;
    this.#lastQuota = now;
    try {
      mode.quota = await requestJSON<Quota>('GET', `${this.base}/quota`);
    } catch {
      /* terminal codes are handled by the API hook */
    }
  }

  /** G4: sets the display name (shown to the link owner only). */
  async setDisplayName(name: string) {
    this.session = await requestJSON<GuestSession>('PATCH', `${this.base}/me`, { display_name: name });
  }

  /** G2: ends the session on this device (deletes the cookie). */
  async leave() {
    try {
      await requestJSON<void>('DELETE', `${this.base}/session`);
    } finally {
      this.#terminal('left');
    }
  }

  #installHooks() {
    if (typeof window !== 'undefined') window.addEventListener('aichat:share-secret', () => this.reopen());
    guestHooks.quota = (q) => (mode.quota = q);
    guestHooks.refreshQuota = () => void this.refreshQuota(true);
    guestHooks.recheck = () => void this.#loadMe(false);
    guestHooks.terminal = (code, detail) => {
      if (!mode.terminal) this.#terminal(code as TerminalCode, detail);
    };
  }

  /** For tests. */
  reset() {
    this.phase = 'loading';
    this.session = null;
    this.retryUntil = 0;
    this.retryScope = '';
    clearTimeout(this.#autoRetry);
    this.error = '';
    this.#secret = null;
    this.#started = false;
    this.#lastQuota = 0;
    mode.terminal = null;
    mode.terminalDetail = {};
    mode.policy = null;
    mode.quota = null;
    mode.welcome = '';
    mode.label = '';
    mode.rateLimitedUntil = 0;
    mode.rateLimitScope = '';
  }
}

export const guest = new GuestState();
