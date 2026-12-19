// "답변 처음으로": long answers in the transcript ([data-scroller]) and a
// jump to where they start (the prompt above them, else their top). Also the
// geometry of a sent prompt pinned to the top while its answer streams in.

/** Gap above a prompt scrolled to the top (a sent prompt, "답변 처음으로"). */
export const PIN_TOP = 16;

/** The transcript scroller around `el`. */
export const scrollerOf = (el: Element) => el.closest<HTMLElement>('[data-scroller]');

/** An answer worth a jump: taller than 1.5 viewports of the scroller. */
export const isTallAnswer = (el: HTMLElement, scroller: HTMLElement) => el.offsetHeight > scroller.clientHeight * 1.5;

/**
 * Scrolls so the prompt of answer `el` (the user row right above its
 * [data-message-id] row) or else the answer itself is at the top, and puts
 * the keyboard focus on the answer (it has tabindex=-1) without scrolling.
 */
export function scrollToAnswerStart(el: HTMLElement) {
  const scroller = scrollerOf(el);
  if (!scroller) return;
  const row = el.closest<HTMLElement>('[data-message-id]') ?? el;
  const prev = row.previousElementSibling as HTMLElement | null;
  const target = prev?.dataset.role === 'user' ? prev : row;
  const top = scroller.scrollTop + target.getBoundingClientRect().top - scroller.getBoundingClientRect().top - PIN_TOP;
  scroller.scrollTo({ top: Math.max(0, top), behavior: 'instant' });
  const answer = el.matches('[data-answer]') ? el : el.querySelector<HTMLElement>('[data-answer]');
  answer?.focus({ preventScroll: true });
}

/** Room kept for the answer below a prompt too tall to fit above it: */
const answerRoom = (viewport: number) => Math.min(200, viewport / 3);

/**
 * A sent prompt pinned to the top of the scroller (`viewport` = its
 * clientHeight), the answer row right below it (`gap`), then the column's
 * bottom padding. `space` is the answer row's min-height that lets the
 * prompt reach the top however short the answer still is (an exact fill:
 * the pinned position is the end of the scroll range). `offset` scrolls a
 * prompt too tall for that further, so its end and the start of the answer
 * stay visible (the answer gets `answerRoom` at the bottom).
 */
export function pinLayout(o: { viewport: number; prompt: number; gap: number; padBottom: number; top?: number }) {
  const top = o.top ?? PIN_TOP;
  const room = answerRoom(o.viewport);
  const offset = Math.max(0, top + o.prompt + o.gap - (o.viewport - room));
  const space = Math.max(0, o.viewport - top - o.prompt - o.gap - o.padBottom, room - o.padBottom);
  return { space: Math.ceil(space), offset: Math.round(offset) };
}
