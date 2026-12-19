<script lang="ts">
  import X from '@lucide/svelte/icons/x';
  import { ui } from '../../state/ui.svelte';
  import { modals } from './modals.svelte';

  let {
    dialog,
    belowControls = false,
    bannerHeight = 0,
  }: {
    /** Set by ui/Dialog: this copy shows the toasts while that dialog is the innermost modal. */
    dialog?: symbol;
    /** Inside a full-screen modal with its own top bar (the lightbox): start below it. */
    belowControls?: boolean;
    /** Height (px) of the app banner above the header (session expired, new version). */
    bannerHeight?: number;
  } = $props();

  // Content outside a modal dialog is inert (and dimmed), so while one is
  // open the toasts render inside it instead of here.
  const active = $derived(dialog ? modals.stack.at(-1) === dialog : modals.stack.length === 0);
  const toasts = $derived(active ? ui.toasts : []);

  function hovered(el: Element): boolean {
    try {
      return el.matches(':hover');
    } catch {
      return false;
    }
  }
</script>

<!-- Always rendered, so screen readers pick up toasts added later.
     Toasts show at the top, under the header (and the banner above it):
     the bottom of the screen holds the composer with a restored draft, the
     message editor and the virtual keyboard, which a toast must not cover
     (error toasts with an action stay until dismissed). -->
<div
  class="pointer-events-none fixed left-1/2 z-50 flex w-[min(28rem,calc(100%-2rem))] -translate-x-1/2 flex-col items-center gap-2 {dialog
    ? belowControls
      ? 'top-[calc(env(safe-area-inset-top)+4rem)]'
      : 'top-[calc(env(safe-area-inset-top)+0.75rem)]'
    : 'top-[calc(env(safe-area-inset-top)+3.75rem)] [@media(max-height:500px)]:top-[calc(env(safe-area-inset-top)+3rem)]'}"
  style:top={!dialog && bannerHeight > 0 ? `calc(${bannerHeight}px + 3.75rem)` : null}
  data-solid
  role="status"
  aria-live="polite"
  aria-relevant="additions text"
>
  {#each toasts as t (t.id)}
    <!-- The timer waits while the pointer or focus is on the toast (WCAG 2.2.1);
         passive listeners, not an interaction of their own. -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      data-toast={t.id}
      onpointerenter={() => ui.hold(t.id)}
      onpointerleave={(e) => {
        if (!e.currentTarget.contains(document.activeElement)) ui.release(t.id);
      }}
      onfocusin={() => ui.hold(t.id)}
      onfocusout={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null) && !hovered(e.currentTarget)) ui.release(t.id);
      }}
      onkeydown={(e) => {
        // Esc closes the focused toast (not a dialog behind it, nor the generation).
        if (e.key !== 'Escape' || e.isComposing) return;
        e.preventDefault();
        ui.dismiss(t.id);
      }}
      class="pointer-events-auto flex max-w-full items-center gap-3 rounded-lg px-4 py-2 text-sm shadow-lg {t.kind === 'error'
        ? 'bg-danger text-danger-foreground'
        : 'bg-foreground text-background'}"
    >
      <span class="min-w-0 flex-1 break-words">
        {t.text}
        {#if t.detail}<span class="block text-xs opacity-85 select-all">{t.detail}</span>{/if}
      </span>
      {#if t.action}
        <button
          type="button"
          class="relative shrink-0 rounded-md px-1.5 py-0.5 font-medium underline underline-offset-2 hover:opacity-85 active:opacity-70 pointer-coarse:after:absolute pointer-coarse:after:-inset-x-1 pointer-coarse:after:-inset-y-2"
          onclick={() => {
            ui.dismiss(t.id);
            t.action?.run();
          }}
        >
          {t.action.label}
        </button>
      {/if}
      <button
        type="button"
        class="relative -mr-1.5 shrink-0 rounded-md p-1 opacity-75 hover:opacity-100 active:opacity-100 pointer-coarse:after:absolute pointer-coarse:after:-inset-2.5"
        aria-label="알림 닫기"
        aria-keyshortcuts="Escape"
        data-tooltip="알림 닫기"
        onclick={() => ui.dismiss(t.id)}
      >
        <X class="size-3.5" />
      </button>
    </div>
  {/each}
</div>

{#if !dialog}<div class="sr-only" aria-live="polite" role="log">{ui.announcement}</div>{/if}
