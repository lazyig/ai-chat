<script lang="ts">
  // 2+ adjacent server tool calls as one row: "웹 검색 4회 · 페이지 2개 읽음 ·
  // 1개 오류". Open while a call runs (with the current query); expanding
  // lists every call with its full query or URL (SearchLine wrap).
  import ChevronRight from '@lucide/svelte/icons/chevron-right';
  import LoaderCircle from '@lucide/svelte/icons/loader-circle';
  import Search from '@lucide/svelte/icons/search';
  import SearchLine from './SearchLine.svelte';
  import { runningCall, toolCounts, toolErrors, type ToolCallPart } from '../../toolGroups';

  let { parts }: { parts: ToolCallPart[] } = $props();

  const listId = $props.id();
  const current = $derived(runningCall(parts));
  const counts = $derived(toolCounts(parts));
  const failed = $derived(toolErrors(parts));
  /** The user's choice wins; until then the row is open only while a call runs. */
  let chosen = $state<boolean | null>(null);
  const open = $derived(chosen ?? !!current);
</script>

<div class="my-1" data-tool-group>
  <button
    type="button"
    class="-mx-1 flex max-w-full min-w-0 items-center gap-1.5 rounded-md px-1 py-0.5 text-left text-sm text-muted-foreground select-none hover:bg-accent hover:text-foreground pointer-coarse:min-h-10"
    aria-expanded={open}
    aria-controls={listId}
    onclick={() => (chosen = !open)}
  >
    {#if current}
      <LoaderCircle class="size-3.5 shrink-0 animate-spin motion-reduce:animate-none" />
    {:else}
      <Search class="size-3.5 shrink-0" />
    {/if}
    <span class="min-w-0 truncate">
      {counts}{#if failed}<span aria-hidden="true">{' · '}</span><span class="text-danger"><span class="sr-only">, </span>{failed}개 오류</span>{/if}
    </span>
    <ChevronRight class="size-3.5 shrink-0 transition-transform motion-reduce:transition-none {open ? 'rotate-90' : ''}" />
  </button>
  <div id={listId} class="mt-0.5 border-l border-border pl-3" hidden={!open}>
    {#each parts as p (p.i)}
      <SearchLine part={p} wrap />
    {/each}
  </div>
</div>
