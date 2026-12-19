import { load, save } from '../storage';
import { flushDrafts } from './drafts';
import type { Conversation } from '../types';

export type ToastKind = 'info' | 'error';
export interface ToastAction {
  label: string;
  run: () => void;
}
export interface Toast {
  id: number;
  text: string;
  kind: ToastKind;
  action?: ToastAction;
  /** Small secondary text (e.g. the request id). */
  detail?: string;
}

const TOAST_MS: Record<ToastKind, number> = { info: 4000, error: 8000 };
/** Time a toast stays after the pointer or focus left it. */
const TOAST_RELEASE_MS = 4000;
const MAX_TOASTS = 3;

function focusVisible(el: Element): boolean {
  try {
    return el.matches(':focus-visible');
  } catch {
    return false;
  }
}

function media(query: string): MediaQueryList | null {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' ? window.matchMedia(query) : null;
}

class UIState {
  /** Desktop: sidebar expanded. */
  sidebarOpen = $state(load('sidebar') !== 'closed');
  /** Mobile: drawer visible. */
  drawerOpen = $state(false);
  toasts = $state<Toast[]>([]);
  /** Text of the polite live region (status announcements for screen readers). */
  announcement = $state('');
  /** The proxy session expired (a request was redirected to the login page). */
  authExpired = $state(false);
  /** A lazily loaded chunk is gone (a new version was deployed). */
  updateAvailable = $state(false);
  online = $state(typeof navigator === 'undefined' ? true : navigator.onLine !== false);
  hidden = $state(typeof document !== 'undefined' && document.hidden);
  isMobile = $state(false);

  /** System prompt dialog of the current view. */
  promptOpen = $state(false);
  /** Conversation awaiting delete confirmation. */
  deleteTarget = $state<Conversation | null>(null);
  /** Conversation being renamed in the rename dialog (header menu). */
  renameTarget = $state<Conversation | null>(null);

  #timers = new Map<number, ReturnType<typeof setTimeout>>();
  /** Toasts the pointer or keyboard focus is on (their timer waits). */
  #held = new Set<number>();
  /** Toasts that stay until dismissed (an error with an action). */
  #sticky = new Set<number>();
  #nextId = 1;
  #announceTimer: ReturnType<typeof setTimeout> | undefined;

  constructor() {
    const mq = media('(max-width: 767px)');
    if (mq) {
      this.isMobile = mq.matches;
      mq.addEventListener('change', () => {
        this.isMobile = mq.matches;
        if (!mq.matches) this.drawerOpen = false;
      });
    }
    if (typeof window !== 'undefined') {
      window.addEventListener('online', () => (this.online = true));
      window.addEventListener('offline', () => (this.online = false));
      document.addEventListener('visibilitychange', () => (this.hidden = document.hidden));
    }
  }

  toggleSidebar() {
    this.sidebarOpen = !this.sidebarOpen;
    save('sidebar', this.sidebarOpen ? 'open' : 'closed');
  }

  /** Shows a toast; errors stay longer. Returns its id. */
  toast(text: string, opts: { kind?: ToastKind; action?: ToastAction; detail?: string } = {}): number {
    const kind = opts.kind ?? 'info';
    // The same message again (e.g. repeated failures) replaces the old one.
    for (const t of this.toasts) if (t.text === text) this.dismiss(t.id);
    const id = this.#nextId++;
    const next = [...this.toasts, { id, text, kind, action: opts.action, detail: opts.detail }];
    // Over the limit: the oldest go (also sticky ones).
    for (const t of next.slice(0, Math.max(0, next.length - MAX_TOASTS))) this.dismiss(t.id);
    this.toasts = next.slice(-MAX_TOASTS);
    // An error with an action (다시 시도, …) waits for the user (WCAG 2.2.1).
    if (kind === 'error' && opts.action) this.#sticky.add(id);
    else this.#arm(id, TOAST_MS[kind] + (opts.action ? 4000 : 0));
    return id;
  }

