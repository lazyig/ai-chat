// Credits in the UI (design 2.6): the weights editor (reorder, add/remove,
// inline validation, save, reset, live match preview), credits in the
// owner's usage bars and policy form, and the guest's remaining credits.
import '../../test/setupDom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount, type Component } from 'svelte';
import { apiError, json, mockFetch, type Handler, type Req } from '../../test/fetchMock';
import WeightsEditor from './WeightsEditor.svelte';
import QuotaBars from './QuotaBars.svelte';
import PolicyForm from './PolicyForm.svelte';
import QuotaIndicator from '../components/QuotaIndicator.svelte';
import { defaultPolicy } from './policy';
import { mode } from '../mode.svelte';
import { models } from '../state/models.svelte';
import { ui } from '../state/ui.svelte';
import type { Quota, WeightTable, WeightsView } from './types';

const table = (): WeightTable => ({
  models: [
    { pattern: 'anthropic:claude-opus-*', label: 'Opus', input_per_mtok: 5, output_per_mtok: 25, approximate: false },
    { pattern: 'anthropic:claude-opus-5-5*', label: 'Opus 5.5', input_per_mtok: 4, output_per_mtok: 20, approximate: false },
    { pattern: 'google-*:gemini-*flash*', label: 'Gemini Flash', input_per_mtok: 1, output_per_mtok: 5, approximate: true },
  ],
  tools: { web_search: 0.01, web_fetch: 0, code_exec_turn: 0.05 },
});
const view = (over: Partial<WeightsView> = {}): WeightsView => ({
  weights: table(),
  version: 3,
  is_default: false,
  updated_at: '2026-10-26T00:00:00Z',
  defaults: table(),
  fallback: { input_per_mtok: 5, output_per_mtok: 25 },
  unmatched: [],
  warnings: [],
  ...over,
});

let target: HTMLElement;
let comps: ReturnType<typeof mount>[] = [];
let log: Req[];
let setHandler: (h: Handler) => void;
const $ = (sel: string) => target.querySelector(sel);
const $$ = (sel: string) => [...target.querySelectorAll(sel)];
const render = (C: unknown, props: Record<string, unknown> = {}) => {
  const c = mount(C as Component<Record<string, unknown>>, { target, props });
  comps.push(c);
  flushSync();
  return c;
};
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
const type = (el: Element | null, v: string) => {
  const i = el as HTMLInputElement;
  i.value = v;
  i.dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();
};

function routes(): Handler {
  return (req) => {
    const key = `${req.method} ${req.url.split('?')[0]}`;
    switch (key) {
      case 'GET /api/share/credit-weights':
        return json(200, view());
      case 'PUT /api/share/credit-weights':
        return json(200, view({ weights: req.body?.weights as unknown as WeightTable, version: 4 }));
      case 'DELETE /api/share/credit-weights':
        return json(200, view({ is_default: true, version: 5 }));
    }
    return json(404, { error: 'x', code: 'not_found' });
  };
}

beforeEach(() => {
  target = document.createElement('div');
  document.body.appendChild(target);
  models.providers = [
    { id: 'anthropic', name: 'Claude', models: [{ id: 'claude-opus-5-5', name: 'Opus 5.5' }, { id: 'claude-haiku-5-5', name: 'Haiku 5.5' }] },
    { id: 'google-aistudio', name: 'Gemini', models: [{ id: 'gemini-3.8-flash', name: 'Flash' }] },
  ];
  models.loaded = true;
  ui.toasts = [];
  const m = mockFetch(routes());
  log = m.requests;
  setHandler = m.set;
});
afterEach(() => {
  for (const c of comps) unmount(c);
  comps = [];
  target.remove();
  document.body.innerHTML = '';
  vi.unstubAllGlobals();
  mode.setGuest('');
  mode.quota = null;
});

