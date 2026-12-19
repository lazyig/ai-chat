// Custom tooltips (instead of the native `title` tooltip): one shared
// element and document-level listeners, driven by data attributes so it
// works for Svelte markup and for HTML strings alike (markdown code-block
// buttons):
//
//   data-tooltip="새 대화"           text (\n breaks lines)
//   data-tooltip-kbd="Ctrl+Shift+O"  optional shortcut hint (Ctrl -> ⌘ on Apple)
//   data-tooltip-side="bottom"       preferred side (top by default; flips to fit)
//
// Visual tooltip: shows after a hover delay (instant while "warm", see
// createDelay) or on keyboard focus (:focus-visible, not on a mouse click),
// never on touch. The hovered and the focused anchor are tracked apart: the
// hovered one wins, and when hover ends the focused one's tooltip returns.
// The tooltip itself can be hovered (a short close delay bridges the gap,
// WCAG 1.4.13). Escape dismisses only the tooltip (the key is consumed, one
// layer at a time); pointerdown/click, scrolling a container holding the
// anchor and resizing dismiss it too. While visible it follows the anchor
// every frame and hides when the anchor is removed, hidden, inert, disabled,
// or opens its popup (aria-haspopup + aria-expanded). It is a manual
// popover, so it renders in the top layer above menus, the drawer and modal
// dialogs.
//
// Accessibility does not depend on the delayed display: when the text adds
// to the anchor's label, the anchor permanently gets aria-describedby
// pointing at a hidden role="tooltip" description element (kept in sync by a
// MutationObserver). The visual tooltip is aria-hidden.
import { addsDescription, computePosition, createDelay, formatShortcut, type Side } from './tooltipCore';

const SELECTOR = '[data-tooltip]';
/** Grace period for moving from the anchor onto its tooltip. */
const CLOSE_DELAY = 120;
const uid = Math.random().toString(36).slice(2, 10);

let tip: HTMLDivElement | null = null;
let textEl: HTMLSpanElement;
let kbdEl: HTMLSpanElement;
/** Anchor under the pointer / with keyboard focus (focus-visible). */
let hoverEl: HTMLElement | null = null;
let focusEl: HTMLElement | null = null;
/** Anchor whose tooltip is pending or visible. */
let current: HTMLElement | null = null;
let shown = false;
/** Dismissed (click, Escape, scroll): hidden until the pointer leaves / focus moves. */
let dismissedHover: HTMLElement | null = null;
let dismissedFocus: HTMLElement | null = null;
let closeTimer: ReturnType<typeof setTimeout> | undefined;
let loop = 0;
let lastEscape = -Infinity;
let shownText = '';
let shownKbd = '';
const delay = createDelay();
const apple = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);

function usable(el: HTMLElement): boolean {
  if (!el.dataset.tooltip?.trim() || el.matches(':disabled')) return false;
  // An open popup (menu, popover) covers the tooltip's place; a disclosure
  // (aria-expanded without aria-haspopup) keeps its "접기" tooltip.
  const popup = el.getAttribute('aria-haspopup');
  return !(popup && popup !== 'false' && el.getAttribute('aria-expanded') === 'true');
}

function visible(el: HTMLElement): boolean {
  if (!el.isConnected || el.closest('[inert]')) return false;
  if (typeof el.checkVisibility === 'function' && !el.checkVisibility({ visibilityProperty: true })) return false;
  if (el.closest('[hidden]')) return false;
  const r = el.getBoundingClientRect();
  return r.width > 0 || r.height > 0;
}

function focusVisible(el: Element): boolean {
  try {
    return el.matches(':focus-visible');
  } catch {
    return true;
  }
}

function labelOf(el: HTMLElement): string {
  const label = el.getAttribute('aria-label');
  if (label) return label;
  const ids = el.getAttribute('aria-labelledby');
  if (ids) return ids.split(/\s+/).map((id) => document.getElementById(id)?.textContent ?? '').join(' ');
  return el.textContent ?? '';
}

