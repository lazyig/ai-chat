// The guest name button invites setting a name instead of reading like
// missing data, and names the current one for screen readers.
import '../../test/setupDom';
import { afterEach, describe, expect, it } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import GuestFooter from './GuestFooter.svelte';
import { guest } from '../state/guest.svelte';
import type { GuestSession } from '../share/types';

let comp: ReturnType<typeof mount> | undefined;
afterEach(() => {
  if (comp) unmount(comp);
  comp = undefined;
  guest.session = null;
  document.body.innerHTML = '';
});

function render(display_name: string) {
  guest.session = { display_name } as GuestSession;
  const target = document.createElement('div');
  document.body.appendChild(target);
  comp = mount(GuestFooter, { target });
  flushSync();
  return target.querySelector('[data-guest-name]') as HTMLButtonElement;
}

describe('GuestFooter name button', () => {
  it('reads 이름 설정 when no name is set', () => {
    const b = render('');
    expect(b.textContent?.trim()).toBe('이름 설정');
    expect(b.getAttribute('data-tooltip')).toBe('링크 소유자에게만 보입니다');
    expect(b.hasAttribute('aria-label')).toBe(false);
  });

  it('shows the name, labelled as the display name', () => {
    const b = render('홍길동');
    expect(b.textContent?.trim()).toBe('홍길동');
    expect(b.getAttribute('aria-label')).toBe('표시 이름: 홍길동');
  });
});

describe('GuestFooter in the Android app', () => {
  it('signs out of the device and goes back to the app sign-in', async () => {
    const { mode } = await import('../mode.svelte');
    mode.app = true;
    const calls: string[] = [];
    const leave = guest.leave;
    guest.leave = async () => void calls.push('leave');
    const href = Object.getOwnPropertyDescriptor(window, 'location')!;
    const loc = { href: 'https://chat.example/s/abcdefghijk2' };
    Object.defineProperty(window, 'location', { configurable: true, value: loc });
    try {
      render('');
      const b = document.querySelector('[data-guest-leave]') as HTMLButtonElement;
      expect(b.getAttribute('aria-label')).toBe('로그아웃');
      b.click();
      flushSync();
      const confirm = [...document.querySelectorAll('button')].find((x) => x.textContent?.trim() === '로그아웃' && x !== b)!;
      expect(document.body.textContent).toContain('다시 로그인하면 지금까지의 대화가 그대로 보입니다');
      confirm.click();
      await new Promise((r) => setTimeout(r, 0));
      expect(calls).toEqual(['leave']);
      expect(loc.href).toBe('aichat-app://signed-out');
    } finally {
      Object.defineProperty(window, 'location', href);
      guest.leave = leave;
      mode.app = false;
    }
  });
});
