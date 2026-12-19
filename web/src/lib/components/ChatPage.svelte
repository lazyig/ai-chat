<script module lang="ts">
  /** Reading position of a cached view left while not at the bottom (restored on return). */
  type Anchor = { id: string; offset: number; lastId: string };
  const anchors = new WeakMap<object, Anchor>();
</script>

<script lang="ts">
  import ArrowDown from '@lucide/svelte/icons/arrow-down';
  import ArrowUpToLine from '@lucide/svelte/icons/arrow-up-to-line';
  import Logo from './art/Logo.svelte';
  import ChatMissing from './art/ChatMissing.svelte';
  import DropFiles from './art/DropFiles.svelte';
  import MenuIcon from '@lucide/svelte/icons/menu';
  import PanelLeft from '@lucide/svelte/icons/panel-left';
  import SquarePen from '@lucide/svelte/icons/square-pen';
  import Ellipsis from '@lucide/svelte/icons/ellipsis';
  import Pencil from '@lucide/svelte/icons/pencil';
  import Settings2 from '@lucide/svelte/icons/settings-2';
  import Copy from '@lucide/svelte/icons/copy';
  import Download from '@lucide/svelte/icons/download';
  import Trash from '@lucide/svelte/icons/trash';
  import { tick, untrack } from 'svelte';
  import Composer from './Composer.svelte';
  import MessageItem from './MessageItem.svelte';
  import Button from './ui/Button.svelte';
  import Menu, { type MenuItem } from './ui/Menu.svelte';
  import { chat } from '../state/chat.svelte';
  import { focusComposer, ui } from '../state/ui.svelte';
  import { link, router } from '../router.svelte';
  import { conversations } from '../state/conversations.svelte';
  import { relativeTime } from '../relativeTime';
  import { PIN_TOP, isTallAnswer, pinLayout, scrollToAnswerStart } from '../answerScroll';
  import { models } from '../state/models.svelte';
  import { dragHasFiles, filesOf } from '../state/attachments.svelte';
  import Paperclip from '@lucide/svelte/icons/paperclip';
  import { mode } from '../mode.svelte';


  const loadQuota = () => import('./QuotaIndicator.svelte');
  const view = $derived(chat.current);
  const isEmpty = $derived(!view.id && view.messages.length === 0);
  const lastUserIdx = $derived.by(() => {
    for (let i = view.messages.length - 1; i >= 0; i--) if (view.messages[i].role === 'user') return i;
    return -1;
  });
  // While loading, the sidebar row already knows the title. Not found (also
  // after a resync of a conversation deleted elsewhere): no title.
  const title = $derived(
    view.notFound ? '' : view.conversation?.title || (view.id ? conversations.items.find((x) => x.id === view.id)?.title || '' : '새 대화'),
  );
  /** Session expired before this conversation could be loaded (owner; drafts are kept). */
  const authBlocked = $derived(mode.owner && ui.authExpired && !!view.id && !view.conversation && !view.notFound);
  /** New chat: a few recent conversations to pick up (phones, or the sidebar is collapsed). */
  const recent = $derived(mode.guest ? [] : conversations.items.slice(0, 3));

  // Header menu for the current conversation (the sidebar is a drawer on mobile).
  let headerMenuOpen = $state(false);
  const headerItems = $derived.by<MenuItem[]>(() => {
    const c = view.conversation;
    if (!c) return [];
    const out: MenuItem[] = [{ label: '이름 변경', icon: Pencil, onSelect: () => (ui.renameTarget = c) }];
    // Guests never see the system prompt (design 1.9, 8.2).
    if (mode.owner) out.push({ label: '시스템 프롬프트', icon: Settings2, onSelect: () => (ui.promptOpen = true) });
    out.push(
      { label: '마크다운으로 복사', icon: Copy, onSelect: () => chat.exportConversation(c.id, 'copy') },
      { label: '내보내기 (.md)', icon: Download, onSelect: () => chat.exportConversation(c.id, 'download') },
    );
    if (mode.canDelete) out.push({ separator: true }, { label: '삭제', icon: Trash, danger: true, onSelect: () => (ui.deleteTarget = c) });
    return out;
  });

  let scroller: HTMLDivElement | undefined = $state();
  let column: HTMLDivElement | undefined = $state();
  let list: HTMLDivElement | undefined = $state();
  let stick = true; // follow new content while the user is near the bottom
  let atBottom = $state(true);

  function distanceFromBottom() {
    if (!scroller) return 0;
    return scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
  }

  let lastTop = 0;
  function onScroll() {
    if (!scroller) return;
    const top = scroller.scrollTop;
    atBottom = distanceFromBottom() < 80;
    // Only an upward scroll (the user) stops following the bottom. Scroll
    // events from our own scrollTo can arrive after content has grown again,
    // so "far from the bottom" alone is not a reliable signal. Our smooth
    // scroll to a sent prompt changes nothing.
    // A held prompt moved by a scroll that isn't ours (find in page, focus,
    // a selection drag, autoscroll) is the user taking over too. Not a clamp
    // to the scroll range's end (it shrank before the min-height followed).
    if (pinPhase === 3 && !autoScrolling && Math.abs(top - pinTop) > 2 && !(top < pinTop && distanceFromBottom() < 1)) releasePin();
    if (!autoScrolling) {
      // Following resumes only at the real end once the user took over: a
      // pinned prompt over a still short answer is the end of the scroll range
      // too (the answer row's min-height), and must not start following.
      const follow = atBottom && pinPhase === 0 && !pinBlank();
      if (top < lastTop - 2) stick = follow;
      else if (follow) stick = true;
    }
    lastTop = top;
    checkJumpStart();
    trackAnchor();
  }

  // "답변 처음으로" next to "맨 아래로" while reading inside a long last answer.
  let jumpStart = $state(false);
  function lastAnswer(): HTMLElement | null {
    const row = list?.lastElementChild as HTMLElement | null;
    return row?.dataset.role === 'assistant' ? row : null;
  }
  function checkJumpStart() {
    const row = lastAnswer();
    if (!row || !scroller) return void (jumpStart = false);
    const r = row.getBoundingClientRect();
    const s = scroller.getBoundingClientRect();
    jumpStart = r.top < s.top - 8 && r.bottom > s.top + s.height / 2 && isTallAnswer(row, scroller);
  }
  function jumpToStart() {
    const el = lastAnswer()?.querySelector<HTMLElement>('[data-answer]');
    releasePin();
    if (el) scrollToAnswerStart(el);
  }

  function scrollToBottom(smooth = false) {
    if (!scroller) return;
    releasePin();
    scroller.scrollTo({ top: scroller.scrollHeight, behavior: smooth ? 'smooth' : 'instant' });
    lastTop = scroller.scrollTop;
    stick = true;
    atBottom = true;
  }

  // Content size changes (streaming text, lazy KaTeX/highlighting) keep the
  // view pinned to the bottom only if the user hasn't scrolled away.
  $effect(() => {
    if (!column) return;
    const ro = new ResizeObserver(() => {
      if (stick) scrollToBottom();
      else atBottom = distanceFromBottom() < 80;
      checkJumpStart();
    });
    ro.observe(column);
    return () => ro.disconnect();
  });

  // ---- A sent prompt goes to the top, its answer streams in below ----
  // Sending (also resending, editing and regenerating) scrolls the turn's
  // prompt to the top of the transcript and stops following the bottom, so
  // the answer fills the room below without moving the text being read. The
  // answer row gets a min-height (`pinSpace`) that makes that position
  // reachable while it is still short; it is absorbed as the answer grows
  // and kept after it ended (no jump), until the next turn or a view switch.
  /** The last turn carries the min-height. */
  let pinned = $state(false);
  let pinSpace = $state(0);
  /** How far a too tall prompt is scrolled past its top (pinLayout). */
  let pinOffset = 0;
  /** The pinned prompt's id (follows the temp → server id swap). */
  let pinUser = '';
  /**
   * 0 none / released by the user, 1 waiting to scroll, 2 smooth scroll
   * running, 3 held at the prompt. Until released the browser's scroll
   * anchoring is off (holdPin keeps the place instead): Chrome could keep an
   * anchor picked inside the new turn's rows while they were replaced and
   * scroll along with the stream.
   */
  let pinPhase = $state<0 | 1 | 2 | 3>(0);
  /** scrollTop of the held prompt (set by holdPin): any other is a scroll that isn't ours. */
  let pinTop = 0;
  /** Our smooth scroll is running (its scroll events aren't the user's). */
  let autoScrolling = false;
  let endAuto: (() => void) | null = null;
  let pinRun = 0;

  const pinRow = () => (list?.children[lastUserIdx] as HTMLElement | undefined) ?? null;
  /** The pinned answer still ends above its min-height: the scroll range's end is blank room. */
  function pinBlank() {
    if (!pinned) return false;
    const row = lastAnswer();
    const content = row?.querySelector<HTMLElement>('[data-answer]');
    return !!row && !!content && row.offsetHeight - content.offsetHeight > 1;
  }

  function measurePin() {
    const row = pinRow();
    if (!pinned || !scroller || !list || !column || !row) return;
    const l = pinLayout({
      viewport: scroller.clientHeight,
      prompt: row.offsetHeight,
      gap: parseFloat(getComputedStyle(list).rowGap) || 0,
      padBottom: parseFloat(getComputedStyle(column).paddingBottom) || 0,
    });
    if (Math.abs(l.space - pinSpace) >= 1) pinSpace = l.space;
    pinOffset = l.offset;
  }

  /** scrollTop that puts the pinned prompt PIN_TOP below the visible top. */
  function pinTargetTop(): number | null {
    const row = pinRow();
    if (!scroller || !row) return null;
    const s = scroller.getBoundingClientRect();
    // iOS pans the page under an open keyboard: the scroller's top may be
    // above the visible area.
    const hidden = Math.max(0, (window.visualViewport?.offsetTop ?? 0) - s.top);
    return Math.max(0, Math.round(scroller.scrollTop + row.getBoundingClientRect().top - s.top - PIN_TOP - hidden + pinOffset));
  }

  /** Puts the prompt back if layout moved it while held (a few frames: lazy rendering above it). */
  function holdPin(frames = 2) {
    if (pinPhase !== 3 || !scroller) return;
    const top = pinTargetTop();
    if (top !== null && Math.abs(scroller.scrollTop - top) >= 1) {
      scroller.scrollTo({ top, behavior: 'instant' });
      lastTop = scroller.scrollTop;
    }
    pinTop = scroller.scrollTop;
    if (frames > 1) requestAnimationFrame(() => holdPin(frames - 1));
  }

  function placePin() {
    const top = pinTargetTop();
    if (!scroller || top === null) return void (pinPhase = 0);
    if (Math.abs(scroller.scrollTop - top) < 1 || matchMedia('(prefers-reduced-motion: reduce)').matches) {
      pinPhase = 3;
      return holdPin();
    }
    pinPhase = 2;
    autoScrolling = true;
    const el = scroller;
    const done = () => {
      el.removeEventListener('scrollend', done);
      clearTimeout(timer);
      if (endAuto !== done) return;
      endAuto = null;
      autoScrolling = false;
      lastTop = el.scrollTop;
      if (pinPhase === 2) {
        pinPhase = 3;
        holdPin();
      }
    };
    endAuto = done;
    el.addEventListener('scrollend', done);
    const timer = setTimeout(done, 900); // Safari < 26 has no scrollend
    // From far away (the previous answer was read from its start) a smooth
    // scroll would take long and render everything on the way: jump to a
    // screen before the prompt, then glide.
    const far = el.clientHeight * 1.5;
    if (Math.abs(top - el.scrollTop) > far) {
      el.scrollTo({ top: top > el.scrollTop ? top - far : top + far, behavior: 'instant' });
      lastTop = el.scrollTop;
    }
    el.scrollTo({ top, behavior: 'smooth' });
  }

  async function startPin(v: typeof view, userId: string) {
    const run = ++pinRun;
    endAuto?.();
    stick = false;
    pinned = true;
    pinUser = userId;
    pinPhase = 1;
    await tick(); // the new rows (and the scroller, for a first message) are there
    if (run !== pinRun || v !== view) return;
    measurePin();
    await tick(); // their min-height applied
    // One rendered frame first: the previous turn just became a
    // content-visibility row, and is only remembered at its real size once
    // it rendered so (scrolled away in the same frame it would shrink to its
    // 200px placeholder and move everything below it).
    requestAnimationFrame(() =>
      requestAnimationFrame(() => {
        if (run === pinRun && v === view && pinPhase === 1) placePin();
      }),
    );
  }

  function clearPin() {
    pinRun++;
    endAuto?.();
    pinned = false;
    pinSpace = 0;
    pinPhase = 0;
  }

  /** The user scrolls (or asked for a place): the prompt is no longer held. Its min-height stays. */
  function releasePin() {
    if (!pinPhase) return;
    pinRun++;
    endAuto?.();
    pinPhase = 0;
  }
  const scrollKeys = new Set(['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', ' ']);
  function onScrollerKeydown(e: KeyboardEvent) {
    if (scrollKeys.has(e.key)) releasePin();
  }
  function onScrollerPointerdown(e: PointerEvent) {
    if (e.target === scroller) releasePin(); // its scrollbar
  }
  /**
   * A click inside the held prompt ("더 보기", its editor) lets it go: it
   * grows or shrinks from its top, which stays put, instead of being placed
   * again by its new height (a tall prompt's offset would scroll it away).
   */
  function onListClick(e: MouseEvent) {
    const row = pinRow();
    if (pinPhase && row && e.target instanceof Node && row.contains(e.target)) releasePin();
  }

  // The room for the answer follows the scroller's height (virtual keyboard,
  // the composer growing or shrinking, rotation) and the prompt's (images
  // loading, "더 보기", the editor); a held prompt stays where it is. Only
  // the answer row's min-height is written, which neither element watches.
  $effect(() => {
    if (!pinned || !scroller || !list) return;
    void view.messages[lastUserIdx]?.id; // a swapped id is a new node
    const row = pinRow();
    const ro = new ResizeObserver(() => {
      measurePin();
      if (pinPhase === 3) requestAnimationFrame(() => holdPin());
    });
    ro.observe(scroller);
    if (row) ro.observe(row);
    return () => ro.disconnect();
  });

  // A turn starts in this view (a new "generating" placeholder at the end):
  // pin its prompt. The pin follows the server's id for the temp prompt and
  // ends when that prompt is gone (the send or edit failed and was undone,
  // the chat was emptied) or replaced by one from elsewhere.
  let pinTurn = '';
  let pinView: typeof view | null = null;
  $effect(() => {
    const v = view;
    const last = v.messages.at(-1);
    const fresh = last?.role === 'assistant' && last.status === 'streaming' && last.id.startsWith('tmp-') ? last.id : '';
    const userId = lastUserIdx >= 0 ? v.messages[lastUserIdx].id : '';
    const streaming = v.streaming;
    untrack(() => {
      if (v !== pinView) {
        // Another view (the switch effect cleared the pin): its turn in flight isn't new.
        pinView = v;
        pinTurn = fresh;
        return;
      }
      if (fresh && fresh !== pinTurn) {
        pinTurn = fresh;
        if (userId) void startPin(v, userId);
        return;
      }
      if (!pinned || userId === pinUser) return;
      // The temp → server swap happens while streaming; an undo after it.
      if (streaming && pinUser.startsWith('tmp-') && userId && !userId.startsWith('tmp-')) pinUser = userId;
      else clearPin();
    });
  });

  // Reading history: remember the first visible message of the view (after
  // each scroll, so it is known when the view is left).
  let anchorFrame = 0;
  function trackAnchor() {
    if (anchorFrame) return;
    const v = view;
    anchorFrame = requestAnimationFrame(() => {
      anchorFrame = 0;
      if (v !== view) return; // switched meanwhile: the DOM is another view's
      anchors.delete(v);
      // A prompt held at the top (never scrolled since sending) is the place
      // being read once its answer ended; while it streams (or is still
      // being scrolled to) the view comes back at the bottom, like a
      // followed answer.
      if (!scroller || !list || stick || (pinPhase && (pinPhase < 3 || v.streaming)) || !v.id) return;
      const top = scroller.getBoundingClientRect().top;
      const rows = list.children;
      // Rows are in order: the first one whose bottom is below the top edge.
      let lo = 0;
      let hi = rows.length;
      while (lo < hi) {
        const mid = (lo + hi) >> 1;
        if (rows[mid].getBoundingClientRect().bottom > top + 1) hi = mid;
        else lo = mid + 1;
      }
      const row = rows[lo] as HTMLElement | undefined;
      const id = row?.dataset.messageId;
      if (row && id) anchors.set(v, { id, offset: row.getBoundingClientRect().top - top, lastId: v.messages.at(-1)?.id ?? '' });
    });
  }

  // The answer under a held prompt ended (or it got there after the end):
  // that place is remembered like a scrolled one.
  $effect(() => {
    if (pinPhase === 3 && !view.streaming) untrack(trackAnchor);
  });

  // Switching conversations jumps to the bottom, unless the view was left
  // while reading and nothing new arrived since (then that place comes back).
  $effect(() => {
    const v = view;
    untrack(() => {
      clearPin();
      const a = anchors.get(v);
      anchors.delete(v);
      if (a && !v.streaming && v.messages.at(-1)?.id === a.lastId && v.messages.some((m) => m.id === a.id)) {
        stick = false;
        atBottom = false; // overflow-anchor on before the rows render
        void tick().then(() => restoreAnchor(v, a));
        return;
      }
      stick = true;
      queueMicrotask(() => scrollToBottom());
    });
  });
  function restoreAnchor(v: typeof view, a: Anchor) {
    if (v !== view || !scroller || !list) return;
    const row = list.querySelector<HTMLElement>(`[data-message-id="${CSS.escape(a.id)}"]`);
    if (!row) return scrollToBottom();
    // The rebuilt rows are content-visibility placeholders (200px): the
    // offset was measured on the rendered row, so render this one for real
    // first. Rows above it that render meanwhile are corrected for in the
    // next frames (also by the scroller's overflow-anchor); then the row
    // goes back to `auto`, which keeps its now remembered size.
    row.style.contentVisibility = 'visible';
    const place = () => {
      if (!scroller) return;
      const d = row.getBoundingClientRect().top - scroller.getBoundingClientRect().top - a.offset;
      if (Math.abs(d) >= 1) scroller.scrollTop += d;
      lastTop = scroller.scrollTop;
      atBottom = distanceFromBottom() < 80;
      checkJumpStart();
    };
    place();
    stick = atBottom;
    let frames = 2;
    const settle = () => {
      // Left again, or the user scrolled down to the bottom meanwhile.
      if (v === view && row.isConnected && !stick) place();
      if (--frames > 0 && v === view && row.isConnected) requestAnimationFrame(settle);
      else row.style.contentVisibility = '';
    };
    requestAnimationFrame(settle);
  }

  // First message of a new chat: the home composer gives way to the
  // conversation's, which takes over the keyboard focus (not on touch).
  let homeBox: HTMLDivElement | undefined = $state();
  let focusNewComposer = $state(false);
  let wasEmpty = false;
  let emptyView: typeof view | null = null;
  $effect.pre(() => {
    const empty = isEmpty;
    const v = view;
    untrack(() => {
      if (wasEmpty && !empty && v === emptyView && !!homeBox?.contains(document.activeElement)) focusNewComposer = true;
      else if (empty || v !== emptyView) focusNewComposer = false;
      wasEmpty = empty;
      emptyView = v;
    });
  });

  // PageUp/PageDown in the composer scroll the transcript (when the text
  // itself has nothing to scroll that way).
  function onComposerKeydown(e: KeyboardEvent) {
    if ((e.key !== 'PageUp' && e.key !== 'PageDown') || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || !scroller) return;
    const t = e.target;
    if (!(t instanceof HTMLTextAreaElement)) return;
    const up = e.key === 'PageUp';
    if (up ? t.scrollTop > 0 : t.scrollTop + t.clientHeight < t.scrollHeight - 1) return;
    e.preventDefault();
    releasePin();
    scroller.scrollBy({ top: (up ? -0.9 : 0.9) * scroller.clientHeight, behavior: 'instant' });
  }

  const greeting = $derived.by(() => {
    const h = new Date().getHours();
    return h < 6 ? '늦은 밤이네요' : h < 12 ? '좋은 아침이에요' : h < 18 ? '좋은 오후예요' : '좋은 저녁이에요';
  });

  // ---- Drag & drop files anywhere on the chat page → composer attachments ----
  let dragDepth = 0;
  let dropActive = $state(false);
  function onDragEnter(e: DragEvent) {
    if (!models.attachmentsEnabled || !dragHasFiles(e)) return;
    e.preventDefault();
    dragDepth++;
    dropActive = true;
  }
  function onDragOver(e: DragEvent) {
    if (!models.attachmentsEnabled || !dragHasFiles(e)) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
  }
  function onDragLeave(e: DragEvent) {
    if (!dropActive) return;
    e.preventDefault();
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) dropActive = false;
  }
  function onDrop(e: DragEvent) {
    dragDepth = 0;
    dropActive = false;
    if (!models.attachmentsEnabled || !dragHasFiles(e)) return;
    e.preventDefault();
    view.attachments.add(filesOf(e.dataTransfer));
  }

  function newChat() {
    chat.openDraft();
    router.navigate('/');
    if (matchMedia('(pointer: fine)').matches) setTimeout(focusComposer);
  }

  // ---- Older messages (C3): prepend a page and keep the reading position ----
  async function loadOlder() {
    const v = view;
    if (!scroller || !column) return;
    // Anchor on the first message that is visible now.
    const top = scroller.getBoundingClientRect().top;
    const items = Array.from(column.querySelectorAll<HTMLElement>('[data-message-id]'));
    const anchor = items.find((el) => el.getBoundingClientRect().bottom > top) ?? items[0];
    const before = anchor?.getBoundingClientRect().top ?? 0;
    const added = await v.loadOlder();
    if (!added || v !== view || !anchor?.isConnected) return;
    await tick();
    if (scroller) {
      scroller.scrollTop += anchor.getBoundingClientRect().top - before;
      lastTop = scroller.scrollTop;
    }
  }

  let topSentinel: HTMLDivElement | undefined = $state();
  $effect(() => {
    if (!topSentinel || !scroller) return;
    const io = new IntersectionObserver(
      (entries) => {
        // Only once the user scrolled up (not while pinned to the bottom
        // right after opening a conversation).
        if (entries.some((e) => e.isIntersecting) && !stick && !pinPhase) void loadOlder();
      },
      { root: scroller, rootMargin: '600px 0px 0px 0px' },
    );
    io.observe(topSentinel);
    return () => io.disconnect();
  });
