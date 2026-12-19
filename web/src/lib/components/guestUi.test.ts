// Guest mode in the shared components (design 8.2): no owner-only controls,
// the quota indicator, and a composer that is blocked by the link's limits.
import '../../test/setupDom';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { flushSync, mount, unmount, type Component } from 'svelte';
import Composer from './Composer.svelte';
import QuotaIndicator from './QuotaIndicator.svelte';
import ChatPage from './ChatPage.svelte';
import ConversationItem from './ConversationItem.svelte';
import MessageItem from './MessageItem.svelte';
import GuestTerminal from './GuestTerminal.svelte';
import ModelSelector from './ModelSelector.svelte';
import ToolsPopover from './ToolsPopover.svelte';
import { mode } from '../mode.svelte';
import { chat } from '../state/chat.svelte';
import { models } from '../state/models.svelte';
import type { GuestPolicyView, Quota } from '../share/types';
import type { Conversation, Message } from '../types';

const policy = (over: Partial<GuestPolicyView> = {}): GuestPolicyView => ({
  guest_can_choose_model: false, regenerate: false, edit: false, delete_conversations: false,
  max_message_chars: 50, max_attachments_per_message: 5, max_output_tokens: 4096,
  features: { attachments: true, attachment_types: ['image'], web_search: true, web_fetch: false, code_execution: false, show_thinking: true, max_effort: 'high' },
  ...over,
});
const quota = (over: Partial<Quota> = {}): Quota => ({
  session: { turns: { used: 30, limit: 40 }, output_tokens: { used: 100, limit: 60000 } },
  link: { turns: { used: 100, limit: 200 }, output_tokens: { used: 250000, limit: 300000 } },
  expires_at: new Date(Date.now() + 3 * 86400_000 + 60_000).toISOString(),
  exhausted: null,
  ...over,
});
const conv: Conversation = { id: '00000000-0000-4000-8000-000000000009', title: 't', provider: 'anthropic', model: 'haiku', system_prompt: '', created_at: '2026-10-26T00:00:00Z', updated_at: '2026-10-26T00:00:00Z' };
const msg = (role: 'user' | 'assistant'): Message => ({
  id: role === 'user' ? 'u1' : 'a1', conversation_id: conv.id, parent_id: null, role, content: 'x', provider: 'anthropic', model: 'haiku',
  status: 'complete', error: '', input_tokens: null, output_tokens: null, created_at: '2026-10-26T00:00:00Z', updated_at: '2026-10-26T00:00:00Z',
});

let target: HTMLElement;
let comps: ReturnType<typeof mount>[] = [];
const render = (C: unknown, props: Record<string, unknown> = {}) => {
  const c = mount(C as Component<Record<string, unknown>>, { target, props });
  comps.push(c);
  flushSync();
  return c;
};
const $ = (sel: string) => target.querySelector(sel);
const text = () => target.textContent ?? '';

function setModels() {
  models.providers = [
    {
      id: 'anthropic',
      name: 'Claude',
      models: [{ id: 'haiku', name: 'Haiku', caps: { images: true, pdf: false, gif: false, thinking_display: true, efforts: [], web_search: true, web_fetch: false, code_execution: false } }],
    },
    {
      id: 'google-aistudio',
      name: 'Gemini',
      models: [{ id: 'flash', name: 'Flash', caps: { images: true, pdf: true, gif: false, thinking_display: true, efforts: [], web_search: false, web_fetch: false, code_execution: false } }],
    },
  ];
  models.defaultProvider = 'anthropic';
  models.defaultModel = 'haiku';
  models.loaded = true;
  models.error = '';
}

beforeEach(() => {
  target = document.createElement('div');
  document.body.appendChild(target);
  setModels();
  chat.openDraft();
});
afterEach(() => {
  for (const c of comps) unmount(c);
  comps = [];
  target.remove();
  mode.setGuest('');
  mode.policy = null;
  mode.quota = null;
  mode.rateLimitedUntil = 0;
  mode.welcome = '';
  chat.current.draftText = '';
});

function guestMode(p = policy(), q = quota()) {
  mode.setGuest('abcdefghijk2');
  mode.policy = p;
  mode.quota = q;
}

