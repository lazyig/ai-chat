<script lang="ts">
  // The chat shell shared by the owner app and guest mode: banner, sidebar
  // (drawer on mobile), the main area, app-wide dialogs, lightbox and
  // toasts, plus the global shortcuts and the route -> chat view sync.
  import { untrack, type Snippet } from 'svelte';
  import Sidebar from './Sidebar.svelte';
  import ChatPage from './ChatPage.svelte';
  import Toast from './ui/Toast.svelte';
  import Banner from './Banner.svelte';
  import ConversationDialogs from './ConversationDialogs.svelte';
  import { chat } from '../state/chat.svelte';
  import type { ChatView } from '../state/chatView.svelte';
  import { conversations } from '../state/conversations.svelte';
  import { focusComposer, ui } from '../state/ui.svelte';
  import { router } from '../router.svelte';
  import { lightbox } from '../state/lightbox.svelte';
  import { mode } from '../mode.svelte';
  import '../state/theme.svelte';

  let {
    main,
    onVisible,
  }: {
    /** Replaces the chat page (owner share pages); null/undefined shows the chat. */
    main?: Snippet | null;
    /** The tab became visible again. */
    onVisible?: () => void;
  } = $props();

  // The lightbox is loaded on first use (keeps it out of the main chunk).
  const loadLightbox = () => import('./Lightbox.svelte');
  let lightboxUsed = $state(false);
  $effect(() => {
    if (lightbox.open) lightboxUsed = true;
  });

  // Route -> chat view (share pages leave the chat as it is).
  $effect(() => {
    const r = router.route;
    if (r.name === 'conversation') {
      if (chat.current.id !== r.id) chat.open(r.id);
    } else if (r.name === 'home') {
      chat.openDraft();
    }
  });

  // An old conversation opened by its address: list it (its page may not be
  // loaded yet) so the sidebar shows it as active.
  $effect(() => {
    const c = chat.current.conversation;
    if (c && !chat.current.notFound) conversations.ensureListed(c);
  });

  // Tab title while the tab is hidden: '● ' while the open conversation
  // generates, then '✓ ' (finished) or '⚠ ' (failed) until the tab is seen
  // again; '✓ '/'⚠ ' also when another conversation of this tab finished meanwhile.
  let finished = $state<'' | 'done' | 'error'>('');
  /** Background results (chat.unseenCount, and errors among them) when the tab was hidden. */
  let hiddenBase = $state({ unseen: 0, errors: 0 });
  const unseenErrors = () => conversations.items.reduce((n, c) => n + (chat.activity(c.id) === 'error' ? 1 : 0), 0);
  $effect(() => {
    if (ui.hidden) hiddenBase = untrack(() => ({ unseen: chat.unseenCount, errors: unseenErrors() }));
    else finished = '';
  });
  // The open conversation's turn ending while hidden. A turn that failed to
  // start leaves no error message, but shows an error toast.
  let turnView: ChatView | null = null;
  let wasStreaming = false;
  let toastMark = 0;
  const lastToastId = () => ui.toasts.reduce((n, t) => Math.max(n, t.id), 0);
  $effect(() => {
    const v = chat.current;
    const streaming = v.streaming;
    untrack(() => {
      if (v !== turnView) {
        turnView = v; // another conversation: its own title
        finished = '';
      } else if (wasStreaming && !streaming && ui.hidden) {
        const failed = v.lastTurnFailed || ui.toasts.some((t) => t.kind === 'error' && t.id > toastMark);
        finished = failed ? 'error' : 'done';
      }
      if (streaming && !wasStreaming) toastMark = lastToastId();
      wasStreaming = streaming;
    });
  });
  const titleMark = $derived.by(() => {
    if (!ui.hidden) return '';
    if (chat.current.streaming) return '● ';
    if (finished) return finished === 'error' ? '⚠ ' : '✓ ';
    if (unseenErrors() > hiddenBase.errors) return '⚠ ';
    if (chat.unseenCount > hiddenBase.unseen) return '✓ ';
    return '';
  });
  const appName = $derived(mode.guest ? mode.label || '공유 채팅' : 'AI Chat');
  $effect(() => {
    const r = router.route;
    if (r.name === 'shares' || r.name === 'share') {
      document.title = `공유 링크 · ${appName}`;
      return;
    }
    if (r.name === 'connectors') {
      document.title = `커넥터 · ${appName}`;
      return;
    }
    const v = chat.current;
    const base = v.notFound ? '찾을 수 없음' : v.conversation?.title || (v.id ? appName : '새 대화');
    const name = base === appName ? base : `${base} · ${appName}`;
    document.title = titleMark + name;
  });

  // Back from the background / offline: the conversation may have changed elsewhere.
  function onVisibility() {
    if (!document.hidden) {
      chat.resync();
      onVisible?.();
    }
  }

  // Mobile drawer: a modal over the inert page. Focus moves into it on open
  // (the panel, not the search field: that would pop up the keyboard) and
  // back to the opener when it closes, unless focus already went elsewhere.
  const drawerModal = $derived(ui.isMobile && ui.drawerOpen);
  let bannerHeight = $state(0);
  let drawer: HTMLElement | undefined = $state();
  $effect(() => {
    if (!drawerModal || !drawer) return;
    const panel = drawer;
    const opener = document.activeElement as HTMLElement | null;
    // The panel and its backdrop (a tap on it may focus it before it turns inert).
    const scope = panel.parentElement ?? panel;
    panel.focus({ preventScroll: true });
    return () => {
      const a = document.activeElement;
      if (opener?.isConnected && (!a || a === document.body || scope.contains(a))) opener.focus({ preventScroll: true });
    };
  });

  function isTyping(t: EventTarget | null): boolean {
    const el = t as HTMLElement | null;
    return !!el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
  }
  const dialogOpen = () => document.querySelector('dialog[open]') !== null;

  // Global shortcuts. Menus, dialogs and inline editors handle (and
  // preventDefault) their own Escape first.
  //   Ctrl/Cmd+Shift+O  new chat
  //   Ctrl/Cmd+K        search conversation titles (opens the sidebar)
  //   Esc               close the mobile drawer, else stop the generation
  //   /                 focus the composer (when not typing)
  function onKeydown(e: KeyboardEvent) {
    if (e.defaultPrevented || e.isComposing) return;
    const mod = e.ctrlKey || e.metaKey;
    // Search: ⌘K on Apple (Ctrl+K stays the readline/kill-line key there).
    const searchMod = /Mac|iPhone|iPad/.test(navigator.platform) ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
    if (mod && e.shiftKey && !e.altKey && e.code === 'KeyO') {
      e.preventDefault();
      if (dialogOpen()) return;
      ui.drawerOpen = false;
      chat.openDraft();
      router.navigate('/');
      setTimeout(focusComposer);
      return;
    }
    if (searchMod && !e.shiftKey && !e.altKey && e.code === 'KeyK') {
      if (dialogOpen()) return;
      e.preventDefault();
      if (ui.isMobile) ui.drawerOpen = true;
      else if (!ui.sidebarOpen) ui.toggleSidebar();
      // After the sidebar is no longer inert (and the drawer moved focus in).
      setTimeout(() => {
        const input = document.querySelector<HTMLInputElement>('input[data-sidebar-search]');
        input?.focus();
        input?.select();
      });
      return;
    }
    if (e.key === 'Escape') {
      if (dialogOpen()) return; // the dialog closes itself
      if (ui.drawerOpen) {
        ui.drawerOpen = false;
      } else if (chat.current.generating) {
        e.preventDefault();
        chat.stop();
      }
      return;
    }
    if (e.key === '/' && !mod && !e.altKey && !isTyping(e.target) && !dialogOpen()) {
      e.preventDefault();
      focusComposer();
    }
  }
