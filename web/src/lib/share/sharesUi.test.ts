// Owner share pages with fetch mocked: the policy form shows errors and
// warnings at their fields, a new link's URL is shown exactly once, rotate
// shows the new URL once, and templates prefill the link form (design 8.3).
import '../../test/setupDom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount, type Component } from 'svelte';
import { apiError, json, mockFetch, type Handler, type Req } from '../../test/fetchMock';
import PolicyForm from './PolicyForm.svelte';
import SecretUrlDialog from './SecretUrlDialog.svelte';
import SharesPage from './SharesPage.svelte';
import { defaultPolicy } from './policy';
import { models } from '../state/models.svelte';
import { router } from '../router.svelte';
import { ui } from '../state/ui.svelte';
import type { Link, Policy, Template } from './types';

const LINK_ID = '11111111-2222-4333-8444-555555555555';
const SECRET_PATH = '/s/abcdefghijk2#S3cr3t-S3cr3t-S3cr3t-S3cr3t-S3cr3t-S3cr3t-abc';
const ROTATED_PATH = '/s/abcdefghijk2#R0tated-R0tated-R0tated-R0tated-R0tated-R0t';
const model = { provider: 'anthropic', model: 'haiku' };

const link = (over: Partial<Link> = {}): Link => ({
  id: LINK_ID, public_id: 'abcdefghijk2', label: '스터디', note: '', state: 'active', template_id: null, policy: defaultPolicy(model), policy_version: 1,
  expires_at: null, revoked_at: null, purge_after: null, created_at: '2026-10-26T00:00:00Z', updated_at: '2026-10-26T00:00:00Z', last_used_at: null,
  quota: { link: { turns: { used: 3, limit: 200 }, output_tokens: { used: 10, limit: 300000 }, sessions: { used: 1, limit: 20 } }, expires_at: null, exhausted: null },
  ...over,
});
const template = (over: Partial<Template> = {}): Template => {
  const p = defaultPolicy(model);
  p.limits.link.turns = 77;
  p.welcome = '템플릿 환영';
  return { id: 'tpl-1', name: '수업용', description: '', policy: p, default_duration_seconds: 604800, created_at: '2026-10-01T00:00:00Z', updated_at: '2026-10-01T00:00:00Z', ...over };
};

let target: HTMLElement;
let comps: ReturnType<typeof mount>[] = [];
let log: Req[];
let setHandler: (h: Handler) => void;
const $ = (sel: string) => document.querySelector(sel);
const render = (C: unknown, props: Record<string, unknown> = {}) => {
  const c = mount(C as Component<Record<string, unknown>>, { target, props });
  comps.push(c);
  flushSync();
  return c;
};

function routes(over: Record<string, (req: Req) => Response> = {}): Handler {
  return (req) => {
    const key = `${req.method} ${req.url.split('?')[0]}`;
    if (over[key]) return over[key](req);
    switch (key) {
      case 'GET /api/share/settings':
        return json(200, { enabled: true });
      case 'GET /api/share/links':
        return json(200, { links: [], next_cursor: null });
      case 'GET /api/share/defaults':
        return json(200, { policy: defaultPolicy(model) });
      case 'GET /api/share/templates':
        return json(200, { templates: [template()] });
      case 'POST /api/share/policy/validate':
        return json(200, { policy: req.body?.policy, warnings: ['서버 경고: 허용 모델 전부에서 도구를 강제할 수 없습니다'] });
      case 'POST /api/share/links':
        return json(201, { link: link({ policy: req.body?.policy as Policy, label: String(req.body?.label ?? '') }), share_path: SECRET_PATH, warnings: [] });
      case `GET /api/share/links/${LINK_ID}`:
        return json(200, link());
      case `GET /api/share/links/${LINK_ID}/sessions`:
        return json(200, { sessions: [] });
      case `POST /api/share/links/${LINK_ID}/rotate`:
        return json(200, { link: link(), share_path: ROTATED_PATH });
      case 'GET /api/models':
        return json(200, { providers: [], default: model });
    }
    return json(404, { error: 'x', code: 'not_found' });
  };
}

beforeEach(() => {
  target = document.createElement('div');
  document.body.appendChild(target);
  models.providers = [{ id: 'anthropic', name: 'Claude', models: [{ id: 'haiku', name: 'Haiku' }, { id: 'sonnet', name: 'Sonnet' }] }];
  models.defaultProvider = 'anthropic';
  models.defaultModel = 'haiku';
  models.loaded = true;
  ui.toasts = [];
  const m = mockFetch(routes());
  log = m.requests;
  setHandler = m.set;
  history.replaceState(null, '', '/shares');
  router.route = { name: 'shares' };
});
afterEach(() => {
  for (const c of comps) unmount(c);
  comps = [];
  target.remove();
  document.body.innerHTML = '';
  vi.unstubAllGlobals();
});

