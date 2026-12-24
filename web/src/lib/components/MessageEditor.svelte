<script module lang="ts">
  /**
   * Where the transcript was when ArrowUp in the composer opened the editor
   * of the last message: cancelling goes back there (the editor scrolled the
   * list up to that message). Only for that editor of that view.
   */
  let editReturn: { view: object; messageId: string; scroller: HTMLElement; top: number; atBottom: boolean } | null = null;

  /** Called by the composer right before it opens the editor of `messageId` in `view`. */
  export function rememberEditReturn(view: object, messageId: string, scroller: HTMLElement | null) {
    if (!scroller) return void (editReturn = null);
    const top = scroller.scrollTop;
    editReturn = { view, messageId, scroller, top, atBottom: scroller.scrollHeight - top - scroller.clientHeight < 80 };
  }

  /** Takes the return point of this editor (null when it was opened otherwise). */
  function takeEditReturn(view: object, messageId: string) {
    const r = editReturn;
    editReturn = null;
    return r && r.view === view && r.messageId === messageId && r.scroller.isConnected ? r : null;
  }
</script>

<script lang="ts">
  // Inline editor of the last user message. Its state lives in the view
  // (chat.current.edit), so it survives this component being destroyed by
  // an optimistic edit that then fails, and is persisted as a draft.
  import Paperclip from '@lucide/svelte/icons/paperclip';
  import Button from './ui/Button.svelte';
  import AttachmentChips from './AttachmentChips.svelte';
  import { models } from '../state/models.svelte';
  import { dragHasFiles, filesOf, pasteFiles } from '../state/attachments.svelte';
  import { modelAccept, attachTooltip } from '../filetypes';
  import { tick } from 'svelte';
  import { chat } from '../state/chat.svelte';
  import { focusComposer, ui } from '../state/ui.svelte';
  import { mode } from '../mode.svelte';
  import type { Message } from '../types';

  let {
    message,
    busy = false,
    onEdit,
  }: {
    message: Message;
    busy?: boolean;
    onEdit?: (text: string) => Promise<boolean>;
  } = $props();

  const view = $derived(chat.current);
  let submitting = $state(false);
  let editor: HTMLTextAreaElement | undefined = $state();
  let group: HTMLDivElement | undefined = $state();
  let fileInput: HTMLInputElement | undefined = $state();
  let dropActive = $state(false);
  const atts = $derived(view.editAttachments);
  const hasText = $derived(!!view.edit?.text.trim());
  const caps = $derived(models.caps(chat.selected.provider, chat.selected.model));
  const codeExec = $derived(!!chat.settings.code_execution);
  // Office files this model / setting cannot take (the chips say why and offer the fix).
  const blocked = $derived(atts.blocked(caps, codeExec));
  const canSubmit = $derived((hasText || !atts.empty) && atts.ready && !blocked && !submitting && !busy && !(mode.owner && ui.authExpired));

  const sameIds = () => {
    const a = (message.attachments ?? []).map((x) => x.id).join(',');
    return a === atts.metas.map((x) => x.id).join(',');
  };

  function onPaste(e: ClipboardEvent) {
    if (!models.attachmentsEnabled) return;
    // A clipboard with text pastes the text; files are taken only without it.
    const files = pasteFiles(e.clipboardData);
    if (!files.length) return;
    e.preventDefault();
    atts.add(files);
  }

  // Drops on the editor attach to the edited message, not the composer.
  function onDragOver(e: DragEvent) {
    if (!models.attachmentsEnabled || !dragHasFiles(e)) return;
    e.preventDefault();
    e.stopPropagation();
    dropActive = true;
  }
  function onDrop(e: DragEvent) {
    dropActive = false;
    if (!models.attachmentsEnabled || !dragHasFiles(e)) return;
    e.preventDefault();
    e.stopPropagation();
    atts.add(filesOf(e.dataTransfer));
  }

  // Focus (and size) the editor whenever it is shown, including when it
  // comes back after a failed edit. Scrolls only as far as needed, keeping
  // what was read below it in view (not the browser's focus scroll, which
  // centres the editor).
  $effect(() => {
    if (!editor) return;
    editor.focus({ preventScroll: true });
    editor.setSelectionRange(editor.value.length, editor.value.length);
    autosize();
    reveal();
  });
  // A return point not used by Esc / 취소 (sent, closed another way, or this
  // editor went away) is dropped.
  $effect(() => {
    if (!view.edit) takeEditReturn(view, message.id);
  });
  $effect(() => () => void takeEditReturn(view, message.id));

  // The on-screen keyboard resizes the viewport: refit and keep the buttons in view.
  $effect(() => {
    const target = window.visualViewport ?? window;
    const onResize = () => {
      autosize();
      keepVisible();
    };
    target.addEventListener('resize', onResize);
    return () => target.removeEventListener('resize', onResize);
  });

  function cancel() {
    if (view.edit?.messageId !== message.id) return;
    // The editor (and the focus in it) goes away: continue in the composer.
    // Not on touch (the keyboard would pop up) and not when focus is elsewhere.
    const hadFocus = !!group?.contains(document.activeElement);
    const back = takeEditReturn(view, message.id);
    view.edit = null;
    if (back) {
      // Opened by ArrowUp in the composer: back to where the list was.
      void tick().then(() => {
        const s = back.scroller;
        s.scrollTop = back.atBottom ? s.scrollHeight : back.top;
      });
    }
    if (hadFocus && !coarse()) {
      void tick().then(() => {
        const a = document.activeElement;
        if (!a || a === document.body || !a.isConnected) focusComposer();
      });
    }
  }

  const coarse = () => matchMedia('(pointer: coarse)').matches;

  function autosize() {
    if (!editor) return;
    // Besides half the window, the editor (with its chips and buttons) must
    // fit the message list, which is much shorter with the keyboard open.
    const chrome = group ? group.offsetHeight - editor.offsetHeight : 0;
    const list = editor.closest<HTMLElement>('[data-scroller]')?.clientHeight ?? window.innerHeight;
    const max = Math.max(48, Math.min(Math.round(window.innerHeight * 0.5), list - chrome - 32));
    editor.style.height = 'auto';
    editor.style.height = Math.min(editor.scrollHeight, max) + 'px';
  }

  /** Scrolls the list just enough to show the whole editor (no-op when it is). */
  function keepVisible() {
    group?.scrollIntoView({ block: 'nearest' });
  }

  /**
   * On opening: like keepVisible, but an editor above the visible part comes
   * in at the bottom edge (just above the composer it was opened from), not
   * at the top, unless it is taller than the list.
   */
  function reveal() {
    const s = group?.closest<HTMLElement>('[data-scroller]');
    if (!group || !s) return keepVisible();
    const g = group.getBoundingClientRect();
    const r = s.getBoundingClientRect();
    if (g.top >= r.top && g.bottom <= r.bottom) return;
    if (g.top < r.top && g.height <= r.height) s.scrollTop += g.bottom - r.bottom;
    else keepVisible();
  }

  function onInput() {
    autosize();
    keepVisible();
    view.saveEdit();
  }

  async function submit(fromKey = false) {
    const t = view.edit?.text ?? '';
    // Ctrl+Enter and touch have no tooltip to tell why the button is dimmed.
    if (blocked && !submitting && (fromKey || coarse())) ui.toast(blocked);
    if (!canSubmit || !onEdit) return;
    if (t === message.content && sameIds()) {
      cancel();
      return;
    }
    submitting = true;
    try {
      // chat.edit closes the editor once the server started the turn; on
      // failure the old message comes back and so does this editor.
      await onEdit(t);
    } finally {
      submitting = false;
    }
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      cancel();
    } else if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      submit(true);
    }
  }
