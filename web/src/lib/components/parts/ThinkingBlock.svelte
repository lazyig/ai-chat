<script lang="ts">
  // A thinking summary: expanded with the elapsed time while the model
  // thinks, collapsed once the answer text starts (the user can reopen it).
  import ChevronRight from '@lucide/svelte/icons/chevron-right';
  import Brain from '@lucide/svelte/icons/brain';
  import Markdown from './Markdown.svelte';

  let {
    text,
    active = false,
    answering = false,
  }: {
    text: string;
    /** This block is still receiving thinking (the message is streaming and nothing follows it yet). */
    active?: boolean;
    /** The answer text has started (collapse automatically). */
    answering?: boolean;
  } = $props();

  // undefined = follow the automatic state; a click pins it.
  let pinned = $state<boolean | undefined>(undefined);
  const open = $derived(pinned ?? (active && !answering));

  let started = $state(Date.now());
  let now = $state(Date.now());
  let elapsed = $state(0);
  $effect(() => {
    if (!active) return;
    started = Date.now();
    now = started;
    const t = setInterval(() => (now = Date.now()), 1000);
    return () => {
      clearInterval(t);
      elapsed = Math.round((Date.now() - started) / 1000);
    };
  });
  const secs = $derived(Math.max(0, Math.round((now - started) / 1000)));
  const label = $derived(active ? `생각 중… ${secs}초` : elapsed > 0 ? `생각 과정 · ${elapsed}초` : '생각 과정');
</script>

<div class="my-2 rounded-xl border border-border/70 bg-muted/30 text-sm" data-thinking>
  <button
    type="button"
    class="flex w-full items-center gap-1.5 px-3 py-2 text-left text-muted-foreground select-none hover:text-foreground"
    aria-expanded={open}
    data-tooltip={open ? '생각 과정 접기' : '생각 과정 펼치기'}
    onclick={() => (pinned = !open)}
  >
    <Brain class="size-4 shrink-0 {active ? 'animate-pulse' : ''}" />
    <span class="flex-1 tabular-nums">{label}</span>
    <ChevronRight class="size-4 shrink-0 transition-transform {open ? 'rotate-90' : ''}" />
  </button>
  {#if open}
    <div class="thinking-body max-h-96 overflow-y-auto border-t border-border/70 px-3 py-2 text-muted-foreground">
      {#if text}
        <Markdown content={text} streaming={active} />
      {:else}
        <span class="text-xs">요약을 기다리는 중…</span>
      {/if}
    </div>
  {/if}
</div>
