// Pure parts of the custom tooltip (lib/tooltip.ts): placement math and the
// open delay with warm-up. No DOM access, unit tested.

export type Side = 'top' | 'bottom' | 'left' | 'right';

export interface Box {
  left: number;
  top: number;
  width: number;
  height: number;
}

export interface PositionOptions {
  side?: Side;
  /** Gap between the anchor and the tooltip. */
  offset?: number;
  /** Minimum distance to the viewport edges. */
  margin?: number;
  /** Closest the arrow gets to the tooltip's corners. */
  arrowPadding?: number;
}

export interface Position {
  left: number;
  top: number;
  /** The side used (after a flip). */
  side: Side;
  /** Arrow centre along the tooltip edge facing the anchor (px from its left/top). */
  arrow: number;
}

const OPPOSITE: Record<Side, Side> = { top: 'bottom', bottom: 'top', left: 'right', right: 'left' };

const clamp = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(v, Math.max(lo, hi)));

/**
 * Places a tooltip of size `tip` next to `anchor` inside a viewport of
 * `view` (all in viewport coordinates). The preferred side flips to the
 * opposite one when it does not fit there but fits (or has more room) on
 * the other side; the tooltip then shifts along the edge to stay `margin`
 * px inside the viewport. The arrow keeps pointing at the anchor centre.
 */
export function computePosition(
  anchor: Box,
  tip: { width: number; height: number },
  view: { width: number; height: number },
  { side = 'top', offset = 6, margin = 8, arrowPadding = 10 }: PositionOptions = {},
): Position {
  const vertical = side === 'top' || side === 'bottom';
  const size = vertical ? tip.height : tip.width;
  const room: Record<Side, number> = {
    top: anchor.top - offset - margin,
    bottom: view.height - (anchor.top + anchor.height) - offset - margin,
    left: anchor.left - offset - margin,
    right: view.width - (anchor.left + anchor.width) - offset - margin,
  };
  let used = side;
  const other = OPPOSITE[side];
  if (room[side] < size && (room[other] >= size || room[other] > room[side])) used = other;

  let left: number;
  let top: number;
  let arrow: number;
  if (vertical) {
    top = used === 'top' ? anchor.top - offset - tip.height : anchor.top + anchor.height + offset;
    top = clamp(top, margin, view.height - margin - tip.height);
    const cx = anchor.left + anchor.width / 2;
    left = clamp(cx - tip.width / 2, margin, view.width - margin - tip.width);
    arrow = clamp(cx - left, arrowPadding, tip.width - arrowPadding);
  } else {
    left = used === 'left' ? anchor.left - offset - tip.width : anchor.left + anchor.width + offset;
    left = clamp(left, margin, view.width - margin - tip.width);
    const cy = anchor.top + anchor.height / 2;
    top = clamp(cy - tip.height / 2, margin, view.height - margin - tip.height);
    arrow = clamp(cy - top, arrowPadding, tip.height - arrowPadding);
  }
  return { left: Math.round(left), top: Math.round(top), side: used, arrow: Math.round(arrow) };
}

export interface DelayOptions {
  /** Hover time before the first tooltip shows. */
  delay?: number;
  /** After a tooltip hides, others show at once for this long. */
  skipDelay?: number;
  now?: () => number;
}

/**
 * The open delay shared by all tooltips (only one is visible at a time).
 * request() waits `delay` ms before calling show(false); while a tooltip is
 * visible, or within `skipDelay` ms after one hid, it calls show(true)
 * synchronously (the "warm" state: moving along a toolbar shows each
 * tooltip immediately and without the fade-in).
 */
export function createDelay({ delay = 400, skipDelay = 500, now = () => Date.now() }: DelayOptions = {}) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let visible = false;
  let hiddenAt = -Infinity;

  function cancel() {
    if (timer !== undefined) clearTimeout(timer);
    timer = undefined;
  }

  return {
    get pending() {
      return timer !== undefined;
    },
    get warm() {
      return visible || now() - hiddenAt < skipDelay;
    },
    request(show: (instant: boolean) => void) {
      cancel();
      if (this.warm) {
        show(true);
        return;
      }
      timer = setTimeout(() => {
        timer = undefined;
        show(false);
      }, delay);
    },
    cancel,
    /** A tooltip became visible. */
    shown() {
      visible = true;
    },
    /** Ends the warm state (an explicit dismissal: click, Escape, scroll). */
    cool() {
      cancel();
      visible = false;
      hiddenAt = -Infinity;
    },
    /** The visible tooltip hid (starts the skip-delay window). */
    hidden() {
      cancel();
      if (!visible) return;
      visible = false;
      hiddenAt = now();
    },
  };
}

const norm = (s: string) => s.replace(/\s+/g, ' ').trim().toLowerCase();

/**
 * Whether the tooltip adds something to the trigger's accessible name
 * (then it is linked with aria-describedby). A tooltip whose text is
 * already part of the label ("복사" on "메시지 복사") would only be
 * announced twice.
 */
export function addsDescription(text: string, label: string): boolean {
  const t = norm(text);
  return t !== '' && !norm(label).includes(t);
}

/** Shortcut text for the platform: Ctrl becomes ⌘ on Apple devices. */
export function formatShortcut(keys: string, apple: boolean): string {
  return apple ? keys.replace(/\bCtrl\b/g, '⌘').replace(/\bAlt\b/g, '⌥').replace(/\bShift\b/g, '⇧').replace(/\+/g, '') : keys;
}
