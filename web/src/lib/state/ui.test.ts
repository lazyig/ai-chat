// Toast timers (WCAG 2.2.1): hover/focus holds them, errors with an action
// stay until dismissed, keyboard focus in a removed toast goes to the composer.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ui } from './ui.svelte';

beforeEach(() => {
  vi.useFakeTimers();
  for (const t of ui.toasts) ui.dismiss(t.id);
});
afterEach(() => {
  vi.useRealTimers();
  document.body.innerHTML = '';
});

const ids = () => ui.toasts.map((t) => t.id);

describe('toast timers', () => {
  it('info and plain errors expire; an error with an action stays', () => {
    const info = ui.toast('저장했습니다');
    const err = ui.showError('실패했습니다');
    const sticky = ui.showError('보내지 못했습니다', { label: '다시 시도', run: () => {} });
    vi.advanceTimersByTime(4001);
    expect(ids()).toEqual([err, sticky]);
    vi.advanceTimersByTime(60_000);
    expect(ids()).toEqual([sticky]);
    ui.dismiss(sticky);
    expect(ui.toasts).toEqual([]);
  });

  it('hold pauses the timer; release restarts it at about 4s', () => {
    const id = ui.toast('알림');
    vi.advanceTimersByTime(3000);
    ui.hold(id);
    vi.advanceTimersByTime(30_000);
    expect(ids()).toEqual([id]);
    ui.release(id);
    vi.advanceTimersByTime(3900);
    expect(ids()).toEqual([id]);
    vi.advanceTimersByTime(200);
    expect(ui.toasts).toEqual([]);
  });

  it('release of a sticky toast does not arm a timer; MAX_TOASTS still applies', () => {
    const run = () => {};
    const a = ui.showError('a', { label: '다시 시도', run });
    ui.hold(a);
    ui.release(a);
    vi.advanceTimersByTime(60_000);
    expect(ids()).toEqual([a]);
    const b = ui.showError('b', { label: '다시 시도', run });
    const c = ui.showError('c', { label: '다시 시도', run });
    const d = ui.showError('d', { label: '다시 시도', run });
    expect(ids()).toEqual([b, c, d]);
    // The same text replaces the old toast.
    const d2 = ui.showError('d', { label: '다시 시도', run });
    expect(ids()).toEqual([b, c, d2]);
  });

  it('moves keyboard focus from a removed toast to the composer', () => {
    const id = ui.toast('알림', { action: { label: '열기', run: () => {} } });
    document.body.innerHTML = `<textarea data-composer></textarea><div data-toast="${id}"><button>열기</button></div>`;
    const btn = document.querySelector('button')!;
    btn.focus();
    const matches = btn.matches.bind(btn);
    vi.spyOn(btn, 'matches').mockImplementation((sel: string) => (sel === ':focus-visible' ? true : matches(sel)));
    ui.dismiss(id);
    expect(document.activeElement).toBe(document.querySelector('textarea'));
  });

  it('in an open modal dialog, keyboard focus stays in the dialog (the composer is inert)', () => {
    const id = ui.showError('저장하지 못했습니다');
    document.body.innerHTML = `<textarea data-composer></textarea><dialog open><textarea id="field"></textarea><div data-toast="${id}"><button id="x">닫기</button></div></dialog>`;
    const field = document.getElementById('field')!;
    field.getClientRects = () => [{}] as unknown as DOMRectList; // jsdom lays nothing out
    const btn = document.getElementById('x')!;
    btn.focus();
    const matches = btn.matches.bind(btn);
    vi.spyOn(btn, 'matches').mockImplementation((sel: string) => (sel === ':focus-visible' ? true : matches(sel)));
    ui.dismiss(id);
    expect(document.activeElement).toBe(field);

    // Nothing else to focus there: the dialog itself.
    const id2 = ui.showError('또 실패했습니다');
    document.body.innerHTML = `<textarea data-composer></textarea><dialog open><div data-toast="${id2}"><button id="y">닫기</button></div></dialog>`;
    const btn2 = document.getElementById('y')!;
    btn2.focus();
    const matches2 = btn2.matches.bind(btn2);
    vi.spyOn(btn2, 'matches').mockImplementation((sel: string) => (sel === ':focus-visible' ? true : matches2(sel)));
    ui.dismiss(id2);
    expect(document.activeElement).toBe(document.querySelector('dialog'));
  });

  it('unstick: a sticky toast expires like a timed one (held: after release)', () => {
    const run = () => {};
    const a = ui.showError('a', { label: '다시 시도', run });
    const b = ui.showError('b', { label: '다시 시도', run });
    ui.hold(b);
    ui.unstick(a);
    ui.unstick(b);
    vi.advanceTimersByTime(12_001);
    expect(ids()).toEqual([b]);
    ui.release(b);
    vi.advanceTimersByTime(4001);
    expect(ui.toasts).toEqual([]);
  });

  it('a tap (no visible focus) does not focus the composer', () => {
    const id = ui.toast('알림');
    document.body.innerHTML = `<textarea data-composer></textarea><div data-toast="${id}"><button>x</button></div>`;
    const btn = document.querySelector('button')!;
    btn.focus();
    vi.spyOn(btn, 'matches').mockReturnValue(false);
    ui.dismiss(id);
    expect(document.activeElement).not.toBe(document.querySelector('textarea'));
  });
});
