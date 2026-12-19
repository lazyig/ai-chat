// Composer / model controls UX: why sending is blocked (expired session,
// office files, streaming), ArrowUp edits the last message, the stop
// button ignores the rest of a double click, placeholders while loading,
// the model list's error state, and the system prompt draft.
import '../../test/setupDom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, tick, unmount, type Component } from 'svelte';
import Composer from './Composer.svelte';
import ModelSelector from './ModelSelector.svelte';
import ModelOptions from './ModelOptions.svelte';
import ToolsPopover from './ToolsPopover.svelte';
import SystemPromptDialog from './SystemPromptDialog.svelte';
import MessageEditor from './MessageEditor.svelte';
import AttachmentChips from './AttachmentChips.svelte';
import AttachmentChip from './AttachmentChip.svelte';
import { chat } from '../state/chat.svelte';
import { models } from '../state/models.svelte';
import { ui } from '../state/ui.svelte';
import { mode } from '../mode.svelte';
import { MIME_XLSX } from '../filetypes';
import { flushDrafts, saveDraftNow } from '../state/drafts';
import type { Chip } from '../state/attachments.svelte';
import type { Conversation, Message, ModelCaps } from '../types';

const caps = (over: Partial<ModelCaps> = {}): ModelCaps => ({
  images: true, pdf: true, gif: false, thinking_display: true, efforts: ['low', 'high'], web_search: true, web_fetch: true,
  code_execution: true, attach: { text: true, container_files: true }, ...over,
});
const conv: Conversation = {
  id: '00000000-0000-4000-8000-00000000c0de', title: 't', provider: 'anthropic', model: 'opus', system_prompt: '',
  created_at: '2026-10-26T00:00:00Z', updated_at: '2026-10-26T00:00:00Z', settings: { effort: 'high', show_thinking: true },
};
const msg = (id: string, role: 'user' | 'assistant', content = 'x'): Message => ({
  id, conversation_id: conv.id, parent_id: null, role, content, provider: 'anthropic', model: 'opus',
  status: 'complete', error: '', input_tokens: role === 'assistant' ? 1200 : null, output_tokens: role === 'assistant' ? 300 : null,
  created_at: '2026-10-26T00:00:00Z', updated_at: '2026-10-26T00:00:00Z',
});
const chip = (name: string, mime: string): Chip => ({ key: name, name, mime, size: 10, status: 'done', progress: 1 });

let target: HTMLElement;
let comps: ReturnType<typeof mount>[] = [];
const render = (C: unknown, props: Record<string, unknown> = {}) => {
  const c = mount(C as Component<Record<string, unknown>>, { target, props });
  comps.push(c);
  flushSync();
  return c;
};
const $ = <T extends Element = HTMLElement>(sel: string) => target.querySelector(sel) as T | null;
const sendTip = () => $('[data-send-button]')?.getAttribute('data-tooltip');
const key = (el: Element, k: string, init: KeyboardEventInit = {}) => {
  el.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init }));
  flushSync();
};

beforeEach(() => {
  target = document.createElement('div');
  document.body.appendChild(target);
  models.providers = [{ id: 'anthropic', name: 'Claude', models: [{ id: 'opus', name: 'Opus', caps: caps() }] }];
  models.defaultProvider = 'anthropic';
  models.defaultModel = 'opus';
  models.loaded = true;
  models.error = '';
  models.limits = { attachments: true, image_max_bytes: 1, pdf_max_bytes: 1, max_per_message: 5, message_max_bytes: 1, mime_types: [] };
  chat.openDraft();
});
afterEach(() => {
  for (const c of comps) unmount(c);
  comps = [];
  target.remove();
  const v = chat.current;
  v.draftText = '';
  v.attachments.chips = [];
  v.streaming = false;
  v.busy = false;
  v.edit = null;
  v.messages = [];
  v.conversation = null;
  v.id = '';
  v.loading = false;
  ui.authExpired = false;
  ui.promptOpen = false;
  mode.setGuest('');
  mode.policy = null;
  chat.draft.settings = {};
  chat.draft.systemPrompt = '';
  models.limits = null;
  flushDrafts();
  localStorage.clear();
  vi.restoreAllMocks();
});

/** The current view as a loaded conversation with `msgs`. */
function openConversation(msgs: Message[] = [msg('u1', 'user', '안녕'), msg('a1', 'assistant')]) {
  const v = chat.current;
  v.id = conv.id;
  v.conversation = { ...conv };
  v.messages = msgs;
}

