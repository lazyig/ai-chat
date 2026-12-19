import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { installTooltips } from './tooltip';

// jsdom has no layout: give triggers a (mutable) box so the tooltip can be placed.
type Btn = HTMLButtonElement & { box: { left: number; top: number } };
function button(attrs: Record<string, string>, text = '', parent: HTMLElement = document.body): Btn {
  const b = document.createElement('button') as Btn;
  for (const [k, v] of Object.entries(attrs)) b.setAttribute(k, v);
  b.textContent = text;
  b.box = { left: 100, top: 300 };
  b.getBoundingClientRect = () => {
    const { left, top } = b.box;
    return { left, top, width: 32, height: 32, right: left + 32, bottom: top + 32, x: left, y: top, toJSON() {} };
  };
  parent.appendChild(b);
  return b;
}

const over = (el: Element, pointerType = 'mouse') => el.dispatchEvent(new PointerEvent('pointerover', { bubbles: true, pointerType }));
const out = (el: Element, to: Element | null = document.body) =>
  el.dispatchEvent(new PointerEvent('pointerout', { bubbles: true, pointerType: 'mouse', relatedTarget: to }));
const tooltip = () => document.querySelector<HTMLElement>('.app-tooltip');
const visible = () => !!tooltip() && !tooltip()!.hidden;
const flush = () => Promise.resolve();
const descOf = (el: Element) => {
  const ids = (el.getAttribute('aria-describedby') ?? '').split(/\s+/).filter(Boolean);
  return ids.map((id) => document.getElementById(id)?.textContent ?? '').join(' ');
};

