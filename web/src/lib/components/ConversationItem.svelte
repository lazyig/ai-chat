<script lang="ts">
  import Ellipsis from '@lucide/svelte/icons/ellipsis';
  import Pencil from '@lucide/svelte/icons/pencil';
  import Trash from '@lucide/svelte/icons/trash';
  import Copy from '@lucide/svelte/icons/copy';
  import Download from '@lucide/svelte/icons/download';
  import LoaderCircle from '@lucide/svelte/icons/loader-circle';
  import CircleAlert from '@lucide/svelte/icons/circle-alert';
  import Menu from './ui/Menu.svelte';
  import { link, router } from '../router.svelte';
  import { chat } from '../state/chat.svelte';
  import { mode } from '../mode.svelte';
  import { highlightTitle } from '../state/conversations.svelte';
  import type { MenuItem } from './ui/Menu.svelte';
  import type { Conversation } from '../types';

  let {
    conversation,
    active = false,
    onRename,
    onDelete,
    onNavigate,
    query = '',
  }: {
    conversation: Conversation;
    active?: boolean;
    /** Sidebar search: matching parts of the title are highlighted. */
    query?: string;
    onRename: (title: string) => Promise<void>;
    onDelete: () => void;
    onNavigate?: () => void;
  } = $props();

  let editing = $state(false);
  let draft = $state('');
  let menuOpen = $state(false);
  let input: HTMLInputElement | undefined = $state();
  let anchor: HTMLAnchorElement | undefined = $state();

  const titleParts = $derived(highlightTitle(conversation.title || '새 대화', query));
  // Generating in this tab, or a result not seen yet (finished while another conversation was open).
  const activity = $derived(chat.activity(conversation.id));
  const activityText = { streaming: '생성 중', done: '새 응답', error: '응답 오류' } as const;

  const menuItems = $derived.by<MenuItem[]>(() => {
    const out: MenuItem[] = [
      { label: '이름 변경', icon: Pencil, onSelect: startRename },
      { label: '마크다운으로 복사', icon: Copy, onSelect: () => chat.exportConversation(conversation.id, 'copy') },
      { label: '내보내기 (.md)', icon: Download, onSelect: () => chat.exportConversation(conversation.id, 'download') },
    ];
    // Guests delete only when the link's policy allows it.
    if (mode.canDelete) out.push({ separator: true }, { label: '삭제', icon: Trash, onSelect: onDelete, danger: true });
    return out;
  });

  /** After renaming, focus returns to the item (the input is gone). */
  function refocus() {
    queueMicrotask(() => anchor?.focus());
  }

  function startRename() {
    draft = conversation.title;
    editing = true;
    queueMicrotask(() => {
      input?.focus();
      input?.select();
    });
  }

  async function commit(e?: FocusEvent) {
    if (!editing) return;
    editing = false;
    // Blur to elsewhere (a click) keeps that focus; Enter returns it here.
    if (!e) refocus();
    const t = draft.trim();
    if (t && t !== conversation.title) await onRename(t);
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.isComposing || e.keyCode === 229) return; // IME composition (e.g. Korean)
    if (e.key === 'Enter') {
      e.preventDefault();
      commit();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      editing = false;
      refocus();
    }
  }
</script>

<li class="group relative" data-conversation-row={conversation.id}>
  {#if editing}
    <input
      bind:this={input}
      bind:value={draft}
      onkeydown={onKeydown}
      onblur={(e) => commit(e)}
      maxlength="200"
      aria-label="대화 이름"
      class="h-9 w-full rounded-lg border border-primary/60 bg-background px-2.5 text-sm outline-none pointer-coarse:h-10"
    />
  {:else}
    <a
      bind:this={anchor}
      href={router.href(`/c/${conversation.id}`)}
      onclick={(e) => {
        link(e);
        onNavigate?.();
      }}
      aria-current={active ? 'page' : undefined}
      class="flex h-9 items-center gap-1.5 rounded-lg pr-9 pl-2.5 text-sm hover:bg-accent pointer-coarse:h-10 pointer-coarse:pr-11 {active || menuOpen ? 'bg-accent font-medium' : ''}"
    >
      <!-- Matches are underlined, not tinted: a background would still paint
           under the ellipsis when the match is cut off. -->
      <span class="min-w-0 truncate"
        >{#each titleParts as p, i (i)}{#if p.match}<mark class="bg-transparent font-semibold text-inherit underline decoration-primary/70 decoration-2 underline-offset-[3px]">{p.text}</mark
            >{:else}{p.text}{/if}{/each}</span
      >
      {#if activity}
        <span class="ml-auto inline-flex size-4 shrink-0 items-center justify-center" data-activity={activity} data-tooltip={activityText[activity]}>
          {#if activity === 'streaming'}
            <LoaderCircle class="size-3.5 animate-spin text-muted-foreground motion-reduce:animate-none" aria-hidden="true" />
          {:else if activity === 'error'}
            <CircleAlert class="size-3.5 text-danger" aria-hidden="true" />
          {:else}
            <span class="size-2 rounded-full bg-primary" aria-hidden="true"></span>
          {/if}
          <span class="sr-only"> · {activityText[activity]}</span>
        </span>
      {/if}
    </a>
    <div
      class="absolute inset-y-0 right-0.5 flex items-center {active || menuOpen
        ? 'opacity-100'
        : 'md:can-hover:opacity-0 md:can-hover:group-hover:opacity-100 md:can-hover:focus-within:opacity-100'}"
    >
      <Menu
        bind:open={menuOpen}
        label="대화 메뉴"
        align="end"
        items={menuItems}
      >
        {#snippet trigger({ open, toggle, id })}
          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-md text-muted-foreground hover:bg-background/60 pointer-coarse:size-10 hover:text-foreground"
            aria-label="대화 메뉴"
            data-tooltip="대화 메뉴"
            aria-haspopup="menu"
            aria-expanded={open}
            aria-controls={id}
            onclick={toggle}
          >
            <Ellipsis class="size-4" />
          </button>
        {/snippet}
      </Menu>
    </div>
  {/if}
</li>