const until = async (cond: () => boolean, ms = 3000) => {
  const t = Date.now();
  while (!cond()) {
    if (Date.now() - t > ms) throw new Error('timeout');
    await new Promise((r) => setTimeout(r, 10));
    flushSync();
  }
};
const click = (el: Element | null) => {
  if (!el) throw new Error('no element');
  (el as HTMLElement).click();
  flushSync();
};

describe('PolicyForm', () => {
  it('shows each issue next to its field and marks it invalid', () => {
    render(PolicyForm, {
      policy: defaultPolicy(model),
      issues: [
        { path: 'limits.link.turns', message: '1–1,000,000 사이여야 합니다' },
        { path: 'models.default', message: '기본 모델은 허용 모델 중 하나여야 합니다' },
        { path: 'features.web_fetch', message: '페이지 읽기는 웹 검색을 켜야 쓸 수 있습니다' },
      ],
    });
    const turns = $('[data-field="limits.link.turns"]') as HTMLInputElement;
    expect(turns.getAttribute('aria-invalid')).toBe('true');
    const err = document.getElementById(turns.getAttribute('aria-describedby')!);
    expect(err?.textContent).toBe('1–1,000,000 사이여야 합니다');
    expect(document.body.textContent).toContain('기본 모델은 허용 모델 중 하나여야 합니다');
    expect(document.body.textContent).toContain('페이지 읽기는 웹 검색을 켜야 쓸 수 있습니다');
    expect(($('[data-field="limits.link.input_tokens"]') as HTMLInputElement).getAttribute('aria-invalid')).toBe('false');
  });

  it('warns that the system prompt is not secret and lists live models', () => {
    render(PolicyForm, { policy: defaultPolicy(model) });
    expect(document.body.textContent).toContain('비밀을 넣지 마세요');
    expect($('[data-model-option="anthropic/haiku"]')).not.toBeNull();
    expect(($('[data-model-option="anthropic/haiku"]') as HTMLInputElement).checked).toBe(true);
    expect(($('[data-model-option="anthropic/sonnet"]') as HTMLInputElement).checked).toBe(false);
  });
});

describe('SecretUrlDialog', () => {
  const url = 'https://chat.example' + SECRET_PATH;
  const button = (text: string) => [...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === text) ?? null;

  it('shows the URL once with a warning; closing forgets it', () => {
    render(SecretUrlDialog, { url });
    const input = $('[data-secret-url]') as HTMLInputElement;
    expect(input.value).toBe(url);
    expect(document.body.textContent).toContain('한 번만');
    click(button('닫기'));
    click(button('그래도 닫기'));
    expect($('[data-secret-url]')).toBeNull();
    expect(document.body.innerHTML).not.toContain('S3cr3t');
  });

  it('asks before closing an uncopied URL (button, X, Escape, backdrop)', () => {
    render(SecretUrlDialog, { url });
    const dlg = $('dialog') as HTMLDialogElement;
    // Footer button.
    click(button('닫기'));
    expect($('[data-secret-confirm]')?.textContent).toContain('아직 복사하지 않았습니다');
    click(button('돌아가기'));
    expect($('[data-secret-confirm]')).toBeNull();
    // Dialog's X button.
    click($('dialog button[aria-label="닫기"]'));
    expect($('[data-secret-confirm]')).not.toBeNull();
    expect(dlg.open).toBe(true);
    click(button('돌아가기'));
    // Escape: the cancel event is vetoed.
    const esc = new Event('cancel', { cancelable: true });
    dlg.dispatchEvent(esc);
    flushSync();
    expect(esc.defaultPrevented).toBe(true);
    expect($('[data-secret-confirm]')).not.toBeNull();
    // Escape again while asking goes back.
    dlg.dispatchEvent(new Event('cancel', { cancelable: true }));
    flushSync();
    expect($('[data-secret-confirm]')).toBeNull();
    // Backdrop: a press that starts and ends on the dialog element.
    dlg.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }));
    click(dlg);
    expect($('[data-secret-confirm]')).not.toBeNull();
    expect(($('[data-secret-url]') as HTMLInputElement).value).toBe(url);
  });

  it('closes at once after a copy, and the footer says 완료', async () => {
    vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText: vi.fn(async () => {}) } });
    render(SecretUrlDialog, { url });
    click($('[data-copy-url]'));
    await until(() => !!button('완료'));
    expect(button('닫기')).toBeNull();
    click($('dialog button[aria-label="닫기"]'));
    expect($('[data-secret-url]')).toBeNull();
  });

  it('counts a manual copy from the text box', () => {
    render(SecretUrlDialog, { url });
    ($('[data-secret-url]') as HTMLElement).dispatchEvent(new Event('copy', { bubbles: true }));
    flushSync();
    expect(button('완료')).not.toBeNull();
  });

  it('offers native share when the browser has it; a cancelled share still asks', async () => {
    const share = vi.fn(async () => {});
    vi.stubGlobal('navigator', { ...navigator, share });
    render(SecretUrlDialog, { url });
    expect($('[data-share-url]')).not.toBeNull();
    share.mockRejectedValueOnce(new DOMException('cancel', 'AbortError'));
    click($('[data-share-url]'));
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
    expect(ui.toasts.length).toBe(0);
    expect(button('닫기')).not.toBeNull();
    click($('[data-share-url]'));
    await until(() => !!button('완료'));
    expect(share).toHaveBeenLastCalledWith({ url });
  });

  it('has no share button without navigator.share', () => {
    render(SecretUrlDialog, { url });
    expect($('[data-share-url]')).toBeNull();
  });
});

