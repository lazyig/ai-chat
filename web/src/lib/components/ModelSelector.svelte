<script lang="ts">
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import Menu, { type MenuItem } from './ui/Menu.svelte';
  import { models } from '../state/models.svelte';
  import { chat } from '../state/chat.svelte';
  import { conversations } from '../state/conversations.svelte';
  import { mode } from '../mode.svelte';

  let { disabled = false }: { disabled?: boolean } = $props();
  let open = $state(false);

  // The server refreshes provider model lists in the background (live
  // listing replaces the static fallback), so re-fetch when the menu opens.
  $effect(() => {
    if (open) models.load();
  });

  const items = $derived.by<MenuItem[]>(() => {
    const sel = chat.selected;
    const out: MenuItem[] = [];
    for (const p of models.providers) {
      if (models.providers.length > 1) out.push({ header: p.name, title: p.full_name });
      for (const m of p.models) {
        out.push({
          label: m.name,
          checked: sel.provider === p.id && sel.model === m.id,
          onSelect: () => chat.setModel(p.id, m.id),
        });
      }
    }
    if (out.length === 0) {
      if (models.error) {
        out.push(
          { header: '모델 목록을 불러오지 못했습니다' },
          { header: models.error },
          { separator: true },
          { label: '다시 시도', onSelect: () => void models.load() },
        );
      } else out.push({ header: '사용 가능한 모델이 없습니다' });
    }
    return out;
  });

  const view = $derived(chat.current);
  // Placeholder instead of a wrong name: before the model list first
  // arrived, and while a conversation loads that the sidebar row cannot
  // name the model of (a deep link before the list loaded). "모델 없음" is
  // kept for a list that loaded empty.
  const pending = $derived(
    (!models.loaded && !models.providers.length) ||
      (view.loading && !view.conversation && !conversations.items.some((x) => x.id === view.id && x.provider)),
  );
  const failed = $derived(!!models.error && !models.providers.length);
  const label = $derived(failed ? '모델 목록 오류' : models.label(chat.selected.provider, chat.selected.model));
</script>

{#snippet skeleton()}
  <span class="inline-flex h-8 w-24 shrink items-center px-2.5 max-sm:w-20 max-sm:px-1.5" data-model-pending>
    <span class="h-3.5 w-full animate-pulse rounded bg-accent motion-reduce:animate-none" aria-hidden="true"></span>
    <span class="sr-only">모델 불러오는 중</span>
  </span>
{/snippet}

{#if pending}
  {@render skeleton()}
{:else if !mode.canChooseModel}
  <!-- The share link fixes the model: a label, not a menu (design 8.2). -->
  <span
    class="inline-flex h-8 max-w-64 min-w-0 items-center rounded-lg px-2.5 text-sm text-muted-foreground max-sm:max-w-40 max-sm:px-1.5"
    data-tooltip="이 링크에서 쓰는 모델"
    data-model-label
  >
    <span class="truncate">{models.providers.length ? models.label(chat.selected.provider, chat.selected.model) : '모델 없음'}</span>
  </span>
{:else}
<Menu {items} bind:open label="모델 선택" side="top" align="end" contentClass="max-h-80 overflow-y-auto" rootClass="flex min-w-0">
  {#snippet trigger({ open, toggle, id })}
    <button
      type="button"
      class="relative inline-flex h-8 max-w-64 min-w-0 items-center gap-1 rounded-lg px-2.5 max-sm:max-w-40 max-sm:px-1.5 text-sm text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-50 pointer-coarse:after:absolute pointer-coarse:after:inset-x-0 pointer-coarse:after:-inset-y-1"
      aria-label="모델 선택: {label}"
      data-tooltip={failed ? `모델 목록을 불러오지 못했습니다\n${models.error}` : '모델 선택'}
      data-model-selector
      aria-haspopup="menu"
      aria-expanded={open}
      aria-controls={id}
      data-model-error={failed ? '' : undefined}
      disabled={disabled || !view.ready}
      onclick={toggle}
    >
      <span class="truncate {failed ? 'text-danger' : ''}">{label}</span>
      <ChevronDown class="size-3.5 shrink-0" />
    </button>
  {/snippet}
</Menu>
{/if}
