<script lang="ts" module>
  export type MenuItem =
    | { label: string; icon?: import('svelte').Component<{ class?: string }>; onSelect: () => void; danger?: boolean; checked?: boolean }
    | { header: string; title?: string }
    | { separator: true };
</script>

<script lang="ts">
  import type { Snippet } from 'svelte';
  import Check from '@lucide/svelte/icons/check';

  let {
    items,
    trigger,
    align = 'start',
    side = 'bottom',
    label,
    open = $bindable(false),
    contentClass = '',
    rootClass = '',
  }: {
    items: MenuItem[];
    trigger: Snippet<[{ open: boolean; toggle: () => void; id: string }]>;
    align?: 'start' | 'end';
    side?: 'top' | 'bottom';
    label: string;
    open?: boolean;
    contentClass?: string;
    /** Classes of the wrapper (e.g. min-w-0 so a truncating trigger can shrink). */
    rootClass?: string;
  } = $props();

  const id = 'menu-' + Math.random().toString(36).slice(2, 9);
  let root: HTMLDivElement | undefined = $state();
  let content: HTMLDivElement | undefined = $state();
  // In the top layer (manual popover) the menu escapes scroll containers
  // that would clip it (the sidebar list, the home scroller) and the
  // drawer's transform; it is placed from the trigger's rect instead.
  const topLayer = typeof HTMLElement !== 'undefined' && 'showPopover' in HTMLElement.prototype;
  /** Gap to the trigger (mt-1) and minimum distance to the viewport edges. */
  const GAP = 4;
  const MARGIN = 8;

  // Preferred side, flipped when the other one has more room; the height
  // is capped to the room left (the content then scrolls).
  function place() {
    if (!root || !content) return;
    // The trigger itself: the wrapper can be narrower when it is squeezed.
    const r = (root.querySelector('[aria-haspopup]') ?? root).getBoundingClientRect();
    const vv = window.visualViewport;
    const vTop = (vv?.offsetTop ?? 0) + MARGIN;
    const vBottom = (vv ? vv.offsetTop + vv.height : innerHeight) - MARGIN;
    const vLeft = (vv?.offsetLeft ?? 0) + MARGIN;
    const vRight = (vv ? vv.offsetLeft + vv.width : innerWidth) - MARGIN;
    content.style.maxHeight = '';
    const { width, height } = content.getBoundingClientRect();
    const below = vBottom - r.bottom - GAP;
    const above = r.top - GAP - vTop;
    let s = side;
    if (s === 'bottom' ? height > below && above > below : height > above && below > above) s = s === 'bottom' ? 'top' : 'bottom';
    const room = Math.max(0, s === 'bottom' ? below : above);
    const h = Math.min(height, room);
    if (height > room) content.style.maxHeight = `${room}px`;
    content.style.top = `${s === 'bottom' ? r.bottom + GAP : r.top - GAP - h}px`;
    const x = align === 'end' ? r.right - width : r.left;
    content.style.left = `${Math.max(vLeft, Math.min(x, vRight - width))}px`;
  }

  function toggle() {
    open = !open;
  }

  function close(refocus: boolean) {
    open = false;
    // Not when the menu went away with its row (e.g. the item deleted it).
    if (refocus && root?.isConnected) (root.querySelector('[aria-haspopup]') as HTMLElement | null)?.focus();
  }

  $effect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      if (root && !root.contains(e.target as Node)) open = false;
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.isComposing) return;
      if (e.key === 'Escape') {
        // Handled here: the global Escape (stop generation, close the
        // drawer) must not see it.
        e.preventDefault();
        e.stopPropagation();
        close(true);
        return;
      }
      if (e.key === 'Tab') {
        // Back to the trigger; the browser then moves on from there.
        close(true);
        return;
      }
      const els = Array.from(content?.querySelectorAll<HTMLElement>('[role^=menuitem]') ?? []);
      if (els.length === 0) return;
      const i = els.indexOf(document.activeElement as HTMLElement);
      let next = -1;
      if (e.key === 'ArrowDown') next = (i + 1) % els.length;
      else if (e.key === 'ArrowUp') next = (i - 1 + els.length) % els.length;
      else if (e.key === 'Home') next = 0;
      else if (e.key === 'End') next = els.length - 1;
      if (next < 0) return;
      e.preventDefault();
      els[next].focus();
    };
    // Follow the trigger when something scrolls; close once a scroll
    // container has moved it out of sight.
    let frame = 0;
    const onScroll = (e: Event) => {
      const t = e.target;
      if (t instanceof Node && content?.contains(t)) return;
      if (t instanceof Element && root && t.contains(root)) {
        const a = root.getBoundingClientRect();
        const b = t.getBoundingClientRect();
        if (a.bottom <= b.top || a.top >= b.bottom || a.right <= b.left || a.left >= b.right) {
          open = false;
          return;
        }
      }
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(place);
    };
    const onResize = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(place);
    };
    let ro: ResizeObserver | undefined;
    if (topLayer && content) {
      content.showPopover();
      place();
      document.addEventListener('scroll', onScroll, { capture: true, passive: true });
      window.addEventListener('resize', onResize);
      window.visualViewport?.addEventListener('resize', onResize);
      if (typeof ResizeObserver !== 'undefined') {
        ro = new ResizeObserver(onResize);
        ro.observe(content);
      }
    }
    document.addEventListener('pointerdown', onDown, true);
    document.addEventListener('keydown', onKey);
    // Start on the checked item (e.g. the current model), else the first.
    queueMicrotask(() => {
      // Without the top layer, at least scroll the pane so the menu shows.
      if (!topLayer) content?.scrollIntoView?.({ block: 'nearest' });
      const first = content?.querySelector<HTMLElement>('[role=menuitemradio][aria-checked=true]') ?? content?.querySelector<HTMLElement>('[role^=menuitem]');
      first?.focus({ preventScroll: true });
      first?.scrollIntoView({ block: 'nearest' });
    });
    return () => {
      cancelAnimationFrame(frame);
      ro?.disconnect();
      document.removeEventListener('scroll', onScroll, { capture: true });
      window.removeEventListener('resize', onResize);
      window.visualViewport?.removeEventListener('resize', onResize);
      document.removeEventListener('pointerdown', onDown, true);
      document.removeEventListener('keydown', onKey);
    };
  });

  function select(fn: () => void) {
    // Focus the trigger first, so a dialog opened by fn returns focus there.
    close(true);
    fn();
  }