  #arm(id: number, ms: number) {
    clearTimeout(this.#timers.get(id));
    this.#timers.set(id, setTimeout(() => this.dismiss(id), ms));
  }

  /** The pointer or focus entered a toast: its timer waits. */
  hold(id: number) {
    if (!this.toasts.some((t) => t.id === id)) return;
    this.#held.add(id);
    clearTimeout(this.#timers.get(id));
    this.#timers.delete(id);
  }

  /** The pointer and focus left a toast: it closes a little later. */
  release(id: number) {
    if (!this.#held.delete(id) || this.#sticky.has(id) || !this.toasts.some((t) => t.id === id)) return;
    this.#arm(id, TOAST_RELEASE_MS);
  }

  /**
   * A sticky toast that is no longer about what is shown (e.g. its
   * conversation finished in the background): it expires like a timed one.
   */
  unstick(id: number) {
    if (!this.#sticky.delete(id) || !this.toasts.some((t) => t.id === id)) return;
    // Under the pointer / focus: release() arms it when they leave.
    if (!this.#held.has(id)) this.#arm(id, TOAST_MS.error + 4000);
  }

  /** Error toast (8s). */
  showError(text: string, action?: ToastAction, detail?: string) {
    return this.toast(text, { kind: 'error', action, detail });
  }

  /** Info toast (kept for existing call sites). */
  showToast(text: string) {
    return this.toast(text);
  }

  dismiss(id: number) {
    clearTimeout(this.#timers.get(id));
    this.#timers.delete(id);
    this.#held.delete(id);
    this.#sticky.delete(id);
    if (!this.toasts.some((t) => t.id === id)) return;
    // Keyboard focus inside the toast would fall back to <body>: move it to
    // the composer first. Only for keyboard focus (:focus-visible): a tap
    // must not open the virtual keyboard.
    const el = typeof document !== 'undefined' ? document.activeElement : null;
    const focused = el instanceof HTMLElement && !!el.closest(`[data-toast="${id}"]`) && focusVisible(el);
    this.toasts = this.toasts.filter((t) => t.id !== id);
    if (!focused) return;
    // A toast inside an open modal dialog: the composer behind it is inert,
    // so the focus stays in the dialog.
    const dialog = el.closest('dialog[open]');
    if (dialog instanceof HTMLElement) focusInDialog(dialog, el);
    else focusComposer();
  }

  /** Re-login after the proxy session expired: keep the drafts, reload (the proxy then asks to log in). */
  relogin() {
    flushDrafts();
    location.reload();
  }

  /** Announces a short status to screen readers. */
  announce(text: string) {
    clearTimeout(this.#announceTimer);
    // Clearing first makes a repeated message be announced again.
    this.announcement = '';
    this.#announceTimer = setTimeout(() => {
      this.announcement = text;
      this.#announceTimer = setTimeout(() => (this.announcement = ''), 3000);
    }, 50);
  }
}

export const ui = new UIState();

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // Fallback for non-secure contexts.
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try {
      ok = document.execCommand('copy');
    } catch {
      ok = false;
    }
    ta.remove();
    return ok;
  }
}

const FOCUSABLE = 'button:not([disabled]), [href], input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

/** Focuses the first control of `dialog` outside the toast `except` sits in (or the dialog itself). */
function focusInDialog(dialog: HTMLElement, except: Element) {
  const toast = except.closest('[data-toast]');
  const target = [...dialog.querySelectorAll<HTMLElement>(FOCUSABLE)].find((x) => !toast?.contains(x) && !x.closest('[data-toast]') && x.getClientRects().length > 0);
  if (target) target.focus();
  else {
    if (!dialog.hasAttribute('tabindex')) dialog.tabIndex = -1;
    dialog.focus();
  }
}

/** Focuses the message composer of the current view (if shown). */
export function focusComposer() {
  const ta = document.querySelector<HTMLTextAreaElement>('textarea[data-composer]');
  if (!ta) return;
  ta.focus();
  ta.setSelectionRange(ta.value.length, ta.value.length);
}
