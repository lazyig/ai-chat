// Shell UX: toasts (Esc on a focused toast, below the banner), the sidebar
// search (a second Esc leaves it without stopping a generation, typing
// starts the results at the top), the header after a 404 and the recent list
// on the home screen.
import '../../test/setupDom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount, type Component } from 'svelte';
import Toast from './ui/Toast.svelte';
import Sidebar from './Sidebar.svelte';
import ChatPage from './ChatPage.svelte';
import { ui } from '../state/ui.svelte';
import { chat } from '../state/chat.svelte';
import { conversations } from '../state/conversations.svelte';
import type { Conversation } from '../types';

const conv = (id: string, title: string): Conversation => ({
  id, title, provider: 'anthropic', model: 'haiku', system_prompt: '', created_at: new Date().toISOString(), updated_at: new Date().toISOString(),
});

let target: HTMLElement;
let comps: ReturnType<typeof mount>[] = [];
const render = (C: unknown, props: Record<string, unknown> = {}) => {
  const c = mount(C as Component<Record<string, unknown>>, { target, props });
  comps.push(c);
  flushSync();
  return c;
};
const $ = <T extends Element = HTMLElement>(sel: string) => target.querySelector<T>(sel);
const key = (el: Element, k: string) => {
  const e = new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true });
  el.dispatchEvent(e);
  flushSync();
  return e;
};

beforeEach(() => {
  target = document.createElement('div');
  document.body.appendChild(target);
});
afterEach(() => {
  for (const c of comps) unmount(c);
  comps = [];
  target.remove();
  for (const t of ui.toasts) ui.dismiss(t.id);
  vi.useRealTimers();
});

describe('toasts', () => {
  it('Esc on a focused toast closes it (and is not passed on)', () => {
    render(Toast);
    ui.showError('저장하지 못했습니다', { label: '다시 시도', run: () => {} });
    flushSync();
    const btn = $<HTMLButtonElement>('[data-toast] button')!;
    btn.focus();
    const e = key(btn, 'Escape');
    expect(e.defaultPrevented).toBe(true);
    expect(ui.toasts).toEqual([]);
    expect($('[data-toast]')).toBeNull();
  });

  it('start below the banner when one is shown', () => {
    render(Toast, { bannerHeight: 54 });
    expect($('[role=status][aria-live]')!.style.top).toBe('calc(54px + 3.75rem)');
  });

  it('are at the top without a banner (not over the composer)', () => {
    render(Toast);
    const stack = $('[role=status][aria-live]')!;
    expect(stack.style.top).toBe('');
    expect(stack.className).toContain('top-[calc(env(safe-area-inset-top)+3.75rem)]');
    expect(stack.className).not.toContain('bottom-');
  });
});

describe('sidebar search', () => {
  beforeEach(() => {
    ui.isMobile = false;
    conversations.items = Array.from({ length: 30 }, (_, i) => conv(`00000000-0000-4000-8000-0000000000${String(i).padStart(2, '0')}`, `대화 ${i}`));
    conversations.loaded = true;
  });
  afterEach(() => {
    conversations.items = [];
    conversations.loaded = false;
    ui.drawerOpen = false;
  });

  it('Esc clears, a second Esc leaves the search without reaching the global handler', () => {
    render(Sidebar);
    const input = $<HTMLInputElement>('input[data-sidebar-search]')!;
    input.focus();
    input.value = '대화';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    const first = key(input, 'Escape');
    expect(first.defaultPrevented).toBe(true);
    expect(input.value).toBe('');
    expect(document.activeElement).toBe(input);
    const second = key(input, 'Escape');
    expect(second.defaultPrevented).toBe(true); // ChatLayout: no chat.stop()
    expect(document.activeElement).not.toBe(input);
  });

  it('in the mobile drawer a second Esc is left to the drawer', () => {
    ui.isMobile = true;
    render(Sidebar);
    const input = $<HTMLInputElement>('input[data-sidebar-search]')!;
    input.focus();
    expect(key(input, 'Escape').defaultPrevented).toBe(false);
  });

  it('typing a query starts the results at the top', () => {
    render(Sidebar);
    const list = $('nav .overflow-y-auto')!;
    list.scrollTop = 500;
    const input = $<HTMLInputElement>('input[data-sidebar-search]')!;
    input.value = '1';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(list.scrollTop).toBe(0);
  });
});

describe('chat page', () => {
  afterEach(() => {
    chat.current.conversation = null;
    chat.current.notFound = false;
    chat.current.id = '';
    conversations.items = [];
  });

  it('shows no title once the open conversation turned out deleted', () => {
    const c = conv('00000000-0000-4000-8000-0000000000aa', '지워진 대화');
    chat.current.id = c.id;
    chat.current.conversation = c; // kept by a resync that got a 404
    chat.current.notFound = true;
    render(ChatPage);
    expect($('header h1')!.textContent).toBe('');
    expect($('[data-not-found]')).not.toBeNull();
  });

  it('hangs the recent list below the composer, out of the centred flow', () => {
    chat.openDraft();
    conversations.items = [conv('00000000-0000-4000-8000-0000000000ab', '최근 하나')];
    render(ChatPage);
    const nav = $('nav[data-recent]')!;
    expect(nav.className).toContain('absolute');
    expect(nav.className).toContain('top-full');
    expect(nav.parentElement!.className).toContain('relative');
    expect(nav.parentElement!.querySelector('textarea[data-composer]')).not.toBeNull();
  });
});