describe('owner vs guest controls', () => {
  it('the composer has the system prompt button only for the owner', () => {
    render(Composer);
    expect($('[data-system-prompt-button]')).not.toBeNull();
    for (const c of comps) unmount(c);
    comps = [];
    guestMode();
    render(Composer);
    expect($('[data-system-prompt-button]')).toBeNull();
  });

  it('the header menu has no system prompt entry and no delete when the policy forbids it', () => {
    guestMode();
    chat.current.conversation = { ...conv };
    chat.current.id = conv.id;
    render(ChatPage);
    (target.querySelector('[aria-label="대화 메뉴"]') as HTMLButtonElement).click();
    flushSync();
    const items = [...target.querySelectorAll('[role=menuitem]')].map((e) => e.textContent?.trim());
    expect(items).toContain('이름 변경');
    expect(items).not.toContain('시스템 프롬프트');
    expect(items).not.toContain('삭제');
    chat.current.conversation = null;
    chat.current.id = '';
  });

  it('the sidebar item menu hides delete unless the policy allows it', () => {
    guestMode();
    render(ConversationItem, { conversation: conv, onRename: async () => {}, onDelete: () => {} });
    (target.querySelector('[aria-label="대화 메뉴"]') as HTMLButtonElement).click();
    flushSync();
    expect(text()).not.toContain('삭제');
    expect(($('a') as HTMLAnchorElement).getAttribute('href')).toBe(`/s/abcdefghijk2/c/${conv.id}`);
  });

  it('regenerate and edit follow the policy', () => {
    guestMode();
    render(MessageItem, { message: msg('assistant'), isLast: true, onRegenerate: () => {} });
    expect($('[aria-label="다시 생성"]')).toBeNull();
    for (const c of comps) unmount(c);
    comps = [];
    mode.policy = policy({ regenerate: true });
    render(MessageItem, { message: msg('assistant'), isLast: true, onRegenerate: () => {} });
    expect($('[aria-label="다시 생성"]')).not.toBeNull();
    // No "regenerate with another model" when the link fixes the model.
    expect($('[aria-label="다른 모델로 다시 생성"]')).toBeNull();
  });

  it('a fixed model is a label, not a menu', () => {
    guestMode();
    render(ModelSelector);
    expect($('[data-model-label]')?.textContent).toContain('Haiku');
    expect($('[data-model-selector]')).toBeNull();
  });

  it('guests see only enforceable tools; none (Gemini) hides the tools button', () => {
    guestMode();
    render(ToolsPopover);
    ($('[data-tools-button]') as HTMLButtonElement).click();
    flushSync();
    expect($('[data-toggle="web-search"]')).not.toBeNull();
    expect($('[data-toggle="web-fetch"]')).toBeNull();
    expect($('[data-code-section]')).toBeNull();
    for (const c of comps) unmount(c);
    comps = [];
    chat.draft.provider = 'google-aistudio';
    chat.draft.model = 'flash';
    mode.policy = policy({ guest_can_choose_model: true });
    render(ToolsPopover);
    expect($('[data-tools-button]')).toBeNull();
    chat.draft.provider = '';
    chat.draft.model = '';
  });
});

describe('guest composer limits', () => {
  it('exhausted quota disables the input and says why', () => {
    guestMode(policy(), quota({ exhausted: { scope: 'link', metric: 'turns' } }));
    render(Composer);
    const ta = $('textarea') as HTMLTextAreaElement;
    expect(ta.disabled).toBe(true);
    expect($('[data-guest-block]')?.textContent).toContain('이 링크의 대화 턴 한도를 모두 사용했습니다');
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('true');
  });

  it('the rate limit counts down and blocks sending', () => {
    guestMode();
    mode.rateLimitedUntil = Date.now() + 5000;
    chat.current.draftText = 'hello';
    render(Composer);
    expect($('[data-guest-block]')?.textContent).toMatch(/[45]초 후에 보낼 수 있습니다/);
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('true');
    expect(($('textarea') as HTMLTextAreaElement).disabled).toBe(false);
  });

  it('counts characters near the policy limit and blocks beyond it', () => {
    guestMode();
    chat.current.draftText = 'x'.repeat(45);
    render(Composer);
    expect($('[data-char-count]')?.textContent?.replace(/\s+/g, ' ').trim()).toBe('45 / 50');
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('false');
    chat.current.draftText = 'x'.repeat(51);
    flushSync();
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('true');
    expect($('[data-send-button]')?.getAttribute('data-tooltip')).toBe('메시지는 50자까지 보낼 수 있습니다');
  });

  it('no usable model blocks the composer', () => {
    guestMode();
    models.providers = [];
    render(Composer);
    expect($('[data-guest-block]')?.textContent).toContain('지금 사용할 수 있는 모델이 없습니다');
  });

  it('shows the welcome text as plain text on the empty chat', () => {
    guestMode();
    mode.welcome = '<b>안녕</b>\n둘째 줄';
    render(ChatPage);
    const w = $('[data-guest-welcome]')!;
    expect(w.textContent).toBe('<b>안녕</b>\n둘째 줄');
    expect(w.querySelector('b')).toBeNull();
  });
});

