<script lang="ts">
  // Full-size view of a message's images: Esc closes, ←/→ move, download
  // the original. Loaded lazily on first use.
  import X from '@lucide/svelte/icons/x';
  import ChevronLeft from '@lucide/svelte/icons/chevron-left';
  import ChevronRight from '@lucide/svelte/icons/chevron-right';
  import Download from '@lucide/svelte/icons/download';
  import { attachmentURL } from '../api';
  import { lightbox } from '../state/lightbox.svelte';
  import { untrack } from 'svelte';
  import Toast from './ui/Toast.svelte';
  import { modals } from './ui/modals.svelte';

  let dialog: HTMLDialogElement | undefined = $state();
  const current = $derived(lightbox.images[lightbox.index]);
  const many = $derived(lightbox.images.length > 1);

  $effect(() => {
    if (!dialog) return;
    if (lightbox.open && !dialog.open) dialog.showModal();
    else if (!lightbox.open && dialog.open) dialog.close();
  });

  // A modal like ui/Dialog: toasts raised meanwhile show inside it.
  const key = Symbol('lightbox');
  $effect(() => {
    if (!lightbox.open) return;
    untrack(() => {
      modals.stack = [...modals.stack, key];
    });
    return () => {
      modals.stack = modals.stack.filter((k) => k !== key);
    };
  });

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'ArrowLeft') {
      e.preventDefault();
      lightbox.step(-1);
    } else if (e.key === 'ArrowRight') {
      e.preventDefault();
      lightbox.step(1);
    }
  }

  // Touch: swipe sideways to move, down to close. Single-finger only, so a
  // pinch-zoom is left to the browser; mouse drags are not gestures.
  let swipe: { x: number; y: number } | null = null;
  function onTouchStart(e: TouchEvent) {
    const zoomed = (window.visualViewport?.scale ?? 1) > 1.01;
    swipe = e.touches.length === 1 && !zoomed ? { x: e.touches[0].clientX, y: e.touches[0].clientY } : null;
  }
  function onTouchMove(e: TouchEvent) {
    if (e.touches.length > 1) swipe = null;
  }
  function onTouchEnd(e: TouchEvent) {
    const s = swipe;
    swipe = null;
    const t = e.changedTouches[0];
    if (!s || !t || e.touches.length) return;
    const dx = t.clientX - s.x;
    const dy = t.clientY - s.y;
    if (many && Math.abs(dx) > 50 && Math.abs(dx) > Math.abs(dy) * 1.5) lightbox.step(dx < 0 ? 1 : -1);
    else if (dy > 80 && dy > Math.abs(dx) * 1.5) lightbox.close();
  }

  const btn = 'inline-flex size-10 items-center justify-center rounded-full bg-black/50 text-white hover:bg-black/70';
</script>

<!-- Native <dialog>: Escape, focus trap and top layer for free. -->
<dialog
  bind:this={dialog}
  aria-label={current ? current.filename : '이미지'}
  onclose={() => lightbox.close()}
  onkeydown={onKeydown}
  ontouchstart={onTouchStart}
  ontouchmove={onTouchMove}
  ontouchend={onTouchEnd}
  ontouchcancel={() => (swipe = null)}
  onclick={(e) => {
    if (e.target === dialog) lightbox.close();
  }}
  class="m-0 h-full max-h-none w-full max-w-none bg-transparent p-0 backdrop:bg-black/85"
  data-lightbox
>
  {#if lightbox.open && current}
    <div class="pointer-events-none flex h-full w-full items-center justify-center p-4 sm:p-12">
      <img src={attachmentURL(current.id)} alt={current.filename} class="pointer-events-auto max-h-full max-w-full rounded-md object-contain shadow-2xl" />
    </div>
    <div class="absolute top-[max(0.75rem,env(safe-area-inset-top))] right-[max(0.75rem,env(safe-area-inset-right))] flex gap-2">
      <a class={btn} href={attachmentURL(current.id, true)} download={current.filename} aria-label="원본 내려받기" data-tooltip="원본 내려받기" data-tooltip-side="bottom">
        <Download class="size-5" />
      </a>
      <button type="button" class={btn} aria-label="닫기" data-tooltip="닫기" data-tooltip-kbd="Esc" data-tooltip-side="bottom" onclick={() => lightbox.close()}>
        <X class="size-5" />
      </button>
    </div>
    {#if many}
      <button type="button" class="{btn} absolute top-1/2 left-[max(0.75rem,env(safe-area-inset-left))] -translate-y-1/2" aria-label="이전 이미지" data-tooltip="이전 이미지" data-tooltip-kbd="←" data-tooltip-side="right" onclick={() => lightbox.step(-1)}>
        <ChevronLeft class="size-6" />
      </button>
      <button type="button" class="{btn} absolute top-1/2 right-[max(0.75rem,env(safe-area-inset-right))] -translate-y-1/2" aria-label="다음 이미지" data-tooltip="다음 이미지" data-tooltip-kbd="→" data-tooltip-side="left" onclick={() => lightbox.step(1)}>
        <ChevronRight class="size-6" />
      </button>
    {/if}
    <div class="pointer-events-none absolute inset-x-0 bottom-[max(0.75rem,env(safe-area-inset-bottom))] truncate px-16 text-center text-sm text-white/80">
      {current.filename}{many ? ` · ${lightbox.index + 1} / ${lightbox.images.length}` : ''}
    </div>
  {/if}
  <Toast dialog={key} belowControls />
</dialog>