describe('Composer send blocks', () => {
  it('an expired session blocks sending and says why', () => {
    render(Composer);
    chat.current.draftText = '안녕';
    flushSync();
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('false');
    ui.authExpired = true;
    flushSync();
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('true');
    expect(sendTip()).toBe('세션이 만료되었습니다 — 다시 로그인하세요');
  });

  it('an office file the model cannot take now blocks sending up front', () => {
    render(Composer);
    chat.current.attachments.chips = [chip('a.xlsx', MIME_XLSX)];
    flushSync();
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('true');
    expect(sendTip()).toBe('a.xlsx: 코드 실행을 켜야 보낼 수 있습니다');
    chat.draft.settings = { code_execution: true };
    flushSync();
    expect($('[data-send-button]')?.getAttribute('aria-disabled')).toBe('false');
  });

  it('Enter while an answer streams explains why nothing was sent (desktop)', () => {
    render(Composer);
    const v = chat.current;
    v.draftText = '다음 질문';
    v.busy = true;
    v.streaming = true;
    flushSync();
    expect($('[data-send-hint]')).toBeNull();
    key($('textarea[data-composer]')!, 'Enter');
    expect($('[data-send-hint]')?.textContent).toBe('응답이 끝나면 보낼 수 있습니다 · Esc로 중지');
    expect($('[data-send-hint]')?.parentElement?.getAttribute('role')).toBe('status');
    expect(v.draftText).toBe('다음 질문');
    // Gone once sending works again.
    v.busy = false;
    v.streaming = false;
    flushSync();
    expect($('[data-send-hint]')).toBeNull();
  });

  it('a failed attachment: the tooltip offers 다시 시도 only when the chip can be retried', () => {
    render(Composer);
    chat.current.draftText = '안녕';
    const failed: Chip = { ...chip('latin1.csv', 'text/csv'), status: 'error', error: 'UTF-8 텍스트가 아닙니다', retryable: false, blob: new Blob(['x']) };
    chat.current.attachments.chips = [failed];
    flushSync();
    expect(sendTip()).toBe('실패한 첨부를 제거하세요');
    chat.current.attachments.chips = [{ ...failed, retryable: true }];
    flushSync();
    expect(sendTip()).toBe('실패한 첨부를 제거하거나 다시 시도하세요');
  });

  it('Enter in an empty composer shows no hint', () => {
    render(Composer);
    chat.current.busy = true;
    flushSync();
    key($('textarea[data-composer]')!, 'Enter');
    expect($('[data-send-hint]')).toBeNull();
  });
});

describe('Composer attach tooltip and guest copy', () => {
  it('lists what the model can take, with office files behind code execution', () => {
    render(Composer);
    expect($('[data-attach-button]')?.getAttribute('data-tooltip')).toBe(
      '파일 첨부 (이미지, PDF, 텍스트·코드)\n오피스 파일은 코드 실행을 켜면 첨부할 수 있습니다\n끌어 놓기나 붙여넣기도 됩니다',
    );
    chat.draft.settings = { code_execution: true };
    flushSync();
    expect($('[data-attach-button]')?.getAttribute('data-tooltip')).toBe('파일 첨부 (이미지, PDF, 텍스트·코드, 오피스 파일)\n끌어 놓기나 붙여넣기도 됩니다');
  });

  it('the context counter is for the owner only', () => {
    openConversation();
    render(Composer);
    expect(target.textContent).toContain('컨텍스트 1.5k');
    for (const c of comps) unmount(c);
    comps = [];
    mode.setGuest('abcdefghijk2');
    render(Composer);
    expect(target.textContent).not.toContain('컨텍스트');
  });
});