describe('WeightsEditor', () => {
  it('shows the table, approximate marks and which entry each model uses', async () => {
    render(WeightsEditor);
    await until(() => $$('[data-weight-row]').length === 3);
    expect(($('[data-weight-pattern="0"]') as HTMLInputElement).value).toBe('anthropic:claude-opus-*');
    expect($('[data-approximate="2"]')?.textContent).toContain('대략값');
    expect(target.textContent).toContain('1 크레딧 ≈ $1 기준의 상대값');
    // The generic opus entry comes first, so Opus 5.5 matches entry 1.
    expect($('[data-preview-model="anthropic/claude-opus-5-5"]')?.getAttribute('data-preview-index')).toBe('0');
    // Haiku matches nothing: warned, charged with the largest weights.
    expect($('[data-preview-model="anthropic/claude-haiku-5-5"]')?.getAttribute('data-preview-index')).toBe('-1');
    expect($('[data-unmatched-warning]')?.textContent).toContain('입력 5 / 출력 25');
    expect(($('[data-save-weights]') as HTMLButtonElement).disabled).toBe(true);
  });

  it('reorders, adds and removes entries and saves the table', async () => {
    render(WeightsEditor);
    await until(() => $$('[data-weight-row]').length === 3);
    click($('[data-move-down="0"]'));
    expect(($('[data-weight-pattern="0"]') as HTMLInputElement).value).toBe('anthropic:claude-opus-5-5*');
    expect($('[data-preview-model="anthropic/claude-opus-5-5"]')?.getAttribute('data-preview-index')).toBe('0');
    click($('[data-add-weight]'));
    expect($$('[data-weight-row]').length).toBe(4);
    type($('[data-weight-pattern="3"]'), 'anthropic:claude-haiku-5*');
    type($('[data-weight-input="3"]'), '0.1');
    type($('[data-weight-output="3"]'), '0.5');
    expect($('[data-unmatched-warning]')).toBeNull();
    // Editing an approximate entry's weight clears the mark.
    type($('[data-weight-input="2"]'), '0.3');
    expect($('[data-approximate="2"]')).toBeNull();
    click($('[data-remove-weight="1"]'));
    expect($$('[data-weight-row]').length).toBe(3);
    click($('[data-save-weights]'));
    await until(() => log.some((r) => r.method === 'PUT'));
    const sent = log.find((r) => r.method === 'PUT')!.body!.weights as WeightTable;
    expect(sent.models.map((m) => m.pattern)).toEqual(['anthropic:claude-opus-5-5*', 'google-*:gemini-*flash*', 'anthropic:claude-haiku-5*']);
    expect(sent.models[2]).toMatchObject({ input_per_mtok: 0.1, output_per_mtok: 0.5 });
    expect(sent.models[1]).toMatchObject({ input_per_mtok: 0.3, approximate: false });
    await until(() => ui.toasts.length > 0);
    expect($('[data-weights-status]')?.textContent).toContain('v4');
  });

  it('validates inline and does not save an invalid table', async () => {
    render(WeightsEditor);
    await until(() => $$('[data-weight-row]').length === 3);
    type($('[data-weight-pattern="0"]'), 'no colon');
    type($('[data-weight-output="1"]'), '-2');
    type($('[data-tool-weight="web_search"]'), '');
    expect(target.textContent).toContain('provider:model 형식이어야 합니다');
    expect(target.textContent).toContain('사이여야 합니다');
    expect(target.textContent).toContain('숫자를 입력하세요');
    expect(($('[data-weight-pattern="0"]') as HTMLInputElement).className).toContain('border-danger');
    click($('[data-save-weights]'));
    await new Promise((r) => setTimeout(r, 30));
    expect(log.some((r) => r.method === 'PUT')).toBe(false);
  });

  it('shows the server validation errors at their rows', async () => {
    render(WeightsEditor);
    await until(() => $$('[data-weight-row]').length === 3);
    setHandler((req) =>
      req.method === 'PUT' ? apiError(400, 'invalid_weights', { errors: [{ path: 'models[1].pattern', message: 'duplicate of models[0]' }] }) : json(200, view()),
    );
    type($('[data-weight-pattern="1"]'), 'anthropic:claude-opus-x*');
    click($('[data-save-weights]'));
    await until(() => (target.textContent ?? '').includes('1번 항목과 같은 패턴입니다'));
  });

  it('resets to the built-in defaults after confirmation', async () => {
    render(WeightsEditor);
    await until(() => $$('[data-weight-row]').length === 3);
    click($('[data-reset-weights]'));
    click(document.querySelector('[data-confirm-reset]'));
    await until(() => log.some((r) => r.method === 'DELETE'));
    await until(() => ($('[data-weights-status]')?.textContent ?? '').includes('기본값 사용 중'));
  });
});

