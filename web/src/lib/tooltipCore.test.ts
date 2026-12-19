import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { addsDescription, computePosition, createDelay, formatShortcut } from './tooltipCore';

const view = { width: 1000, height: 800 };
const tip = { width: 100, height: 30 };
const box = (left: number, top: number, width = 32, height = 32) => ({ left, top, width, height });

describe('computePosition', () => {
  it('centres above the anchor by default', () => {
    const p = computePosition(box(484, 400), tip, view);
    expect(p).toEqual({ side: 'top', left: 450, top: 400 - 6 - 30, arrow: 50 });
  });

  it('flips to the bottom at the top edge', () => {
    const p = computePosition(box(484, 10), tip, view);
    expect(p.side).toBe('bottom');
    expect(p.top).toBe(10 + 32 + 6);
  });

  it('flips to the top at the bottom edge', () => {
    const p = computePosition(box(484, 770, 32, 24), tip, view, { side: 'bottom' });
    expect(p.side).toBe('top');
    expect(p.top).toBe(770 - 6 - 30);
  });

  it('keeps the preferred side when it fits', () => {
    expect(computePosition(box(484, 10), tip, view, { side: 'bottom' }).side).toBe('bottom');
    expect(computePosition(box(484, 100), tip, view).side).toBe('top');
  });

  it('shifts inside the left and right edges with the margin, the arrow still on the anchor', () => {
    const l = computePosition(box(0, 400, 20, 20), tip, view);
    expect(l.left).toBe(8);
    expect(l.arrow).toBe(10); // anchor centre (10) - left (8) = 2, clamped to the arrow padding
    const r = computePosition(box(990, 400, 10, 20), tip, view);
    expect(r.left).toBe(1000 - 8 - 100);
    expect(r.arrow).toBe(90); // clamped: centre 995 - 892 = 103 > 100 - 10
    const m = computePosition(box(20, 400, 40, 20), tip, view);
    expect(m.left).toBe(8);
    expect(m.arrow).toBe(40 - 8);
  });

  it('a tooltip wider than the viewport starts at the margin', () => {
    const p = computePosition(box(100, 400), { width: 380, height: 40 }, { width: 390, height: 800 });
    expect(p.left).toBe(8);
  });

  it('fits the 390px phone width with a wrapped 240px tooltip', () => {
    const p = computePosition(box(350, 700, 32, 32), { width: 240, height: 48 }, { width: 390, height: 844 });
    expect(p.side).toBe('top');
    expect(p.left).toBe(390 - 8 - 240);
    expect(p.left + 240).toBeLessThanOrEqual(390 - 8);
    expect(p.arrow).toBe(366 - 142);
  });

  it('chooses the side with more room when neither fits, clamped into the viewport', () => {
    const p = computePosition(box(100, 30, 32, 40), { width: 100, height: 60 }, { width: 400, height: 120 });
    expect(p.side).toBe('bottom'); // 30-14=16 above vs 120-70-14=36 below
    expect(p.top).toBe(120 - 8 - 60);
  });

  it('places left/right with vertical shift and flips at the side edges', () => {
    const r = computePosition(box(10, 400, 40, 40), tip, view, { side: 'right' });
    expect(r).toMatchObject({ side: 'right', left: 56, top: 405, arrow: 15 });
    const flipped = computePosition(box(960, 400, 40, 40), tip, view, { side: 'right' });
    expect(flipped.side).toBe('left');
    expect(flipped.left).toBe(960 - 6 - 100);
    const fromLeft = computePosition(box(10, 400, 40, 40), tip, view, { side: 'left' });
    expect(fromLeft.side).toBe('right');
    const top = computePosition(box(10, 0, 40, 20), tip, view, { side: 'right' });
    expect(top.top).toBe(8);
    expect(top.arrow).toBe(10);
  });
});

describe('createDelay', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it('shows after the delay, and not when cancelled', () => {
    const d = createDelay({ delay: 400, skipDelay: 500 });
    const show = vi.fn();
    d.request(show);
    expect(d.pending).toBe(true);
    vi.advanceTimersByTime(399);
    expect(show).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(show).toHaveBeenCalledWith(false);
    expect(d.pending).toBe(false);

    const other = vi.fn();
    d.request(other);
    d.cancel();
    vi.advanceTimersByTime(1000);
    expect(other).not.toHaveBeenCalled();
  });

  it('a new request restarts the delay', () => {
    const d = createDelay({ delay: 400 });
    const a = vi.fn();
    const b = vi.fn();
    d.request(a);
    vi.advanceTimersByTime(300);
    d.request(b);
    vi.advanceTimersByTime(300);
    expect(a).not.toHaveBeenCalled();
    expect(b).not.toHaveBeenCalled();
    vi.advanceTimersByTime(100);
    expect(b).toHaveBeenCalledWith(false);
    expect(a).not.toHaveBeenCalled();
  });

  it('is warm while visible and for skipDelay after hiding', () => {
    const d = createDelay({ delay: 400, skipDelay: 500 });
    const show = vi.fn();
    d.request(show);
    vi.advanceTimersByTime(400);
    d.shown();
    expect(d.warm).toBe(true);

    // Switching while visible: instant.
    const next = vi.fn();
    d.request(next);
    expect(next).toHaveBeenCalledWith(true);

    d.hidden();
    vi.advanceTimersByTime(499);
    const again = vi.fn();
    d.request(again);
    expect(again).toHaveBeenCalledWith(true);
    d.shown();
    d.hidden();

    // Cold again after the window.
    vi.advanceTimersByTime(500);
    expect(d.warm).toBe(false);
    const cold = vi.fn();
    d.request(cold);
    expect(cold).not.toHaveBeenCalled();
    vi.advanceTimersByTime(400);
    expect(cold).toHaveBeenCalledWith(false);
  });

  it('cool() ends the warm state at once', () => {
    const d = createDelay({ delay: 400, skipDelay: 500 });
    d.shown();
    d.hidden();
    expect(d.warm).toBe(true);
    d.cool();
    expect(d.warm).toBe(false);
    const show = vi.fn();
    d.request(show);
    expect(show).not.toHaveBeenCalled();
  });

  it('hiding a pending (never shown) tooltip does not warm up', () => {
    const d = createDelay({ delay: 400, skipDelay: 500 });
    const show = vi.fn();
    d.request(show);
    vi.advanceTimersByTime(200);
    d.hidden();
    vi.advanceTimersByTime(1000);
    expect(show).not.toHaveBeenCalled();
    expect(d.warm).toBe(false);
  });
});

describe('addsDescription / formatShortcut', () => {
  it('skips text already in the label', () => {
    expect(addsDescription('복사', '메시지 복사')).toBe(false);
    expect(addsDescription('새 대화', ' 새  대화 ')).toBe(false);
    expect(addsDescription('모델 선택', '모델 선택: Claude')).toBe(false);
    expect(addsDescription('도구 (웹 검색)', '도구')).toBe(true);
    expect(addsDescription('', '도구')).toBe(false);
  });

  it('uses Apple symbols on Apple devices', () => {
    expect(formatShortcut('Ctrl+Shift+O', false)).toBe('Ctrl+Shift+O');
    expect(formatShortcut('Ctrl+Shift+O', true)).toBe('⌘⇧O');
    expect(formatShortcut('Esc', true)).toBe('Esc');
  });
});