describe('Composer keyboard', () => {
  it('ArrowUp in an empty composer edits the last own message', () => {
    openConversation();
    render(Composer);
    const ta = $<HTMLTextAreaElement>('textarea[data-composer]')!;
    key(ta, 'ArrowUp');
    expect(chat.current.edit).toEqual({ messageId: 'u1', text: '안녕' });
  });

  it('ArrowUp with text, a modifier, or during IME composition stays in the textarea', () => {
    openConversation();
    render(Composer);
    const ta = $<HTMLTextAreaElement>('textarea[data-composer]')!;
    key(ta, 'ArrowUp', { shiftKey: true });
    key(ta, 'ArrowUp', { isComposing: true });
    chat.current.draftText = '쓰는 중';
    flushSync();
    key(ta, 'ArrowUp');
    expect(chat.current.edit).toBeNull();
  });

  it('the stop button ignores only the second click of a double click on Send', () => {
    const stop = vi.spyOn(chat, 'stop').mockImplementation(() => {});
    vi.spyOn(chat, 'send').mockImplementation(async () => {
      chat.current.busy = true;
      chat.current.streaming = true;
      return true;
    });
    let now = 1000;
    vi.spyOn(performance, 'now').mockImplementation(() => now);
    render(Composer);
    chat.current.draftText = '질문';
    flushSync();
    const at = { clientX: 500, clientY: 700 };
    $('[data-send-button]')!.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1, ...at }));
    flushSync();
    const btn = $('[aria-label="생성 중지"]')!;
    // A double click: its second click (detail 2) ...
    btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 2, ...at }));
    // ... or the second tap of a double tap (touch: detail 1, right away, same spot).
    now += 200;
    btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1, clientX: 510, clientY: 705 }));
    expect(stop).not.toHaveBeenCalled();
    // Keyboard activation (detail 0) always works.
    btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 0 }));
    expect(stop).toHaveBeenCalledTimes(1);
    // A deliberate click a moment later works at once (no blanket guard).
    now += 200;
    btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1, ...at }));
    expect(stop).toHaveBeenCalledTimes(2);
  });

  it('the second click of the double click that started a turn does not focus the transcript', () => {
    let now = 1000;
    vi.spyOn(performance, 'now').mockImplementation(() => now);
    const scroller = document.createElement('div');
    scroller.setAttribute('data-scroller', '');
    scroller.innerHTML = '<p>답변</p><button type="button">복사</button>';
    document.body.appendChild(scroller);
    try {
      render(Composer);
      const down = (el: Element, detail: number) => {
        const e = new MouseEvent('mousedown', { bubbles: true, cancelable: true, detail });
        el.dispatchEvent(e);
        return e.defaultPrevented;
      };
      chat.current.busy = true; // the turn started (Send / 다시 생성)
      flushSync();
      const p = scroller.querySelector('p')!;
      expect(down(p, 2)).toBe(true);
      expect(down(p, 1)).toBe(false);
      expect(down(scroller.querySelector('button')!, 2)).toBe(false);
      // A double click later is the user's own (selects a word).
      now += 600;
      expect(down(p, 2)).toBe(false);
    } finally {
      scroller.remove();
    }
  });
});

describe('placeholders while a conversation loads', () => {
  function loading() {
    const v = chat.current;
    v.id = conv.id;
    v.loading = true;
  }

  it('model selector: a skeleton before the model list arrived, not "모델 없음"', () => {
    models.providers = [];
    models.loaded = false;
    render(ModelSelector);
    expect($('[data-model-pending]')).not.toBeNull();
    expect(target.textContent).not.toContain('모델 없음');
  });

  it('model selector: a skeleton for a deep link the sidebar cannot name', () => {
    loading();
    render(ModelSelector);
    expect($('[data-model-pending]')).not.toBeNull();
    chat.current.loading = false;
    chat.current.conversation = { ...conv };
    flushSync();
    expect($('[data-model-pending]')).toBeNull();
    expect($('[data-model-selector]')?.textContent).toContain('Opus');
  });

  it('options and tools are disabled placeholders until the settings are known', () => {
    loading();
    render(ModelOptions);
    render(ToolsPopover);
    const effort = $<HTMLButtonElement>('[data-effort-button]')!;
    const thinking = $<HTMLButtonElement>('[data-thinking-toggle]')!;
    expect(effort.disabled).toBe(true);
    expect(effort.hasAttribute('data-effort-current')).toBe(false);
    expect(thinking.disabled).toBe(true);
    expect(thinking.hasAttribute('aria-pressed')).toBe(false);
    expect($<HTMLButtonElement>('[data-tools-button]')!.disabled).toBe(true);
    chat.current.loading = false;
    chat.current.conversation = { ...conv };
    flushSync();
    expect(effort.disabled).toBe(false);
    expect(effort.getAttribute('data-effort-current')).toBe('high');
    expect(thinking.getAttribute('aria-pressed')).toBe('true');
    expect($<HTMLButtonElement>('[data-tools-button]')!.disabled).toBe(false);
  });
});

describe('model list error', () => {
  it('names the failure and offers a retry', () => {
    models.providers = [];
    models.error = '서버에 연결할 수 없습니다.';
    const load = vi.spyOn(models, 'load').mockResolvedValue();
    render(ModelSelector);
    const btn = $<HTMLButtonElement>('[data-model-selector]')!;
    expect(btn.textContent).toContain('모델 목록 오류');
    btn.click();
    flushSync();
    const items = [...document.querySelectorAll('[role=menuitem]')];
    expect(document.body.textContent).toContain('모델 목록을 불러오지 못했습니다');
    expect(document.body.textContent).toContain('서버에 연결할 수 없습니다.');
    const retry = items.find((e) => e.textContent?.trim() === '다시 시도') as HTMLElement;
    expect(retry).toBeTruthy();
    load.mockClear();
    retry.click();
    expect(load).toHaveBeenCalled();
  });
});