const frame = (cb: () => void) => (typeof requestAnimationFrame === 'function' ? requestAnimationFrame(cb) : setTimeout(cb, 16));

// ---- Persistent descriptions ----

const descs = new Map<HTMLElement, HTMLSpanElement>();
let descCount = 0;
let descObserver: MutationObserver | null = null;

function tokens(el: HTMLElement): string[] {
  return (el.getAttribute('aria-describedby') ?? '').split(/\s+/).filter(Boolean);
}

/** The hidden container next to the anchor (inside its dialog, if any, so it is not inert). */
function descRoot(el: HTMLElement): HTMLElement {
  const host = el.closest('dialog') ?? document.body;
  let root = host.querySelector<HTMLElement>(':scope > [data-tooltip-descs]');
  if (!root) {
    root = document.createElement('div');
    root.hidden = true;
    root.setAttribute('data-tooltip-descs', '');
    host.appendChild(root);
  }
  return root;
}

function dropDesc(el: HTMLElement) {
  const d = descs.get(el);
  if (!d) return;
  const rest = tokens(el).filter((t) => t !== d.id);
  if (rest.length) el.setAttribute('aria-describedby', rest.join(' '));
  else el.removeAttribute('aria-describedby');
  d.remove();
  descs.delete(el);
}

/** Links (or unlinks) the anchor's description: only text the label does not already say. */
function syncDesc(el: HTMLElement) {
  const text = el.dataset.tooltip?.trim() ?? '';
  if (!text || !addsDescription(text, labelOf(el))) return dropDesc(el);
  let d = descs.get(el);
  if (!d) {
    d = document.createElement('span');
    d.id = `tt-${uid}-${++descCount}`;
    d.setAttribute('role', 'tooltip');
    descs.set(el, d);
  }
  if (!d.isConnected) descRoot(el).appendChild(d);
  if (d.textContent !== text) d.textContent = text;
  const ids = tokens(el);
  if (!ids.includes(d.id)) el.setAttribute('aria-describedby', [...ids, d.id].join(' '));
}

function sweepDescs() {
  for (const [el, d] of descs) {
    if (!el.isConnected) {
      d.remove();
      descs.delete(el);
    }
  }
}

function watchDescs() {
  for (const el of document.querySelectorAll<HTMLElement>(SELECTOR)) syncDesc(el);
  descObserver = new MutationObserver((records) => {
    let removed = false;
    for (const r of records) {
      if (r.type === 'attributes') {
        const el = r.target as HTMLElement;
        if (el.matches(SELECTOR) || descs.has(el)) syncDesc(el);
        continue;
      }
      if (r.removedNodes.length) removed = true;
      for (const n of r.addedNodes) {
        if (!(n instanceof HTMLElement)) continue;
        if (n.matches(SELECTOR)) syncDesc(n);
        for (const el of n.querySelectorAll<HTMLElement>(SELECTOR)) syncDesc(el);
      }
    }
    if (removed) sweepDescs();
  });
  descObserver.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['data-tooltip', 'aria-label'] });
}

// ---- Visual tooltip ----

function ensureTip(): HTMLDivElement {
  if (tip) return tip;
  tip = document.createElement('div');
  tip.className = 'app-tooltip';
  // The anchors carry the description (syncDesc); this is the visual copy.
  tip.setAttribute('aria-hidden', 'true');
  tip.setAttribute('popover', 'manual');
  tip.hidden = true;
  textEl = document.createElement('span');
  kbdEl = document.createElement('span');
  kbdEl.className = 'app-tooltip-kbd';
  const arrow = document.createElement('span');
  arrow.className = 'app-tooltip-arrow';
  tip.append(arrow, textEl, kbdEl);
  return tip;
}

function popover(el: HTMLElement, open: boolean) {
  if (typeof el.showPopover !== 'function') return;
  try {
    if (open && !el.matches(':popover-open')) el.showPopover();
    else if (!open && el.matches(':popover-open')) el.hidePopover();
  } catch {
    /* not connected / unsupported: the fixed position still works */
  }
}