</script>

{#if view.edit}
  <div
    bind:this={group}
    class="w-full max-w-[85%] rounded-2xl border bg-card p-2 shadow-sm max-md:max-w-full focus-within:border-primary/60 {dropActive ? 'border-primary' : 'border-input'}"
    role="group"
    aria-label="메시지 수정"
    ondragenter={onDragOver}
    ondragover={onDragOver}
    ondragleave={() => (dropActive = false)}
    ondrop={onDrop}
  >
    <div class="-mx-1 -mt-1"><AttachmentChips list={atts} /></div>
    <textarea
      bind:this={editor}
      bind:value={view.edit.text}
      oninput={onInput}
      onkeydown={onKeydown}
      onpaste={onPaste}
      aria-label="메시지 수정"
      class="block max-h-[50vh] w-full resize-none bg-transparent px-2 py-1.5 text-base leading-6 outline-none"
    ></textarea>
    <div class="flex items-center justify-end gap-2 pt-1">
      {#if models.attachmentsEnabled}
        <button
          type="button"
          class="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground hover:bg-accent hover:text-foreground"
          aria-label="파일 첨부"
          data-tooltip={attachTooltip(caps, codeExec, models.limits?.mime_types, models.limits?.media_max_bytes)}
          onclick={() => fileInput?.click()}
        >
          <Paperclip class="size-4" />
        </button>
        <input
          bind:this={fileInput}
          type="file"
          multiple
          accept={modelAccept(caps, models.limits?.mime_types)}
          class="hidden"
          onchange={(e) => {
            const input = e.currentTarget;
            if (input.files?.length) atts.add(Array.from(input.files));
            input.value = '';
          }}
        />
      {/if}
      <span class="mr-auto pl-2 text-xs text-muted-foreground max-md:hidden">수정하면 이 메시지 이후의 답변이 새로 생성됩니다</span>
      <Button variant="ghost" size="sm" data-tooltip="수정 취소" data-tooltip-kbd="Esc" onclick={cancel}>취소</Button>
      <!-- Blocked by an office file: dimmed but still pressable, so a tap says why (touch has no tooltip). -->
      <Button
        size="sm"
        class="aria-disabled:cursor-default aria-disabled:opacity-50"
        disabled={!canSubmit && !blocked}
        aria-disabled={!canSubmit && !!blocked}
        data-tooltip={blocked || '수정해서 다시 보내기'}
        data-tooltip-kbd="Ctrl+Enter"
        aria-keyshortcuts="Control+Enter"
        onclick={() => submit()}>보내기</Button
      >
    </div>
  </div>
{/if}