</script>

<div class="relative {rootClass}" bind:this={root}>
  {@render trigger({ open, toggle, id })}
  {#if open}
    <div
      bind:this={content}
      id={id}
      role="menu"
      aria-label={label}
      popover={topLayer ? 'manual' : undefined}
      class="z-50 min-w-44 overflow-y-auto rounded-xl border border-border bg-card p-1 text-foreground shadow-lg {topLayer
        ? 'fixed inset-auto m-0 max-w-[calc(100vw-1rem)]'
        : `absolute ${side === 'bottom' ? 'top-full mt-1' : 'bottom-full mb-1'} ${align === 'end' ? 'right-0' : 'left-0'}`} {contentClass}"
    >
      {#each items as item, i (i)}
        {#if 'separator' in item}
          <div class="my-1 h-px bg-border" role="separator"></div>
        {:else if 'header' in item}
          <div class="px-2.5 pt-2 pb-1 text-xs font-medium text-muted-foreground" data-tooltip={item.title}>{item.header}</div>
        {:else}
          <button
            type="button"
            role={item.checked === undefined ? 'menuitem' : 'menuitemradio'}
            aria-checked={item.checked}
            class="flex w-full items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-sm outline-none hover:bg-accent focus-visible:bg-accent active:bg-accent pointer-coarse:py-2.5 pointer-coarse:[@media(max-height:500px)]:py-1.5 {item.danger
              ? 'text-danger'
              : ''}"
            onclick={() => select(item.onSelect)}
          >
            {#if item.icon}<item.icon class="size-4 shrink-0" />{/if}
            <span class="flex-1 truncate">{item.label}</span>
            {#if item.checked}<Check class="size-4 shrink-0 text-primary" />{/if}
          </button>
        {/if}
      {/each}
    </div>
  {/if}
</div>