describe('system prompt dialog draft', () => {
  it('keeps unsaved text after closing and can revert it', async () => {
    render(SystemPromptDialog);
    ui.promptOpen = true;
    flushSync();
    const ta = () => document.querySelector<HTMLTextAreaElement>('textarea[aria-label="시스템 프롬프트"]')!;
    ta().value = '항상 존댓말';
    ta().dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(document.querySelector('[data-sysprompt-count]')?.textContent).toBe('6자');
    ui.promptOpen = false; // Esc / backdrop / 취소
    flushSync();
    ui.promptOpen = true;
    flushSync();
    expect(ta().value).toBe('항상 존댓말');
    expect(document.querySelector('[data-sysprompt-unsaved]')).not.toBeNull();
    (document.querySelector('[data-sysprompt-revert]') as HTMLButtonElement).click();
    flushSync();
    expect(ta().value).toBe('');
    // The button went away with the notice: the keyboard stays in the dialog.
    await tick();
    expect(document.activeElement).toBe(ta());
    expect(document.querySelector('[data-sysprompt-unsaved]')).toBeNull();
    ui.promptOpen = false;
    flushSync();
    ui.promptOpen = true;
    flushSync();
    expect(ta().value).toBe('');
  });

  it('ignores a draft equal to the saved value; Ctrl+Enter saves and drops the draft', async () => {
    chat.draft.systemPrompt = '저장됨';
    saveDraftNow('sysprompt:home', '저장됨');
    render(SystemPromptDialog);
    ui.promptOpen = true;
    flushSync();
    const ta = document.querySelector<HTMLTextAreaElement>('textarea[aria-label="시스템 프롬프트"]')!;
    expect(ta.value).toBe('저장됨');
    expect(document.querySelector('[data-sysprompt-unsaved]')).toBeNull();
    ta.value = '새 값';
    ta.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    key(ta, 'Enter', { ctrlKey: true });
    await Promise.resolve();
    await Promise.resolve();
    flushSync();
    expect(chat.draft.systemPrompt).toBe('새 값');
    expect(ui.promptOpen).toBe(false);
    expect(localStorage.length === 0 || ![...Object.keys(localStorage)].some((k) => k.includes('sysprompt'))).toBe(true);
  });
});

describe('ArrowUp then Esc returns the transcript to where it was', () => {
  let scroller: HTMLElement;
  let top = 0;
  beforeEach(() => {
    scroller = document.createElement('div');
    scroller.setAttribute('data-scroller', '');
    Object.defineProperties(scroller, {
      scrollTop: { get: () => top, set: (v: number) => (top = Math.max(0, Math.min(v, 1000))), configurable: true },
      scrollHeight: { value: 1600, configurable: true },
      clientHeight: { value: 600, configurable: true },
    });
    document.body.appendChild(scroller);
  });
  afterEach(() => scroller.remove());

  async function arrowUpEsc(from: number) {
    top = from;
    const u1 = msg('u1', 'user', '안녕');
    openConversation([u1, msg('a1', 'assistant')]);
    render(Composer);
    render(MessageEditor, { message: u1, onEdit: async () => true });
    key($('textarea[data-composer]')!, 'ArrowUp');
    expect(chat.current.edit?.messageId).toBe('u1');
    top = 0; // the editor scrolled the list up to the message
    key($('textarea[aria-label="메시지 수정"]')!, 'Escape');
    await tick();
    expect(chat.current.edit).toBeNull();
  }

  it('at the bottom: back to the bottom', async () => {
    await arrowUpEsc(1000);
    expect(top).toBe(1000);
  });

  it('reading further up: back to that position', async () => {
    await arrowUpEsc(300);
    expect(top).toBe(300);
  });

  it('an editor opened otherwise (the pencil) leaves the list where the user put it', async () => {
    await arrowUpEsc(1000);
    chat.startEdit(chat.current.messages[0]);
    flushSync();
    top = 40;
    key($('textarea[aria-label="메시지 수정"]')!, 'Escape');
    await tick();
    expect(top).toBe(40);
  });

  it('a return point not used by Esc (the edit was sent) is dropped', async () => {
    top = 1000;
    const u1 = msg('u1', 'user', '안녕');
    openConversation([u1, msg('a1', 'assistant')]);
    render(Composer);
    render(MessageEditor, { message: u1, onEdit: async () => true });
    key($('textarea[data-composer]')!, 'ArrowUp');
    chat.current.edit = null; // sent: chat.edit closed it
    flushSync();
    chat.startEdit(u1);
    flushSync();
    top = 40;
    key($('textarea[aria-label="메시지 수정"]')!, 'Escape');
    await tick();
    expect(top).toBe(40);
  });
});

