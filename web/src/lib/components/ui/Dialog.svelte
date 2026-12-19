<script lang="ts">
  import { untrack, type Snippet } from 'svelte';
  import X from '@lucide/svelte/icons/x';
  import Toast from './Toast.svelte';
  import { modals } from './modals.svelte';

  let {
    open = $bindable(false),
    title,
    description = '',
    initialFocus = '',
    wide = false,
    children,
    footer,
  }: {
    open?: boolean;
    title: string;
    description?: string;
    /** Selector (inside the dialog) of the element to focus when it opens. */
    initialFocus?: string;
    /** A wider dialog (read-only views, long content). */
    wide?: boolean;
    children: Snippet;
    footer?: Snippet;
  } = $props();

  const uid = Math.random().toString(36).slice(2, 9);
  const titleId = 'dlg-title-' + uid;
  const descId = 'dlg-desc-' + uid;
  let dialog: HTMLDialogElement | undefined = $state();
  const key = Symbol(titleId);

  $effect(() => {
    if (!dialog) return;
    if (open && !dialog.open) {
      dialog.showModal();
      const target = initialFocus ? dialog.querySelector<HTMLElement>(initialFocus) : null;
      target?.focus();
    } else if (!open && dialog.open) dialog.close();
  });

  $effect(() => {
    if (!open) return;
    untrack(() => {
      modals.stack = [...modals.stack, key];
    });
    return () => {
      modals.stack = modals.stack.filter((k) => k !== key);
    };
  });

  // Only a press that starts and ends on the backdrop closes the dialog
  // (not a text selection dragged out of it).
  let downOnBackdrop = false;
  function onBackdrop(e: MouseEvent) {
    if (e.target === dialog && downOnBackdrop) open = false;
    downOnBackdrop = false;
  }
</script>

<!-- Native <dialog> gives us focus trapping, Escape and top-layer for free. -->
<dialog
  bind:this={dialog}
  aria-labelledby={titleId}
  aria-describedby={description ? descId : undefined}
  onclose={() => (open = false)}
  onpointerdown={(e) => (downOnBackdrop = e.target === dialog)}
  onclick={onBackdrop}
  class="m-auto max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] overflow-y-auto {wide ? 'max-w-3xl' : 'max-w-lg'} rounded-2xl border border-border bg-card p-0 text-foreground shadow-xl backdrop:bg-black/40"
>
  {#if open}
    <div class="flex flex-col gap-4 p-5">
      <div class="flex items-start justify-between gap-4">
        <!-- min-w-0 + wrap-anywhere: a long URL or token in the text wraps
             instead of widening the dialog (it would scroll sideways). -->
        <div class="min-w-0 flex-1">
          <h2 id={titleId} class="text-base font-semibold wrap-anywhere">{title}</h2>
          {#if description}<p id={descId} class="mt-1 text-sm wrap-anywhere text-muted-foreground">{description}</p>{/if}
        </div>
        <button
          type="button"
          class="relative -m-1 rounded-md p-1 text-muted-foreground hover:bg-accent hover:text-foreground active:bg-accent pointer-coarse:after:absolute pointer-coarse:after:-inset-2"
          aria-label="닫기"
          data-tooltip="닫기"
          data-tooltip-kbd="Esc"
          onclick={() => (open = false)}
        >
          <X class="size-4" />
        </button>
      </div>
      {@render children()}
      {#if footer}
        <div class="flex justify-end gap-2">{@render footer()}</div>
      {/if}
    </div>
    <Toast dialog={key} />
  {/if}
</dialog>