describe('tooltip controller', () => {
  let uninstall: () => void;
  beforeEach(() => {
    vi.useFakeTimers();
    uninstall = installTooltips();
  });
  afterEach(() => {
    uninstall();
    document.body.innerHTML = '';
    vi.useRealTimers();
  });

  it('shows after the hover delay; hides shortly after leaving', () => {
    const b = button({ 'data-tooltip': '파일 첨부', 'aria-label': '첨부' });
    over(b);
    vi.advanceTimersByTime(399);
    expect(visible()).toBe(false);
    vi.advanceTimersByTime(1);
    expect(visible()).toBe(true);
    expect(tooltip()!.textContent).toBe('파일 첨부');
    expect(tooltip()!.getAttribute('aria-hidden')).toBe('true');
    expect(tooltip()!.hasAttribute('data-anim')).toBe(true);
    out(b);
    vi.advanceTimersByTime(100);
    expect(visible()).toBe(true); // grace period to reach the tooltip
    vi.advanceTimersByTime(30);
    expect(visible()).toBe(false);
  });

  it('can be hovered (anchor -> tooltip keeps it, leaving the tooltip hides it)', () => {
    const b = button({ 'data-tooltip': 'B' });
    over(b);
    vi.advanceTimersByTime(400);
    const t = tooltip()!;
    out(b, t);
    over(t);
    vi.advanceTimersByTime(500);
    expect(visible()).toBe(true);
    // Through the gap: out to the body, then onto the tooltip within the grace period.
    out(t, b);
    over(b);
    out(b);
    vi.advanceTimersByTime(80);
    over(t);
    vi.advanceTimersByTime(500);
    expect(visible()).toBe(true);
    out(t);
    vi.advanceTimersByTime(130);
    expect(visible()).toBe(false);
  });

  it('switches instantly while warm (no fade)', () => {
    const a = button({ 'data-tooltip': 'A' });
    const b = button({ 'data-tooltip': 'B' });
    over(a);
    vi.advanceTimersByTime(400);
    out(a, b);
    over(b);
    expect(visible()).toBe(true);
    expect(tooltip()!.textContent).toBe('B');
    expect(tooltip()!.hasAttribute('data-anim')).toBe(false);
    out(b);
    vi.advanceTimersByTime(700);
    over(a);
    expect(visible()).toBe(false);
  });

  it('ignores touch, disabled and open popup triggers; disclosures keep theirs', () => {
    const a = button({ 'data-tooltip': 'A' });
    over(a, 'touch');
    vi.advanceTimersByTime(1000);
    expect(visible()).toBe(false);
    const d = button({ 'data-tooltip': 'D', disabled: '' });
    over(d);
    vi.advanceTimersByTime(1000);
    expect(visible()).toBe(false);
    const m = button({ 'data-tooltip': 'M', 'aria-haspopup': 'menu', 'aria-expanded': 'true' });
    over(m);
    vi.advanceTimersByTime(1000);
    expect(visible()).toBe(false);
    const disc = button({ 'data-tooltip': '코드 접기', 'aria-expanded': 'true' });
    over(disc);
    vi.advanceTimersByTime(400);
    expect(visible()).toBe(true);
    expect(tooltip()!.textContent).toBe('코드 접기');
  });

  it('links a persistent hidden description only when the text adds to the label', async () => {
    const same = button({ 'data-tooltip': '복사', 'aria-label': '메시지 복사' });
    const more = button({ 'data-tooltip': '파일 첨부 (이미지, PDF)', 'aria-label': '파일 첨부', 'aria-describedby': 'x' });
    await flush();
    expect(same.hasAttribute('aria-describedby')).toBe(false);
    // Before (and without) any hover or focus.
    const ids = more.getAttribute('aria-describedby')!.split(' ');
    expect(ids[0]).toBe('x');
    const desc = document.getElementById(ids[1])!;
    expect(desc.textContent).toBe('파일 첨부 (이미지, PDF)');
    expect(desc.getAttribute('role')).toBe('tooltip');
    expect(desc.closest('[hidden]')).not.toBeNull();
    expect(ids[1]).toMatch(/^tt-[a-z0-9]+-\d+$/);

    more.dataset.tooltip = '업로드 중에는 보낼 수 없습니다';
    await flush();
    expect(descOf(more)).toContain('업로드 중에는 보낼 수 없습니다');
    more.dataset.tooltip = '파일 첨부';
    await flush();
    expect(more.getAttribute('aria-describedby')).toBe('x');

    more.dataset.tooltip = '드래그도 됩니다';
    await flush();
    const id = more.getAttribute('aria-describedby')!.split(' ')[1];
    more.remove();
    await flush();
    expect(document.getElementById(id)).toBeNull();
  });

  it('describes triggers added later (e.g. inside rendered HTML)', async () => {
    const wrap = document.createElement('div');
    wrap.innerHTML = '<span><button data-tooltip="줄바꿈 전환" aria-label="줄바꿈">x</button></span>';
    document.body.appendChild(wrap);
    await flush();
    expect(descOf(wrap.querySelector('button')!)).toBe('줄바꿈 전환');
  });

  it('Escape dismisses only the visible tooltip (consumed), not when hidden', () => {
    const b = button({ 'data-tooltip': 'B' });
    const later = vi.fn();
    window.addEventListener('keydown', later);
    over(b);
    vi.advanceTimersByTime(400);
    const esc = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
    b.dispatchEvent(esc);
    expect(visible()).toBe(false);
    expect(esc.defaultPrevented).toBe(true);
    expect(later).not.toHaveBeenCalled();
    // Stays dismissed while hovering; a second Escape reaches the app.
    over(b.appendChild(document.createElement('span')));
    vi.advanceTimersByTime(1000);
    expect(visible()).toBe(false);
    const esc2 = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
    b.dispatchEvent(esc2);
    expect(esc2.defaultPrevented).toBe(false);
    expect(later).toHaveBeenCalledTimes(1);
    window.removeEventListener('keydown', later);
    out(b);
    over(b);
    vi.advanceTimersByTime(400);
    expect(visible()).toBe(true);
    b.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }));
    expect(visible()).toBe(false);
  });

  it('follows the anchor while visible and hides when it is hidden or removed', async () => {
    const b = button({ 'data-tooltip': 'B' });
    over(b);
    vi.advanceTimersByTime(400);
    const left0 = parseFloat(tooltip()!.style.left);
    b.box = { left: 400, top: 300 };
    vi.advanceTimersByTime(50);
    expect(parseFloat(tooltip()!.style.left) - left0).toBe(300);
    b.dataset.tooltip = '복사됨';
    vi.advanceTimersByTime(50);
    expect(tooltip()!.textContent).toBe('복사됨');
    b.hidden = true;
    vi.advanceTimersByTime(50);
    expect(visible()).toBe(false);

    const c = button({ 'data-tooltip': 'C' });
    over(c);
    vi.advanceTimersByTime(400);
    expect(visible()).toBe(true);
    c.setAttribute('inert', '');
    vi.advanceTimersByTime(50);
    expect(visible()).toBe(false);

    const d = button({ 'data-tooltip': 'D' });
    out(c, d);
    over(d);
    vi.advanceTimersByTime(400);
    d.remove();
    vi.advanceTimersByTime(50);
    expect(visible()).toBe(false);
  });

  it('restores the keyboard-focused tooltip when hover elsewhere ends', () => {
    const a = button({ 'data-tooltip': 'A' });
    const b = button({ 'data-tooltip': 'B' });
    // Keyboard focus: jsdom does not run the :focus-visible heuristics.
    const matches = Element.prototype.matches;
    vi.spyOn(Element.prototype, 'matches').mockImplementation(function (this: Element, sel: string) {
      return sel === ':focus-visible' ? true : matches.call(this, sel);
    });
    a.focus();
    vi.advanceTimersByTime(400);
    expect(tooltip()?.textContent).toBe('A');
    over(b);
    expect(tooltip()!.textContent).toBe('B');
    out(b);
    vi.advanceTimersByTime(130);
    expect(visible()).toBe(true);
    expect(tooltip()!.textContent).toBe('A');
    a.blur();
    expect(visible()).toBe(false);
    vi.restoreAllMocks();
  });

  it('hides when a scroll container holding the trigger scrolls', () => {
    const box = document.createElement('div');
    document.body.appendChild(box);
    const b = button({ 'data-tooltip': 'B' }, '', box);
    const other = document.createElement('div');
    document.body.appendChild(other);
    over(b);
    vi.advanceTimersByTime(400);
    other.dispatchEvent(new Event('scroll'));
    expect(visible()).toBe(true);
    box.dispatchEvent(new Event('scroll'));
    expect(visible()).toBe(false);
  });
});