function place(el: HTMLElement, t: HTMLDivElement) {
  t.style.left = '0px';
  t.style.top = '0px';
  const size = t.getBoundingClientRect();
  const view = { width: document.documentElement.clientWidth || window.innerWidth, height: window.innerHeight };
  const side = (el.dataset.tooltipSide as Side | undefined) ?? 'top';
  const pos = computePosition(el.getBoundingClientRect(), size, view, { side });
  t.style.left = pos.left + 'px';
  t.style.top = pos.top + 'px';
  t.style.setProperty('--tooltip-arrow', pos.arrow + 'px');
  t.dataset.side = pos.side;
}

/** Writes the anchor's text into the tooltip; returns whether it changed. */
function fill(el: HTMLElement): boolean {
  const text = el.dataset.tooltip?.trim() ?? '';
  const kbd = el.dataset.tooltipKbd?.trim() ?? '';
  if (text === shownText && kbd === shownKbd) return false;
  shownText = text;
  shownKbd = kbd;
  textEl.textContent = text;
  kbdEl.textContent = kbd ? formatShortcut(kbd, apple) : '';
  kbdEl.hidden = !kbd;
  return true;
}

function show(instant: boolean) {
  const el = current;
  if (!el || !usable(el) || !visible(el)) {
    current = null;
    return;
  }
  const t = ensureTip();
  const parent = el.closest('dialog[open]') ?? document.body;
  if (t.parentNode !== parent) {
    popover(t, false);
    parent.appendChild(t);
  }
  shownText = shownKbd = '';
  fill(el);
  t.removeAttribute('data-anim');
  t.hidden = false;
  popover(t, true); // re-entering the top layer puts it above a dialog opened since
  place(el, t);
  if (!instant) t.setAttribute('data-anim', '');
  shown = true;
  delay.shown();
  track(el);
}

/** While visible: follow the anchor's geometry and text, hide when it goes away. */
function track(el: HTMLElement) {
  const id = ++loop;
  let last = '';
  const step = () => {
    if (id !== loop || !shown || current !== el || !tip) return;
    if (!usable(el) || !visible(el)) return dismiss();
    const r = el.getBoundingClientRect();
    const key = `${r.left},${r.top},${r.width},${r.height},${window.innerWidth},${window.innerHeight}`;
    if (fill(el) || key !== last) place(el, tip);
    last = key;
    frame(step);
  };
  frame(step);
}

function hideVisual() {
  clearTimeout(closeTimer);
  delay.hidden();
  loop++;
  if (shown && tip) {
    popover(tip, false);
    tip.hidden = true;
    tip.removeAttribute('data-anim');
  }
  shown = false;
  current = null;
}

function wanted(): HTMLElement | null {
  if (hoverEl && hoverEl !== dismissedHover && hoverEl.isConnected && usable(hoverEl)) return hoverEl;
  if (focusEl && focusEl !== dismissedFocus && focusEl.isConnected && usable(focusEl)) return focusEl;
  return null;
}

function update() {
  const want = wanted();
  if (want === current) return;
  hideVisual();
  current = want;
  if (want) delay.request(show);
}

/** Explicit dismissal: hides it for the current anchors and ends the warm-up. */
function dismiss() {
  if (hoverEl) dismissedHover = hoverEl;
  if (focusEl) dismissedFocus = focusEl;
  hideVisual();
  delay.cool();
}

function endHover() {
  if (dismissedHover === hoverEl) dismissedHover = null;
  hoverEl = null;
  update();
}

// ---- Listeners ----

function onPointerOver(e: PointerEvent) {
  if (e.pointerType === 'touch') return; // a tap would show it over the click
  const t = e.target as Node;
  if (tip && tip.contains(t)) {
    clearTimeout(closeTimer); // onto the tooltip: keep it
    return;
  }
  const el = e.target instanceof Element ? e.target.closest<HTMLElement>(SELECTOR) : null;
  if (!el || el === hoverEl) {
    if (el) clearTimeout(closeTimer);
    return;
  }
  clearTimeout(closeTimer);
  if (dismissedHover && !dismissedHover.contains(t)) dismissedHover = null;
  hoverEl = el;
  update();
}