</script>

<svelte:window onkeydown={onKeydown} ononline={() => chat.resync()} />
<!-- A touchstart listener makes iOS Safari apply :active (press feedback). -->
<svelte:document onvisibilitychange={onVisibility} ontouchstart={() => {}} />

<div class="flex h-full flex-col overflow-hidden">
  <!-- Measured: the toasts start below the banner and the header. -->
  <div class="shrink-0" inert={drawerModal} bind:offsetHeight={bannerHeight}><Banner /></div>
  <div class="flex min-h-0 flex-1 overflow-hidden">
    {#if ui.isMobile}
      <!-- Mobile drawer -->
      <div inert={!ui.drawerOpen}>
        <button
          type="button"
          tabindex="-1"
          aria-label="사이드바 닫기"
          class="fixed inset-0 z-40 bg-black/40 transition-opacity duration-200 {ui.drawerOpen ? 'opacity-100' : 'pointer-events-none opacity-0'}"
          onclick={() => (ui.drawerOpen = false)}
        ></button>
        <div
          bind:this={drawer}
          role="dialog"
          aria-modal="true"
          aria-label="사이드바"
          tabindex="-1"
          class="fixed inset-y-0 left-0 z-50 shadow-xl outline-none transition-transform duration-200 {ui.drawerOpen ? 'translate-x-0' : '-translate-x-full'}"
        >
          <Sidebar />
        </div>
      </div>
    {:else}
      <aside
        class="shrink-0 overflow-hidden border-r border-border transition-[width] duration-200 {ui.sidebarOpen ? 'w-[calc(260px+env(safe-area-inset-left))]' : 'w-0 border-r-0'}"
        inert={!ui.sidebarOpen}
      >
        <Sidebar />
      </aside>
    {/if}

    <main class="flex min-w-0 flex-1" inert={drawerModal}>
      {#if main}
        {@render main()}
      {:else}
        <ChatPage />
      {/if}
    </main>
  </div>
</div>

<ConversationDialogs />
{#if lightboxUsed}
  {#await loadLightbox() then m}
    <m.default />
  {/await}
{/if}
<Toast {bannerHeight} />
