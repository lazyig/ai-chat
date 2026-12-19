<script lang="ts">
  import { tick, untrack } from 'svelte';
  import Dialog from './ui/Dialog.svelte';
  import Button from './ui/Button.svelte';
  import { chat } from '../state/chat.svelte';
  import { ui } from '../state/ui.svelte';
  import { loadDraft, saveDraft, saveDraftNow, syspromptKey as key } from '../state/drafts';

  let text = $state('');
  let textarea: HTMLTextAreaElement | undefined = $state();
  let saving = $state(false);
  /** The user edited the text since it was loaded. */
  let dirty = false;
  /** Conversation id the text was loaded for. */
  let loadedFor: string | null = null;
  /** The text came from an unsaved draft (closed without saving). */
  let restored = $state(false);

  /**
   * Unsaved text survives Esc, the backdrop, X and 취소 (like every other
   * text input): kept per conversation until saved or reverted.
   */
  /** The saved value ('' while an existing conversation is still loading). */
  const saved = () => (chat.current.id && !chat.current.conversation ? '' : chat.systemPrompt);
  const savedNow = $derived(chat.current.id && !chat.current.conversation ? '' : chat.systemPrompt);
  const unsaved = $derived(restored && text !== savedNow);

  // Load the value when the dialog opens or its target changes (another
  // conversation, or the open one finished loading) - not on background
  // refreshes, which would discard what is being typed. Edits made while
  // the same conversation was still loading are kept.
  const target = $derived(ui.promptOpen ? `${chat.current.id}\u0000${chat.current.conversation ? 1 : 0}` : '');
  $effect(() => {
    if (!target) {
      loadedFor = null;
      dirty = false;
      return;
    }
    untrack(() => {
      const id = chat.current.id;
      if (dirty && id === loadedFor) return;
      const server = saved();
      const draft = loadDraft(key(id));
      // Only a draft that differs from what is saved (it may have been saved elsewhere since).
      restored = !!draft && draft !== server;
      text = restored ? draft : server;
      dirty = false;
      loadedFor = id;
    });
  });

  function onInput() {
    dirty = true;
    if (loadedFor !== null) saveDraft(key(loadedFor), text === saved() ? '' : text);
  }

  /** Back to the saved value (drops the draft). */
  function revert() {
    text = saved();
    restored = false;
    dirty = false;
    if (loadedFor !== null) saveDraftNow(key(loadedFor), '');
    // The button goes away with the notice: keep the keyboard in the dialog.
    void tick().then(() => textarea?.focus());
  }

  async function save() {
    if (saving) return;
    const id = chat.current.id;
    saving = true;
    try {
      await chat.setSystemPrompt(text);
      saveDraftNow(key(id), '');
      restored = false;
      ui.promptOpen = false;
    } catch {
      /* toast shown by store */
    } finally {
      saving = false;
    }
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      void save();
    }
  }
</script>

<Dialog
  bind:open={ui.promptOpen}
  title="시스템 프롬프트"
  description={chat.current.conversation ? '이 대화에만 적용됩니다.' : '새 대화를 시작할 때 적용됩니다.'}
  initialFocus="textarea"
>
  {#if unsaved}
    <p class="mb-2 flex flex-wrap items-center gap-x-1 text-xs text-muted-foreground" data-sysprompt-unsaved>
      저장되지 않은 변경 ·
      <button
        type="button"
        class="font-medium text-foreground underline underline-offset-2 hover:text-primary pointer-coarse:py-3"
        data-tooltip="저장된 내용으로 되돌리기"
        data-sysprompt-revert
        onclick={revert}>되돌리기</button
      >
    </p>
  {/if}
  <textarea
    bind:this={textarea}
    bind:value={text}
    oninput={onInput}
    onkeydown={onKeydown}
    rows="8"
    aria-label="시스템 프롬프트"
    aria-keyshortcuts="Control+Enter Meta+Enter"
    placeholder="예: 항상 한국어로 간결하게 답해줘."
    class="w-full resize-y rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none focus:border-primary"
  ></textarea>
  <p class="mt-1 text-right text-xs text-muted-foreground tabular-nums" data-sysprompt-count>{text.length.toLocaleString('ko-KR')}자</p>
  {#snippet footer()}
    <Button variant="ghost" onclick={() => (ui.promptOpen = false)}>취소</Button>
    <Button onclick={save} disabled={saving} data-tooltip="저장" data-tooltip-kbd="Ctrl+Enter">저장</Button>
  {/snippet}
</Dialog>
