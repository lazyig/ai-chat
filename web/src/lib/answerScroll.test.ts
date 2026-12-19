import { describe, expect, it } from 'vitest';
import { PIN_TOP, pinLayout } from './answerScroll';

describe('pinLayout', () => {
  it('fills the rest of the viewport below a short prompt exactly', () => {
    // Desktop: 616px scroller, 76px prompt, 24px gap, 32px bottom padding.
    const l = pinLayout({ viewport: 616, prompt: 76, gap: 24, padBottom: 32 });
    expect(l).toEqual({ space: 616 - PIN_TOP - 76 - 24 - 32, offset: 0 });
    // Pinned (scrollTop = promptTop - PIN_TOP), the content ends at the viewport's bottom.
    expect(PIN_TOP + 76 + 24 + l.space + 32).toBe(616);
  });

  it('keeps room for the answer below a prompt taller than the viewport allows', () => {
    const viewport = 496;
    const room = Math.min(200, viewport / 3);
    const l = pinLayout({ viewport, prompt: 420, gap: 24, padBottom: 32 });
    // The answer starts `room` above the bottom once scrolled by `offset`.
    expect(PIN_TOP + 420 + 24 - l.offset).toBe(Math.round(viewport - room));
    // And that position is reachable: answer row + padding cover `room`.
    expect(l.space + 32).toBeGreaterThanOrEqual(room);
  });

  it('never returns negative sizes', () => {
    const l = pinLayout({ viewport: 100, prompt: 2000, gap: 24, padBottom: 400 });
    expect(l.space).toBeGreaterThanOrEqual(0);
    expect(l.offset).toBeGreaterThan(0);
    expect(pinLayout({ viewport: 0, prompt: 0, gap: 0, padBottom: 0 }).space).toBe(0);
  });
});
