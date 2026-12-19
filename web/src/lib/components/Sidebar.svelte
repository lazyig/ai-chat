<script lang="ts">
  import PanelLeft from '@lucide/svelte/icons/panel-left';
  import Search from '@lucide/svelte/icons/search';
  import X from '@lucide/svelte/icons/x';
  import SquarePen from '@lucide/svelte/icons/square-pen';
  import Plug from '@lucide/svelte/icons/plug';
  import Share2 from '@lucide/svelte/icons/share-2';
  import EmptyChats from './art/EmptyChats.svelte';
  import NoMatch from './art/NoMatch.svelte';
  import ConversationItem from './ConversationItem.svelte';
  import ThemeToggle from './ThemeToggle.svelte';
  import Button from './ui/Button.svelte';
  import { conversations, filterByTitle, groupByDate } from '../state/conversations.svelte';
  import { chat } from '../state/chat.svelte';
  import { focusComposer, ui } from '../state/ui.svelte';
  import { router } from '../router.svelte';
  import { mode } from '../mode.svelte';
  import { formatShortcut } from '../tooltipCore';

  const mobile = $derived(ui.isMobile);

  let query = $state('');
  const searching = $derived(query.trim() !== '');
  // "Today"/"Yesterday" move at midnight: re-group then.
  let now = $state(new Date());
  $effect(() => {
    const n = now;
    const next = new Date(n.getFullYear(), n.getMonth(), n.getDate() + 1, 0, 0, 1).getTime() - Date.now();
    const t = setTimeout(() => (now = new Date()), Math.max(1000, next));
    return () => clearTimeout(t);
  });
  const groups = $derived(groupByDate(filterByTitle(conversations.items, query), now));
  const matchCount = $derived(searching ? groups.reduce((n, g) => n + g.items.length, 0) : 0);
  const searchDone = $derived(!(searching && conversations.hasMore && !conversations.moreError));

  // Screen readers: the number of matches once typing pauses (the list
  // itself changes silently).
  $effect(() => {
    if (!searching || !searchDone) return;
    const text = matchCount ? `대화 ${matchCount}개` : '제목이 일치하는 대화가 없습니다.';
    const t = setTimeout(() => ui.announce(text), 400);
    return () => clearTimeout(t);
  });

  // Titles are filtered client-side, so a search needs every page.
  $effect(() => {
    if (searching && conversations.hasMore) conversations.loadAll();
  });

  // Infinite scroll: load the next page when the end of the list is near.
  // Observed anew after each page: if the end is still in view (a short
  // page, or the active row kept in view), the next one loads too.
  let sentinel: HTMLDivElement | undefined = $state();
  $effect(() => {
    void conversations.items.length;
    if (!sentinel) return;
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) conversations.loadMore();
      },
      { rootMargin: '200px' },
    );
    io.observe(sentinel);
    return () => io.disconnect();
  });

  let list: HTMLDivElement | undefined = $state();
  let searchInput: HTMLInputElement | undefined = $state();
  const rowLinks = () => (list ? [...list.querySelectorAll<HTMLAnchorElement>('[data-conversation-row] > a')] : []);

  // Search: Esc clears, a second Esc leaves the search (desktop: back to the
  // composer; the drawer just closes), ArrowDown moves to the first result,
  // Enter opens it.
  function onSearchKeydown(e: KeyboardEvent) {
    if (e.isComposing || e.keyCode === 229) return; // IME composition (e.g. Korean)
    if (e.key === 'Escape' && query) {
      e.preventDefault(); // handled: don't stop a generation / close the drawer
      query = '';
    } else if (e.key === 'Escape' && !mobile) {
      e.preventDefault(); // leaving the search must not stop a generation
      searchInput?.blur();
      if (finePointer()) focusComposer();
    } else if (e.key === 'ArrowDown') {
      const first = rowLinks()[0];
      if (first) {
        e.preventDefault();
        first.focus();
      }
    } else if (e.key === 'Enter' && searching) {
      const first = rowLinks()[0];
      if (first) {
        e.preventDefault();
        first.click();
      }
    }
  }

  // ArrowUp/ArrowDown move between conversation links (up from the first one: back to search).
  function onListKeydown(e: KeyboardEvent) {
    if ((e.key !== 'ArrowDown' && e.key !== 'ArrowUp') || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
    const t = e.target as HTMLElement;
    if (!(t instanceof HTMLAnchorElement) || !t.parentElement?.hasAttribute('data-conversation-row')) return;
    const links = rowLinks();
    const i = links.indexOf(t);
    if (i < 0) return;
    e.preventDefault();
    if (e.key === 'ArrowDown') links[i + 1]?.focus();
    else (links[i - 1] ?? searchInput)?.focus();
  }

  const activeId = $derived(router.route.name === 'conversation' ? router.route.id : '');
  const shown = $derived(mobile ? ui.drawerOpen : ui.sidebarOpen);

  // Keep the active row in view after it changes or the sidebar opens. Only
  // for a moment (older pages loading in above it may push it out again),
  // and never once the user scrolls or touches the list.
  let revealUntil = 0;
  $effect(() => {
    void activeId;
    if (shown) revealUntil = performance.now() + 2500;
  });
  $effect(() => {
    void groups;
    void activeId;
    void shown;
    // After the DOM is updated (and older pages are laid out).
    requestAnimationFrame(reveal);
  });
  function reveal() {
    if (!shown || !list || performance.now() > revealUntil) return;
    const row = list.querySelector<HTMLElement>('a[aria-current="page"]');
    if (!row) return;
    // Not scrollIntoView: that also scrolls overflow-hidden ancestors (the shell).
    const box = list.getBoundingClientRect();
    const r = row.getBoundingClientRect();
    const header = 28; // the sticky group heading
    if (r.top < box.top + header || r.bottom > box.bottom) {
      list.scrollTop += r.top - box.top - (box.height - r.height) / 2;
    }
  }
  const stopReveal = () => (revealUntil = 0);
  // Typing a search: the results start at the top (not at the active row).
  function onSearchInput(e: Event & { currentTarget: HTMLInputElement }) {
    stopReveal();
    if (list && e.currentTarget.value.trim()) list.scrollTop = 0;
  }

  const finePointer = () => typeof matchMedia === 'function' && matchMedia('(pointer: fine)').matches;

  // Like Ctrl+Shift+O: the composer gets focus (not on touch: no keyboard
  // popping up). An empty new chat stays as it is, with its draft.
  function newChat() {
    chat.openDraft();
    router.navigate('/');
    ui.drawerOpen = false;
    if (finePointer()) setTimeout(focusComposer);
  }

  const apple = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
  const searchKbd = formatShortcut('Ctrl+K', apple);

  const loadGuestFooter = () => import('./GuestFooter.svelte');
  const sharesActive = $derived(router.route.name === 'shares' || router.route.name === 'share');
  const connectorsActive = $derived(router.route.name === 'connectors');
  function openPage(path: string) {
    router.navigate(path);
    ui.drawerOpen = false;
  }
</script>

<!-- The left inset (landscape notch) is padding inside the fixed width: the
     docked <aside> clips to 260px. -->
<nav class="flex h-full w-[calc(260px+env(safe-area-inset-left))] flex-col bg-sidebar pt-[env(safe-area-inset-top)] pl-[env(safe-area-inset-left)]" aria-label="대화 목록">
  <div class="flex h-14 shrink-0 items-center justify-between px-3 [@media(max-height:500px)]:h-11">
    {#if mode.guest}
      <span class="min-w-0 truncate pl-1 text-[15px] font-semibold tracking-tight" data-tooltip={mode.label ? '공유 링크: ' + mode.label : undefined}>{mode.label || '공유 채팅'}</span>
    {:else}
      <span class="pl-1 text-[15px] font-semibold tracking-tight">AI Chat</span>
    {/if}
    <Button
      variant="ghost"
      size="icon-sm"
      aria-label={mobile ? '사이드바 닫기' : '사이드바 접기'}
      data-tooltip={mobile ? '사이드바 닫기' : '사이드바 접기'}
      data-tooltip-side="bottom"
      onclick={() => (mobile ? (ui.drawerOpen = false) : ui.toggleSidebar())}
    >
      <PanelLeft class="size-4" />
    </Button>
  </div>

  <div class="px-2 pb-2">
    <button
      type="button"
      onclick={newChat}
      data-new-chat
      data-tooltip="새 대화"
      data-tooltip-kbd="Ctrl+Shift+O"
      aria-keyshortcuts="Control+Shift+O"
      class="flex h-9 w-full items-center gap-2 rounded-lg px-2.5 text-sm font-medium text-primary hover:bg-accent pointer-coarse:h-10"
    >
      <SquarePen class="size-4" />
      새 대화
    </button>
  </div>

  <div class="px-2 pb-1">
    <label class="relative flex items-center">
      <span class="sr-only">대화 제목 검색</span>
      <Search class="pointer-events-none absolute left-2.5 size-3.5 text-muted-foreground" />
      <input
        bind:this={searchInput}
        type="search"
        bind:value={query}
        onkeydown={onSearchKeydown}
        oninput={onSearchInput}
        placeholder="제목으로 검색"
        aria-keyshortcuts="Control+K Meta+K"
        data-sidebar-search
        class="peer h-8 w-full rounded-lg border border-transparent bg-accent/60 pr-7 pl-8 text-sm outline-none placeholder:text-muted-foreground focus:border-primary/60 focus:bg-background [&::-webkit-search-cancel-button]:hidden"
      />
      {#if !query}
        <kbd
          class="pointer-events-none absolute right-2 hidden font-sans text-[11px] text-muted-foreground/80 can-hover:inline peer-focus:hidden"
          aria-hidden="true">{searchKbd}</kbd
        >
      {/if}
      {#if query}
        <button
          type="button"
          class="absolute right-1 inline-flex size-6 items-center justify-center rounded-md text-muted-foreground hover:text-foreground pointer-coarse:after:absolute pointer-coarse:after:-inset-2"
          aria-label="검색어 지우기"
          data-tooltip="검색어 지우기"
          data-tooltip-kbd="Esc"
          onclick={() => (query = '')}
        >
          <X class="size-3.5" />
        </button>
      {/if}
    </label>
  </div>

  <!-- Arrow keys move between the links inside (onListKeydown). -->
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    bind:this={list}
    class="min-h-0 flex-1 scroll-pt-7 overflow-y-auto px-2 pb-2"
    onkeydown={(e) => {
      stopReveal();
      onListKeydown(e);
    }}
    onwheel={stopReveal}
    onpointerdown={stopReveal}
    ontouchstart={stopReveal}
  >
    {#if !conversations.loaded}
      <div class="space-y-2 px-2.5 pt-2" aria-hidden="true">
        {#each [1, 2, 3, 4] as i (i)}<div class="h-4 animate-pulse rounded bg-accent"></div>{/each}
      </div>
    {:else if conversations.error}
      <p class="px-2.5 pt-2 text-sm text-danger">
        {conversations.error}
        <button type="button" class="ml-1 font-medium underline" data-tooltip="대화 목록 다시 불러오기" onclick={() => conversations.load()}>다시 시도</button>
      </p>
    {:else if groups.length === 0 && !(searching && conversations.hasMore)}
      <div class="px-2.5 pt-6 text-center text-sm text-muted-foreground" data-list-empty>
        <div class="mb-2 flex justify-center">{#if searching}<NoMatch class="size-20" />{:else}<EmptyChats class="size-20" />{/if}</div>
        {searching ? '제목이 일치하는 대화가 없습니다.' : '아직 대화가 없습니다.'}
      </div>
    {/if}
    {#each groups as g (g.label)}
      <section class="mt-2 first:mt-0">
        <!-- Sticky within its section: the next group's heading pushes it out. -->
        <h3 class="sticky top-0 z-10 bg-sidebar px-2.5 pt-1.5 pb-1 text-xs font-medium text-muted-foreground">{g.label}</h3>
        <ul class="space-y-0.5">
          {#each g.items as c (c.id)}
            <ConversationItem
              conversation={c}
              active={c.id === activeId}
              {query}
              onRename={(t) => chat.rename(c.id, t)}
              onDelete={() => (ui.deleteTarget = c)}
              onNavigate={() => (ui.drawerOpen = false)}
            />
          {/each}
        </ul>
      </section>
    {/each}
    {#if conversations.loaded && !conversations.error && conversations.hasMore}
      <div bind:this={sentinel} class="px-2.5 pt-3 pb-1">
        {#if conversations.moreError}
          <button type="button" class="text-xs text-danger hover:underline" data-tooltip="이전 대화 다시 불러오기" onclick={() => conversations.loadMore()}>
            불러오기 실패 · 다시 시도
          </button>
        {:else if conversations.loadingMore}
          <div class="h-4 w-2/3 animate-pulse rounded bg-accent" aria-label="불러오는 중"></div>
        {:else}
          <button type="button" class="text-xs text-muted-foreground hover:text-foreground hover:underline" data-tooltip="이전 대화 더 불러오기" onclick={() => conversations.loadMore()}>
            더 보기
          </button>
        {/if}
      </div>
    {/if}
  </div>

  <div class="flex shrink-0 items-center justify-end flex-wrap gap-x-2 gap-y-1 border-t border-border px-3 pt-2.5 pb-[max(0.625rem,env(safe-area-inset-bottom))]">
    {#if mode.guest}
      <!-- Guest-only code stays out of the owner's main chunk. -->
      {#await loadGuestFooter() then m}<m.default />{/await}
    {:else}
      <button
        type="button"
        class="flex h-8 w-full items-center gap-2 rounded-lg px-2 text-sm whitespace-nowrap hover:bg-accent pointer-coarse:h-10 {connectorsActive ? 'bg-accent font-medium' : 'text-muted-foreground hover:text-foreground'}"
        aria-current={connectorsActive ? 'page' : undefined}
        data-tooltip="커넥터 (MCP) 관리"
        data-connectors-button
        onclick={() => openPage('/connectors')}
      >
        <Plug class="size-4" />
        커넥터
      </button>
      <button
        type="button"
        class="mr-auto inline-flex h-8 items-center gap-2 rounded-lg px-2 text-sm whitespace-nowrap hover:bg-accent pointer-coarse:h-10 {sharesActive ? 'bg-accent font-medium' : 'text-muted-foreground hover:text-foreground'}"
        aria-current={sharesActive ? 'page' : undefined}
        data-tooltip="공유 링크 관리"
        data-shares-button
        onclick={() => openPage('/shares')}
      >
        <Share2 class="size-4" />
        공유 링크
      </button>
    {/if}
    <ThemeToggle />
  </div>
</nav>