describe('message editor blocked by an office file', () => {
  it('the button stays pressable (aria-disabled) and a tap says why', () => {
    const u1 = msg('u1', 'user', '안녕');
    openConversation([u1, msg('a1', 'assistant')]);
    chat.startEdit(u1);
    chat.current.editAttachments.chips = [chip('a.xlsx', MIME_XLSX)];
    render(MessageEditor, { message: u1, onEdit: async () => true });
    const btn = [...target.querySelectorAll('button')].find((b) => b.textContent?.trim() === '보내기')!;
    expect(btn.disabled).toBe(false);
    expect(btn.getAttribute('aria-disabled')).toBe('true');
    const toast = vi.spyOn(ui, 'toast');
    btn.click(); // desktop: the tooltip says it
    expect(toast).not.toHaveBeenCalled();
    vi.spyOn(window, 'matchMedia').mockImplementation((q: string) => ({ matches: q.includes('coarse'), media: q }) as MediaQueryList);
    btn.click();
    expect(toast).toHaveBeenCalledWith('a.xlsx: 코드 실행을 켜야 보낼 수 있습니다');
    // Nothing to send at all: natively disabled as before.
    chat.current.editAttachments.chips = [];
    chat.current.edit = { messageId: 'u1', text: ' ' };
    flushSync();
    expect(btn.disabled).toBe(true);
    expect(btn.getAttribute('aria-disabled')).not.toBe('true');
  });
});

describe('attachment chips', () => {
  it('no code execution warning while the conversation loads (its settings are unknown)', () => {
    const v = chat.current;
    v.id = conv.id;
    v.loading = true;
    v.attachments.chips = [chip('a.xlsx', MIME_XLSX)];
    render(AttachmentChips, { list: v.attachments });
    render(Composer);
    expect($('[data-attachment-note]')).toBeNull();
    expect($('[data-attachment-fix]')).toBeNull();
    expect($('[data-attachment-chip]')?.getAttribute('data-tooltip')).toBe('a.xlsx · 10B');
    expect($('[data-attach-button]')?.getAttribute('data-tooltip')).toBe('파일 첨부\n끌어 놓기나 붙여넣기도 됩니다');
    // Loaded with code execution off: now the warning and the fix are right.
    v.loading = false;
    v.conversation = { ...conv, settings: {} };
    flushSync();
    expect($('[data-attachment-note="blocking"]')).not.toBeNull();
    expect($('[data-attachment-fix="code-execution"]')).not.toBeNull();
  });

  it('코드 실행 켜기 confirms only once the setting is saved', async () => {
    openConversation();
    chat.current.conversation = { ...conv, settings: {} };
    chat.current.attachments.chips = [chip('a.xlsx', MIME_XLSX)];
    const toast = vi.spyOn(ui, 'toast');
    let ok = false;
    vi.spyOn(chat, 'setSettings').mockImplementation(async (patch) => {
      const v = chat.current;
      const prev = v.conversation!.settings;
      v.conversation = { ...v.conversation!, settings: { ...prev, ...patch } };
      await Promise.resolve();
      if (!ok) v.conversation = { ...v.conversation, settings: prev }; // PATCH failed: reverted
    });
    render(AttachmentChips, { list: chat.current.attachments });
    $<HTMLButtonElement>('[data-attachment-fix="code-execution"]')!.click();
    await new Promise((r) => setTimeout(r));
    expect(toast).not.toHaveBeenCalled();
    ok = true;
    flushSync();
    $<HTMLButtonElement>('[data-attachment-fix="code-execution"]')!.click();
    await new Promise((r) => setTimeout(r));
    expect(toast).toHaveBeenCalledTimes(1);
    expect(toast.mock.calls[0][0]).toMatch(/^코드 실행을 켰습니다/);
  });

  it('an image that cannot be decoded shows the file icon, not a broken thumbnail', () => {
    const list = chat.current.attachments;
    const c: Chip = { ...chip('bad.png', 'image/png'), status: 'error', error: '이미지를 읽을 수 없습니다', preview: 'blob:bad' };
    render(AttachmentChip, { chip: c, list });
    const img = $('img')!;
    expect(img).not.toBeNull();
    img.dispatchEvent(new Event('error'));
    flushSync();
    expect($('img')).toBeNull();
    expect($('[data-file-ext]')?.textContent).toBe('PNG');
  });
});
