<script lang="ts">
  // App-wide dialogs for conversation actions (sidebar and header menus).
  import Dialog from './ui/Dialog.svelte';
  import Button from './ui/Button.svelte';
  import SystemPromptDialog from './SystemPromptDialog.svelte';
  import { tick } from 'svelte';
  import { chat } from '../state/chat.svelte';
  import { focusComposer, ui } from '../state/ui.svelte';
  import { mode } from '../mode.svelte';

  let deleteOpen = $state(false);
  let renameOpen = $state(false);
  let title = $state('');
  // Element to focus again when a dialog closes (the menu trigger).
  let returnFocus: HTMLElement | null = null;

  $effect(() => {
    if (ui.deleteTarget) {
      returnFocus = document.activeElement as HTMLElement | null;
      deleteOpen = true;
    }
  });
  $effect(() => {
    if (ui.renameTarget) {
      returnFocus = document.activeElement as HTMLElement | null;
      title = ui.renameTarget.title;
      renameOpen = true;
    }
  });
  // Closing (button, Escape, backdrop) clears the target.
  $effect(() => {
    if (!deleteOpen && ui.deleteTarget) {
      ui.deleteTarget = null;
      restoreFocus();
    }
  });
  $effect(() => {
    if (!renameOpen && ui.renameTarget) {
      ui.renameTarget = null;
      restoreFocus();
    }
  });

  function restoreFocus() {
    const el = returnFocus;
    returnFocus = null;
    if (el?.isConnected) queueMicrotask(() => el.focus());
  }

  function confirmDelete() {
    const c = ui.deleteTarget;
    deleteOpen = false;
    if (c) void removeKeepingFocus(c.id);
  }

  /**
   * Deletes, then (if focus fell to <body> with the removed row's menu
   * button) focuses the next conversation in the sidebar, else the previous
   * one, else 새 대화; the composer when the deleted conversation was open.
   */
  async function removeKeepingFocus(id: string) {
    const wasOpen = chat.current.id === id;
    const usable = (el: HTMLElement | null | undefined): el is HTMLElement => !!el?.isConnected && !el.closest('[inert]');
    const rows = [...document.querySelectorAll<HTMLAnchorElement>('[data-conversation-row] > a')];
    const i = rows.findIndex((a) => a.parentElement?.dataset.conversationRow === id);
    const neighbour = i < 0 ? undefined : (rows[i + 1] ?? rows[i - 1]);
    await chat.remove(id);
    await tick();
    const a = document.activeElement;
    if (a && a !== document.body && a.isConnected) return; // focus is somewhere useful
    if (wasOpen && typeof matchMedia === 'function' && matchMedia('(pointer: fine)').matches && document.querySelector('textarea[data-composer]')) {
      focusComposer();
      return;
    }
    const target = [neighbour, document.querySelector<HTMLElement>('[data-new-chat]')].find(usable);
    target?.focus();
  }

  function saveRename(e?: SubmitEvent) {
    e?.preventDefault();
    const c = ui.renameTarget;
    const t = title.trim();
    renameOpen = false;
    if (c && t && t !== c.title) void chat.rename(c.id, t);
  }
</script>

<Dialog
  bind:open={deleteOpen}
  title="대화를 삭제할까요?"
  description={ui.deleteTarget ? `"${ui.deleteTarget.title || '새 대화'}" 대화와 모든 메시지가 삭제됩니다. 이 작업은 되돌릴 수 없습니다.` : ''}
  initialFocus="[data-cancel]"
>
  {#snippet children()}{/snippet}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (deleteOpen = false)}>취소</Button>
    <Button variant="destructive" onclick={confirmDelete}>삭제</Button>
  {/snippet}
</Dialog>

<Dialog bind:open={renameOpen} title="대화 이름 변경" initialFocus="input">
  <form id="rename-form" onsubmit={saveRename}>
    <input
      bind:value={title}
      maxlength="200"
      aria-label="대화 이름"
      class="h-10 w-full rounded-lg border border-input bg-background px-3 text-sm outline-none focus:border-primary"
    />
  </form>
  {#snippet footer()}
    <Button variant="ghost" onclick={() => (renameOpen = false)}>취소</Button>
    <Button type="submit" form="rename-form" disabled={!title.trim()}>저장</Button>
  {/snippet}
</Dialog>

<!-- Owner only: guests never see or set a system prompt (design 1.9). -->
{#if mode.owner}<SystemPromptDialog />{/if}