describe('SharesPage', () => {
  it('creates a link from a template (prefilled, editable) and shows its URL exactly once', async () => {
    render(SharesPage);
    await until(() => !!$('[data-new-link]'));
    click($('[data-new-link]'));
    await until(() => !!$('[data-source]') && !!$('[data-field="limits.link.turns"]'));
    // Defaults first.
    expect(($('[data-field="limits.link.turns"]') as HTMLInputElement).value).toBe('200');
    // Template prefill.
    const sel = $('[data-source]') as HTMLSelectElement;
    sel.value = 'tpl-1';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(($('[data-field="limits.link.turns"]') as HTMLInputElement).value).toBe('77');
    expect(($('[data-label]') as HTMLInputElement).value).toBe('수업용');
    expect(($('[data-expiry]') as HTMLSelectElement).value).toBe('7d');
    // Edit a field.
    const turns = $('[data-field="limits.link.turns"]') as HTMLInputElement;
    turns.value = '55';
    turns.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    // Server validation warnings appear (debounced).
    await until(() => !!$('[data-policy-warnings]'), 3000);
    expect($('[data-policy-warnings]')?.textContent).toContain('서버 경고');
    click($('[data-save]'));
    await until(() => !!$('[data-secret-url]'));
    const create = log.find((r) => r.method === 'POST' && r.url === '/api/share/links')!;
    expect(create.body).toMatchObject({ label: '수업용', template_id: 'tpl-1' });
    expect((create.body!.policy as Policy).limits.link.turns).toBe(55);
    expect((create.body!.policy as Policy).welcome).toBe('템플릿 환영');
    expect(typeof create.body!.expires_at).toBe('string');
    expect(create.headers['content-type']).toBe('application/json');
    expect(($('[data-secret-url]') as HTMLInputElement).value).toBe(location.origin + SECRET_PATH);
    // The secret is nowhere else on the page, in toasts or in the URL bar.
    const without = document.body.innerHTML.replace(($('[data-secret-url]') as HTMLInputElement).outerHTML, '');
    expect(without).not.toContain('S3cr3t');
    expect(ui.toasts.some((t) => t.text.includes('S3cr3t'))).toBe(false);
    expect(location.href).not.toContain('S3cr3t');
    // Close (confirming: it was never copied): gone for good (the detail page never has it).
    click([...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === '닫기') ?? null);
    click([...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === '그래도 닫기') ?? null);
    await until(() => !!$(`[data-link-detail="${LINK_ID}"]`));
    expect(document.body.innerHTML).not.toContain('S3cr3t');
    expect(location.pathname).toBe(`/shares/${LINK_ID}`);
  });

  it('app user: the email field only with the app sign-in; no address, devices on the detail page', async () => {
    const appLink = link({ app_email: 'person@example.com', app_bound: true });
    setHandler(
      routes({
        'GET /api/share/settings': () => json(200, { enabled: true, app_login: true }),
        'POST /api/share/links': (req) => json(201, { link: { ...appLink, label: String(req.body?.label ?? '') }, share_path: null, warnings: [] }),
        [`GET /api/share/links/${LINK_ID}`]: () => json(200, appLink),
        [`GET /api/share/links/${LINK_ID}/devices`]: () =>
          json(200, {
            devices: [
              { id: 'd1', label: 'Pixel 9', created_at: '2026-12-01T00:00:00Z', last_seen_at: '2026-12-01T00:00:00Z', expires_at: '2099-01-01T00:00:00Z', revoked_at: null },
            ],
          }),
        [`POST /api/share/links/${LINK_ID}/devices/d1/revoke`]: () =>
          json(200, { id: 'd1', label: 'Pixel 9', created_at: '2026-12-01T00:00:00Z', last_seen_at: '2026-12-01T00:00:00Z', expires_at: '2099-01-01T00:00:00Z', revoked_at: '2026-12-02T00:00:00Z' }),
      }),
    );
    render(SharesPage);
    await until(() => !!$('[data-new-link]'));
    click($('[data-new-link]'));
    await until(() => !!$('[data-app-email]'));
    const email = $('[data-app-email]') as HTMLInputElement;
    email.value = ' Person@Example.com ';
    email.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    click($('[data-save]'));
    await until(() => !!$(`[data-link-detail="${LINK_ID}"]`) && !!$('[data-app-user]'));
    expect(log.find((r) => r.method === 'POST' && r.url === '/api/share/links')?.body).toMatchObject({ app_email: 'Person@Example.com' });
    expect($('[data-secret-url]')).toBeNull();
    expect(ui.toasts.some((t) => t.text.includes('앱 사용자를 등록했습니다'))).toBe(true);
    expect($('[data-app-user]')?.textContent).toContain('person@example.com');
    expect($('[data-rotate]')).toBeNull();
    click([...document.querySelectorAll('[role="tab"]')].find((b) => b.textContent?.trim() === '기기') ?? null);
    await until(() => !!$('[data-device-list]'));
    expect($('[data-device-list]')?.textContent).toContain('Pixel 9');
    click([...document.querySelectorAll('[data-device-list] button')].find((b) => b.textContent?.trim() === '로그아웃') ?? null);
    await until(() => $('[data-device-list]')?.textContent?.includes('로그아웃됨') ?? false);
  });

  it('no app user field without the app sign-in', async () => {
    render(SharesPage);
    await until(() => !!$('[data-new-link]'));
    click($('[data-new-link]'));
    await until(() => !!$('[data-field="limits.link.turns"]'));
    await new Promise((r) => setTimeout(r, 20));
    expect($('[data-app-email]')).toBeNull();
  });

  it('blocks saving while the form has local errors', async () => {
    render(SharesPage);
    await until(() => !!$('[data-new-link]'));
    click($('[data-new-link]'));
    await until(() => !!$('[data-field="limits.link.turns"]'));
    const turns = $('[data-field="limits.link.turns"]') as HTMLInputElement;
    turns.value = '';
    turns.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    click($('[data-save]'));
    expect($('[data-form-error]')?.textContent).toContain('표시된 항목');
    expect(log.some((r) => r.method === 'POST' && r.url === '/api/share/links')).toBe(false);
  });

  it('maps a server invalid_policy rejection to the fields', async () => {
    setHandler(routes({ 'POST /api/share/links': () => apiError(400, 'invalid_policy', { errors: [{ path: '/limits/turn/max_output_tokens', message: '모델 한도 초과' }] }) }));
    render(SharesPage);
    await until(() => !!$('[data-new-link]'));
    click($('[data-new-link]'));
    await until(() => !!$('[data-field="limits.turn.max_output_tokens"]'));
    click($('[data-save]'));
    await until(() => ($('[data-field="limits.turn.max_output_tokens"]') as HTMLInputElement).getAttribute('aria-invalid') === 'true');
    expect(document.body.textContent).toContain('모델 한도 초과');
    expect($('[data-secret-url]')).toBeNull();
  });

  it('rotate shows the new URL once', async () => {
    history.replaceState(null, '', `/shares/${LINK_ID}`);
    router.route = { name: 'share', id: LINK_ID };
    render(SharesPage);
    await until(() => !!$('[data-rotate]'));
    click($('[data-rotate]'));
    const end = $('[data-end-sessions]') as HTMLInputElement;
    end.click();
    flushSync();
    click($('[data-confirm]'));
    await until(() => !!$('[data-secret-url]'));
    expect(log.find((r) => r.url.endsWith('/rotate'))?.body).toEqual({ end_sessions: true });
    expect(($('[data-secret-url]') as HTMLInputElement).value).toBe(location.origin + ROTATED_PATH);
  });

  it('the kill switch asks before stopping every link', async () => {
    setHandler(routes({ 'PUT /api/share/settings': (req) => json(200, { enabled: req.body?.enabled }) }));
    render(SharesPage);
    await until(() => !!$('[data-kill-switch]'));
    click($('[data-kill-switch]'));
    expect(log.some((r) => r.method === 'PUT')).toBe(false);
    click($('[data-confirm-kill]'));
    await until(() => log.some((r) => r.method === 'PUT'));
    expect(log.find((r) => r.method === 'PUT')?.body).toEqual({ enabled: false });
  });

  it('explains when the server has share links off', async () => {
    setHandler(() => apiError(404, 'share_unavailable'));
    render(SharesPage);
    await until(() => (document.body.textContent ?? '').includes('공유 링크를 사용할 수 없습니다'));
  });
});