</script>

<!-- Landscape notch: the page keeps clear of the right inset, and of the left
     one unless the docked sidebar already covers that edge. -->
<div
  class="relative flex h-full min-w-0 flex-1 flex-col pr-[env(safe-area-inset-right)] pl-[env(safe-area-inset-left)] {ui.sidebarOpen ? 'md:pl-0' : ''}"
  role="presentation"
  ondragenter={onDragEnter}
  ondragover={onDragOver}
  ondragleave={onDragLeave}
  ondrop={onDrop}
>
  {#if dropActive}
    <div
      class="pointer-events-none absolute inset-2 z-40 flex items-center justify-center rounded-2xl border-2 border-dashed border-primary bg-background/80 text-primary"
      data-drop-overlay
    >
      <div class="flex flex-col items-center gap-1 text-base font-medium"><DropFiles />여기에 놓아 첨부</div>
    </div>
  {/if}
  <header
    class="flex h-14 shrink-0 items-center gap-1 px-2 md:px-3 [@media(max-height:500px)]:h-11"
  >
    <Button
      variant="ghost"
      size="icon-sm"
      class="relative md:hidden"
      aria-label={chat.unseenCount ? `사이드바 열기 · 새 응답 ${chat.unseenCount}개` : '사이드바 열기'}
      data-tooltip="사이드바 열기"
      data-tooltip-side="bottom"
      onclick={() => (ui.drawerOpen = true)}
    >
      <MenuIcon class="size-4" />
      {#if chat.unseenCount}
        <!-- A conversation finished in the background (chat.activity). -->
        <span class="absolute top-1 right-1 size-2 rounded-full bg-primary ring-2 ring-background pointer-coarse:top-2 pointer-coarse:right-2" aria-hidden="true" data-unseen-dot></span>
      {/if}
    </Button>
    {#if !ui.sidebarOpen}
      <Button variant="ghost" size="icon-sm" class="max-md:hidden" aria-label="사이드바 펼치기" data-tooltip="사이드바 펼치기" data-tooltip-side="bottom" onclick={() => ui.toggleSidebar()}>
        <PanelLeft class="size-4" />
      </Button>
      <Button
        variant="ghost"
        size="icon-sm"
        class="max-md:hidden"
        aria-label="새 대화"
        aria-keyshortcuts="Control+Shift+O"
        data-tooltip="새 대화"
        data-tooltip-kbd="Ctrl+Shift+O"
        data-tooltip-side="bottom"
        onclick={newChat}
      >
        <SquarePen class="size-4" />
      </Button>
    {/if}
    <h1 class="min-w-0 flex-1 truncate px-1 text-sm font-medium max-md:text-center">{title}</h1>
    {#if !ui.online}
      <span class="shrink-0 rounded-md bg-danger/10 px-2 py-0.5 text-xs font-medium text-danger" role="status">오프라인</span>
    {/if}
    {#if mode.guest}
      <!-- Guest-only code stays out of the owner's main chunk. -->
      {#await loadQuota() then m}<m.default />{/await}
    {/if}
    {#if view.conversation && !view.notFound}
      <Menu items={headerItems} bind:open={headerMenuOpen} label="대화 메뉴" align="end">
        {#snippet trigger({ open, toggle, id })}
          <Button variant="ghost" size="icon-sm" aria-label="대화 메뉴" data-tooltip="대화 메뉴" data-tooltip-side="bottom" aria-haspopup="menu" aria-expanded={open} aria-controls={id} onclick={toggle}>
            <Ellipsis class="size-4" />
          </Button>
        {/snippet}
      </Menu>
    {/if}
    <Button variant="ghost" size="icon-sm" class="md:hidden" aria-label="새 대화" data-tooltip="새 대화" data-tooltip-side="bottom" onclick={newChat}>
      <SquarePen class="size-4" />
    </Button>
  </header>

  {#if isEmpty}
    <div class="flex min-h-0 flex-1 flex-col items-center justify-center overflow-y-auto px-4 pb-[10vh]">
      <div class="w-full max-w-3xl">
        <h2 class="text-center text-3xl font-normal tracking-tight text-foreground/90 md:text-4xl {mode.guest && mode.welcome ? 'mb-4' : 'mb-8'}">
          <Logo class="mr-1 inline-block size-[0.85em] align-[-0.08em] text-primary" />
          {greeting}
        </h2>
        {#if mode.guest && mode.welcome}
          <!-- The link's welcome text: plain text, never markup (design 8.2). -->
          <p class="mx-auto mb-8 max-w-xl text-center text-sm leading-6 whitespace-pre-wrap text-muted-foreground [overflow-wrap:anywhere]" data-guest-welcome>{mode.welcome}</p>
        {/if}
        <!-- The recent list hangs below the composer, out of the centring: the
             greeting and composer don't move when it loads (or stays empty). -->
        <div class="relative">
          <div bind:this={homeBox}><Composer autofocus /></div>
          {#if recent.length}
            <nav
              class="absolute inset-x-0 top-full mx-auto mt-8 w-full max-w-xl pb-4 [@media(max-height:500px)]:hidden {ui.sidebarOpen ? 'md:hidden' : ''}"
              aria-labelledby="recent-heading"
              data-recent
            >
              <h3 id="recent-heading" class="mb-1 px-2.5 text-xs font-medium text-muted-foreground">최근 대화</h3>
              <ul>
                {#each recent as c (c.id)}
                  <li>
                    <a
                      href={router.href(`/c/${c.id}`)}
                      onclick={link}
                      class="flex h-9 items-center gap-3 rounded-lg px-2.5 text-sm hover:bg-accent pointer-coarse:h-11"
                    >
                      <span class="min-w-0 flex-1 truncate">{c.title || '새 대화'}</span>
                      <time class="shrink-0 text-xs text-muted-foreground" datetime={c.updated_at}>{relativeTime(c.updated_at)}</time>
                    </a>
                  </li>
                {/each}
              </ul>
            </nav>
          {/if}
        </div>
      </div>
    </div>
  {:else}
    <div class="relative min-h-0 flex-1">
      <!-- Pinned to the bottom, the stick logic scrolls; holding a sent prompt
           at the top, holdPin does; while reading history the browser keeps
           the position when content above changes size (content-visibility
           placeholders, lazy highlighting). Wheel, touch and scroll keys are
           the user taking over from a held prompt. -->
      <!-- Focusable, so the keyboard can scroll prose without links (PageUp/PageDown, arrows). -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
      <div
        bind:this={scroller}
        onscroll={onScroll}
        onwheel={releasePin}
        ontouchmove={releasePin}
        onkeydown={onScrollerKeydown}
        onpointerdown={onScrollerPointerdown}
        data-scroller
        tabindex="0"
        role="region"
        aria-label="메시지"
        aria-busy={view.streaming}
        class="h-full overflow-y-auto outline-none [overflow-anchor:none] focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:ring-inset"
        style:overflow-anchor={atBottom || pinPhase ? null : 'auto'}
      >
        <div bind:this={column} class="mx-auto w-full max-w-3xl px-4 pt-4 pb-8 md:px-6">
          {#if view.notFound}
            <div class="flex flex-col items-center px-4 py-16 text-center" role="status" data-not-found>
              <span class="text-muted-foreground"><ChatMissing /></span>
              <h2 class="mt-3 text-lg font-medium">이 대화를 찾을 수 없습니다</h2>
              <p class="mt-1 text-sm text-muted-foreground">삭제되었거나 주소가 잘못되었을 수 있습니다.</p>
              <Button class="mt-6" onclick={() => chat.newChatFromMissing()}>새 대화 시작</Button>
            </div>
          {:else if view.loading}
            <div class="space-y-4" role="status" aria-label="불러오는 중">
              <div class="ml-auto h-10 w-1/2 animate-pulse rounded-2xl bg-accent motion-reduce:animate-none"></div>
              <div class="h-24 animate-pulse rounded-lg bg-accent/60 motion-reduce:animate-none"></div>
            </div>
          {:else if authBlocked}
            <div class="rounded-lg border border-border bg-muted/40 p-4 text-sm" role="status" data-auth-expired>
              <p class="font-medium">세션이 만료되어 대화를 불러올 수 없습니다</p>
              <p class="mt-1 text-muted-foreground">다시 로그인하면 이어서 볼 수 있습니다. 작성 중인 내용은 이 브라우저에 보관됩니다.</p>
              <Button size="sm" class="mt-3" onclick={() => ui.relogin()}>다시 로그인</Button>
            </div>
          {:else if view.loadError}
            <div class="rounded-lg border border-danger/30 bg-danger/5 p-4 text-sm text-danger">
              {view.loadError}
              <button type="button" class="ml-2 font-medium underline" data-tooltip="대화 다시 불러오기" onclick={() => view.refresh()}>다시 시도</button>
            </div>
          {/if}
          {#if view.hasMoreBefore && !view.notFound}
            <!-- Fixed height: swapping button/skeleton must not move the messages. -->
            <div bind:this={topSentinel} class="flex h-8 items-center justify-center mb-6">
              {#if view.loadingOlder}
                <div class="h-4 w-40 animate-pulse rounded bg-accent" role="status" aria-label="이전 메시지를 불러오는 중"></div>
              {:else}
                <button type="button" class="h-8 rounded-lg px-3 text-sm pointer-coarse:h-10 text-muted-foreground hover:bg-accent hover:text-foreground" data-tooltip="이전 메시지 불러오기" onclick={loadOlder}>
                  {view.olderError ? '불러오기 실패 · 다시 시도' : '이전 메시지 보기'}
                </button>
              {/if}
            </div>
          {/if}
          <div bind:this={list} onclickcapture={onListClick} class="flex flex-col gap-6">
            {#each view.notFound ? [] : view.messages as m, i (m.id)}
              <div
                data-message-id={m.id}
                data-role={m.role}
                class={i < view.messages.length - 2 ? 'message-offscreen' : ''}
                style:min-height={pinned && pinSpace && m.role === 'assistant' && i === view.messages.length - 1 && i > lastUserIdx ? `${pinSpace}px` : null}
              >
                <MessageItem
                  message={m}
                  isLast={i === view.messages.length - 1}
                  busy={view.busy}
                  canEdit={i === lastUserIdx && !!view.conversation && !m.id.startsWith('tmp-') && mode.canEdit}
                  onRegenerate={(sel) => chat.regenerate(sel)}
                  onEdit={(text) => chat.edit(m.id, text)}
                />
              </div>
            {/each}
          </div>
        </div>
      </div>
      {#if !atBottom}
        {@const fab = 'inline-flex size-9 items-center justify-center rounded-full border border-border bg-card text-foreground shadow-md hover:bg-accent pointer-coarse:size-10'}
        <!-- Hidden on phones while editing: it would sit on the editor. -->
        <div class="absolute bottom-3 left-1/2 z-10 flex -translate-x-1/2 gap-2 {view.edit ? 'max-md:hidden pointer-coarse:hidden' : ''}">
          {#if jumpStart}
            <button type="button" class={fab} aria-label="답변 처음으로" data-tooltip="답변 처음으로" onclick={jumpToStart} data-jump-start>
              <ArrowUpToLine class="size-4" />
            </button>
          {/if}
          <button type="button" class={fab} aria-label="맨 아래로 스크롤" data-tooltip="맨 아래로" onclick={() => scrollToBottom(true)}>
            <ArrowDown class="size-4" />
          </button>
        </div>
      {/if}
    </div>
    <!-- While a message is edited on a phone the editor is the only input: the
         composer is hidden (not unmounted, it keeps its draft and state) so the
         editor and its buttons get the room left by the keyboard. -->
    {#if !view.notFound}
      <div
        class="shrink-0 px-4 pb-[max(1rem,env(safe-area-inset-bottom))] md:px-6 {view.edit ? 'max-md:hidden pointer-coarse:hidden' : ''}"
        role="presentation"
        onkeydown={onComposerKeydown}
      >
        <div class="mx-auto w-full max-w-3xl">
          <Composer autofocus={focusNewComposer} />
          <p class="mt-2 text-center text-xs text-muted-foreground max-md:hidden [@media(max-height:500px)]:hidden">AI는 실수할 수 있습니다. 중요한 정보는 확인하세요.</p>
        </div>
      </div>
    {/if}
  {/if}
</div>
