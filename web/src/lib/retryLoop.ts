// Automatic retries of a failed background load (the model list, the
// conversation list): e.g. a start during a rolling update. Waits 2s, 5s,
// 15s, then 30s between attempts; pauses while the tab is hidden (the next
// attempt runs when it is shown again) and retries at once when the browser
// comes back online. Stops for good once the session expired or the share
// link ended (a reload / the terminal page takes over).
import { mode } from './mode.svelte';
import { ui } from './state/ui.svelte';

export const RETRY_DELAYS_MS = [2000, 5000, 15000, 30000];

export class RetryLoop {
  #attempt = 0;
  #timer: ReturnType<typeof setTimeout> | undefined;
  /** An attempt is due (timer fired while hidden, or waiting for online). */
  #due = false;
  #listening = false;

  constructor(
    private run: () => unknown,
    private delays: number[] = RETRY_DELAYS_MS,
  ) {}

  /** The load failed: schedule the next attempt. */
  failed() {
    if (this.#stopped()) return this.stop();
    clearTimeout(this.#timer);
    // An attempt that was due (waiting for the tab to be shown or for the
    // network) is replaced by this one: otherwise both would run.
    this.#due = false;
    const delay = this.delays[Math.min(this.#attempt, this.delays.length - 1)];
    this.#attempt++;
    this.#listen();
    this.#timer = setTimeout(() => {
      this.#timer = undefined;
      this.#due = true;
      this.#fire();
    }, delay);
  }

  /** The load succeeded (or another path reloaded it): reset. */
  succeeded() {
    this.#attempt = 0;
    this.stop();
  }

  stop() {
    clearTimeout(this.#timer);
    this.#timer = undefined;
    this.#due = false;
    this.#unlisten();
  }

  get pending(): boolean {
    return this.#timer !== undefined || this.#due;
  }

  #stopped(): boolean {
    return ui.authExpired || !!mode.terminal;
  }

  #fire() {
    if (this.#stopped()) return this.stop();
    if (typeof document !== 'undefined' && document.hidden) return; // runs on visibilitychange
    if (typeof navigator !== 'undefined' && navigator.onLine === false) return; // runs on online
    this.#due = false;
    this.#unlisten();
    void this.run();
  }

  #wake = () => {
    if (!this.#due && this.#timer === undefined) return;
    // Back online / shown again: try now instead of waiting out the delay.
    clearTimeout(this.#timer);
    this.#timer = undefined;
    this.#due = true;
    this.#fire();
  };

  #onVisible = () => {
    if (!document.hidden && this.#due) this.#fire();
  };

  #listen() {
    if (this.#listening || typeof window === 'undefined') return;
    this.#listening = true;
    window.addEventListener('online', this.#wake);
    document.addEventListener('visibilitychange', this.#onVisible);
  }

  #unlisten() {
    if (!this.#listening) return;
    this.#listening = false;
    window.removeEventListener('online', this.#wake);
    document.removeEventListener('visibilitychange', this.#onVisible);
  }
}