describe('QuotaIndicator', () => {
  it('shows remaining turns, a warning level past 80% and the time left', () => {
    guestMode();
    render(QuotaIndicator);
    const root = $('[data-quota-indicator]')!;
    expect($('[data-quota-turns]')?.textContent).toBe('10턴');
    expect(root.getAttribute('data-quota-level')).toBe('warn'); // link output 83%
    expect($('[data-quota-time]')?.textContent).toBe('3일');
    ($('[aria-haspopup="dialog"]') as HTMLButtonElement).click();
    flushSync();
    const pop = $('[data-quota-popover]')!;
    expect(pop.textContent).toContain('내 세션');
    expect(pop.textContent).toContain('이 링크 전체');
    expect(pop.textContent).toContain('30 / 40');
  });

  it('turns red with the reason when exhausted', () => {
    guestMode(policy(), quota({ exhausted: { scope: 'session', metric: 'turns' } }));
    render(QuotaIndicator);
    expect($('[data-quota-indicator]')?.getAttribute('data-quota-level')).toBe('danger');
    expect($('[data-quota-turns]')?.textContent).toBe('한도 소진');
  });
});

describe('GuestTerminal', () => {
  it.each([
    ['link_not_found', '링크를 찾을 수 없습니다'],
    ['link_expired', '만료된 링크입니다'],
    ['link_revoked', '사용이 중지된 링크입니다'],
    ['share_disabled', '지금은 공유를 사용할 수 없습니다'],
    ['share_unavailable', '공유를 사용할 수 없습니다'],
    ['session_revoked', '세션이 종료되었습니다'],
    ['guest_session_required', '처음 받은 링크를 다시 열어 주세요'],
    ['sessions_exhausted', '사용자 수 한도에 도달했습니다'],
  ])('%s explains the state without any login', (code, title) => {
    render(GuestTerminal, { code });
    expect($('h1')?.textContent).toBe(title);
    expect(text()).not.toMatch(/로그인|login/i);
    expect(target.querySelector('a[href]')).toBeNull();
  });

  it('in the Android app: app wording and the app sign-in, never for a retry', () => {
    mode.app = true;
    try {
      render(GuestTerminal, { code: 'guest_session_required' });
      expect($('h1')?.textContent).toBe('다시 로그인해 주세요');
      expect($('[data-app-sign-in]')?.textContent?.trim()).toBe('다시 로그인');
      for (const c of comps) unmount(c);
      comps = [];
      render(GuestTerminal, { code: 'session_revoked' });
      expect($('[data-app-sign-in]')?.textContent?.trim()).toBe('다른 계정으로 로그인');
      for (const c of comps) unmount(c);
      comps = [];
      render(GuestTerminal, { code: 'retry', retryIn: 3 });
      expect($('[data-app-sign-in]')).toBeNull();
    } finally {
      mode.app = false;
    }
  });

  it('shows the expiry time and a retry countdown', () => {
    render(GuestTerminal, { code: 'link_expired', detail: { expired_at: '2026-10-01T00:00:00Z' } });
    expect(text()).toContain('2026');
    for (const c of comps) unmount(c);
    comps = [];
    render(GuestTerminal, { code: 'retry', retryIn: 12 });
    const b = $('[data-guest-retry]') as HTMLButtonElement;
    expect(b.textContent).toContain('12초 후 다시 시도');
    expect(b.disabled).toBe(true);
  });
});
