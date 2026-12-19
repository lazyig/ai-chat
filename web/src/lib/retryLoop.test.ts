import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { RetryLoop } from './retryLoop';
import { ui } from './state/ui.svelte';
import { mode } from './mode.svelte';

let hidden = false;
beforeEach(() => {
  vi.useFakeTimers();
  hidden = false;
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden });
  ui.authExpired = false;
  mode.terminal = null;
});
afterEach(() => {
  vi.useRealTimers();
  ui.authExpired = false;
});

describe('RetryLoop', () => {
  it('backs off 2s, 5s, 15s, then every 30s and resets on success', () => {
    const run = vi.fn();
    const r = new RetryLoop(run);
    const step = (ms: number) => {
      vi.advanceTimersByTime(ms - 1);
      const n = run.mock.calls.length;
      vi.advanceTimersByTime(1);
      expect(run.mock.calls.length).toBe(n + 1);
      r.failed();
    };
    r.failed();
    step(2000);
    step(5000);
    step(15000);
    step(30000);
    step(30000);
    r.succeeded();
    vi.advanceTimersByTime(120_000);
    expect(run).toHaveBeenCalledTimes(5);
    r.failed();
    step(2000);
    r.stop();
  });

  it('waits while hidden and runs when shown; runs at once when back online', () => {
    const run = vi.fn();
    const r = new RetryLoop(run);
    hidden = true;
    r.failed();
    vi.advanceTimersByTime(10_000);
    expect(run).not.toHaveBeenCalled();
    hidden = false;
    document.dispatchEvent(new Event('visibilitychange'));
    expect(run).toHaveBeenCalledTimes(1);
    r.failed(); // 5s
    window.dispatchEvent(new Event('online'));
    expect(run).toHaveBeenCalledTimes(2);
    r.stop();
  });

  it('a failure while an attempt is due replaces it (one run, not two)', () => {
    const run = vi.fn();
    const r = new RetryLoop(run);
    hidden = true;
    r.failed();
    vi.advanceTimersByTime(2000); // due, waiting for the tab
    expect(run).not.toHaveBeenCalled();
    r.failed(); // another load path failed meanwhile: next attempt in 5s
    hidden = false;
    document.dispatchEvent(new Event('visibilitychange'));
    expect(run).not.toHaveBeenCalled();
    vi.advanceTimersByTime(5000);
    expect(run).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(60_000);
    expect(run).toHaveBeenCalledTimes(1);
    r.stop();
  });

  it('stops once the session expired or the link ended', () => {
    const run = vi.fn();
    const r = new RetryLoop(run);
    r.failed();
    ui.authExpired = true;
    vi.advanceTimersByTime(60_000);
    expect(run).not.toHaveBeenCalled();
    expect(r.pending).toBe(false);
    ui.authExpired = false;
    mode.terminal = 'link_revoked';
    r.failed();
    expect(r.pending).toBe(false);
  });
});