describe('credits display', () => {
  const quota = (credits: { used: number; limit: number | null }): Quota => ({
    link: { turns: { used: 3, limit: 200 }, output_tokens: { used: 10, limit: 300000 }, sessions: { used: 1, limit: 20 }, credits },
    expires_at: null,
    exhausted: null,
  });

  it('the owner bars show credits; the compact view only with a cap', () => {
    render(QuotaBars, { quota: quota({ used: 0.0123, limit: 0.05 }) });
    expect($('[data-quota-key="credits"]')?.textContent).toContain('0.0123 / 0.05');
    expect($('[data-quota-key="credits"] [data-tooltip]')?.getAttribute('data-tooltip')).toContain('1 크레딧 ≈ $1');
    for (const c of comps) unmount(c);
    comps = [];
    render(QuotaBars, { quota: quota({ used: 0.5, limit: null }), compact: true });
    expect($('[data-quota-key="credits"]')).toBeNull();
    render(QuotaBars, { quota: quota({ used: 0.5, limit: null }) });
    expect($('[data-quota-key="credits"]')?.textContent).toContain('제한 없음');
  });

  it('the guest indicator shows the remaining credits of the tighter scope', () => {
    mode.setGuest('abcdefghijk2');
    mode.quota = {
      session: { turns: { used: 1, limit: 40 }, credits: { used: 0.01, limit: 0.02 } },
      link: { turns: { used: 1, limit: 200 }, credits: { used: 0.035, limit: 0.05 } },
      expires_at: null,
      exhausted: null,
    };
    render(QuotaIndicator);
    expect($('[data-quota-credits]')?.textContent).toBe('0.01 크레딧');
    expect($('[data-quota-indicator]')?.getAttribute('data-quota-level')).toBe('ok');
    click($('[data-quota-indicator] button'));
    expect($('[data-quota-popover]')?.textContent).toContain('크레딧');
    expect($('[data-credit-note]')?.textContent).toContain('1 크레딧 ≈ $1 기준의 상대값');
  });

  it('no credit chip without a credit cap', () => {
    mode.setGuest('abcdefghijk2');
    mode.quota = { session: { turns: { used: 1, limit: 40 } }, link: { turns: { used: 1, limit: 200 }, credits: { used: 0.2, limit: null } }, expires_at: null, exhausted: null };
    render(QuotaIndicator);
    expect($('[data-quota-credits]')).toBeNull();
  });

  it('the policy form edits the optional credit limits', () => {
    const p = defaultPolicy({ provider: 'anthropic', model: 'claude-haiku-5-5' });
    render(PolicyForm, { policy: p });
    const link = $('[data-field="limits.link.credits"]') as HTMLInputElement;
    expect(link.disabled).toBe(true); // no limit by default
    click($('[data-null-toggle="limits.link.credits"]'));
    expect(p.limits.link.credits).toBe(1);
    type($('[data-field="limits.link.credits"]'), '0.05');
    expect(p.limits.link.credits).toBe(0.05);
    expect(($('[data-field="limits.link.credits"]') as HTMLInputElement).step).toBe('any');
    expect($('[data-field="limits.turn.max_credits"]')).not.toBeNull();
    expect($('[data-field="limits.session.credits"]')).not.toBeNull();
  });
});