function onPointerOut(e: PointerEvent) {
  if (e.pointerType === 'touch' || !hoverEl) return;
  const from = e.target as Node;
  const to = e.relatedTarget as Node | null;
  const onTip = (n: Node | null) => !!n && !!tip && shown && current === hoverEl && tip.contains(n);
  if (!hoverEl.contains(from) && !onTip(from)) return;
  if (to && (hoverEl.contains(to) || onTip(to))) return;
  clearTimeout(closeTimer);
  if (shown && current === hoverEl) closeTimer = setTimeout(endHover, CLOSE_DELAY);
  else endHover();
}

function onFocusIn(e: FocusEvent) {
  const el = e.target;
  if (!(el instanceof HTMLElement) || !el.matches(SELECTOR)) return;
  // Focus returning to a menu trigger after Escape closed the menu.
  if (performance.now() - lastEscape < 150) return;
  if (!focusVisible(el)) return;
  focusEl = el;
  update();
}

function onFocusOut(e: FocusEvent) {
  if (dismissedFocus === e.target) dismissedFocus = null;
  if (focusEl === e.target) {
    focusEl = null;
    update();
  }
}

function onKeyDown(e: KeyboardEvent) {
  if (e.key !== 'Escape' || e.isComposing) return;
  lastEscape = performance.now();
  if (shown) {
    // Only the tooltip closes: not the dialog, menu, drawer or generation.
    e.preventDefault();
    e.stopImmediatePropagation();
    dismiss();
  } else if (current) dismiss();
}

function onScroll(e: Event) {
  if (!current) return;
  const t = e.target;
  if (t === document || (t instanceof Node && t.contains(current))) dismiss();
}

function onDismiss() {
  if (current) dismiss();
}

function onHide() {
  if (current) hideVisual();
}

/** Installs the document listeners; returns the uninstall function. */
export function installTooltips(): () => void {
  const opts = { capture: true };
  const passive = { capture: true, passive: true };
  document.addEventListener('pointerover', onPointerOver, passive);
  document.addEventListener('pointerout', onPointerOut, passive);
  document.addEventListener('focusin', onFocusIn, opts);
  document.addEventListener('focusout', onFocusOut, opts);
  document.addEventListener('pointerdown', onDismiss, passive);
  document.addEventListener('click', onDismiss, opts);
  document.addEventListener('keydown', onKeyDown, opts);
  document.addEventListener('scroll', onScroll, passive);
  document.addEventListener('visibilitychange', onHide);
  window.addEventListener('resize', onDismiss);
  window.addEventListener('blur', onHide);
  watchDescs();
  return () => {
    hideVisual();
    hoverEl = focusEl = dismissedHover = dismissedFocus = null;
    lastEscape = -Infinity;
    tip?.remove();
    tip = null;
    descObserver?.disconnect();
    descObserver = null;
    for (const el of [...descs.keys()]) dropDesc(el);
    document.querySelectorAll('[data-tooltip-descs]').forEach((n) => n.remove());
    document.removeEventListener('pointerover', onPointerOver, passive);
    document.removeEventListener('pointerout', onPointerOut, passive);
    document.removeEventListener('focusin', onFocusIn, opts);
    document.removeEventListener('focusout', onFocusOut, opts);
    document.removeEventListener('pointerdown', onDismiss, passive);
    document.removeEventListener('click', onDismiss, opts);
    document.removeEventListener('keydown', onKeyDown, opts);
    document.removeEventListener('scroll', onScroll, passive);
    document.removeEventListener('visibilitychange', onHide);
    window.removeEventListener('resize', onDismiss);
    window.removeEventListener('blur', onHide);
  };
}
