<script lang="ts">
  import ArrowUp from '@lucide/svelte/icons/arrow-up';
  import Square from '@lucide/svelte/icons/square';
  import Settings2 from '@lucide/svelte/icons/settings-2';
  import Paperclip from '@lucide/svelte/icons/paperclip';
  import ModelSelector from './ModelSelector.svelte';
  import AttachmentChips from './AttachmentChips.svelte';
  import ToolsPopover from './ToolsPopover.svelte';
  import ModelOptions from './ModelOptions.svelte';
  import { rememberEditReturn } from './MessageEditor.svelte';
  import { tick } from 'svelte';
  import { models } from '../state/models.svelte';
  import { pasteFiles } from '../state/attachments.svelte';
  import { modelAccept, attachTooltip } from '../filetypes';
  import { chat } from '../state/chat.svelte';
  import { focusComposer, ui } from '../state/ui.svelte';
  import { guestSendBlock, mode, rateLimitLeft } from '../mode.svelte';
  import { exhaustedText } from '../share/quota';

  let { autofocus = false }: { autofocus?: boolean } = $props();

  /** How long the "why Enter did nothing" line stays. */
  const HINT_MS = 3000;
  /**
   * A press this soon after a Send click, at the same spot, is the second
   * tap of a double tap (touch reports each tap with detail 1).
   */
  const DOUBLE_MS = 350;
  /** How far apart (px) the two presses of a double click / tap may be. */
  const DOUBLE_PX = 24;
  /** A second click of a double click this soon after a turn started is the rest of the gesture that started it. */
  const TURN_GUARD_MS = 500;

  // The draft text lives in the conversation's view, so it survives the
  // Composer being re-created (draft -> conversation switch in ChatPage) and
  // each chat keeps its own unsent draft.
  const view = $derived(chat.current);
  const text = $derived(view.draftText);
  let textarea: HTMLTextAreaElement | undefined = $state();

  // Also an answer the server generates without this tab's stream (cut off
  // in the background): sending waits for it and the stop button stops it.
  const streaming = $derived(chat.current.generating);
  // An existing conversation must finish loading first (otherwise the send
  // would be treated as a new conversation).
  const ready = $derived(chat.current.ready);
  const atts = $derived(view.attachments);
  // Guest limits (design 8.2): no usable model, exhausted quota, the app
  // rate limit countdown, the policy's message length.
  let now = $state(Date.now());
  $effect(() => {
    if (!mode.guest || mode.rateLimitedUntil <= now) return;
    const t = setInterval(() => (now = Date.now()), 500);
    return () => clearInterval(t);
  });
  const maxChars = $derived(mode.guest ? (mode.policy?.max_message_chars ?? null) : null);
  const exhausted = $derived(mode.guest ? exhaustedText(mode.quota) : '');
  const noModel = $derived(mode.guest && models.loaded && !models.error && models.providers.length === 0);
  const guestBlock = $derived(
    mode.guest ? guestSendBlock({ noModel, exhausted, rateLeft: rateLimitLeft(mode.rateLimitedUntil, now), textLength: view.draftText.length, maxChars }) : '',
  );
  /** The composer is unusable (not just blocked for a moment). */
  const locked = $derived(noModel || !!exhausted);
  const showCount = $derived(!!maxChars && view.draftText.length > maxChars * 0.8);
  const caps = $derived(models.caps(chat.selected.provider, chat.selected.model));
  const codeExec = $derived(!!chat.settings.code_execution);
  // Office files this model / setting cannot take: sending would be refused
  // (chat.send checks again). Not while loading: the settings are unknown then.
  const blocked = $derived(ready ? atts.blocked(caps, codeExec) : '');
  // The proxy session expired (owner): the banner offers to log in again.
  const authBlocked = $derived(mode.owner && ui.authExpired);
  const canSend = $derived(
    (text.trim().length > 0 || !atts.empty) && atts.ready && !blocked && !chat.current.busy && !streaming && ready && ui.online && !authBlocked && !guestBlock,
  );
  // Why sending is not possible (shown in the send button's tooltip).
  const sendBlocked = $derived(
    !ui.online
      ? '오프라인 상태입니다'
      : authBlocked
        ? '세션이 만료되었습니다 — 다시 로그인하세요'
        : guestBlock
          ? guestBlock
          : atts.busy
            ? '첨부 업로드가 끝나면 보낼 수 있습니다'
            : !atts.ready
              ? atts.chips.some((c) => atts.canRetry(c))
                ? '실패한 첨부를 제거하거나 다시 시도하세요'
                : '실패한 첨부를 제거하세요'
              : blocked
                ? blocked
                : streaming
                  ? '응답이 끝나면 보낼 수 있습니다'
                  : chat.current.busy || !ready
                    ? '잠시 후 보낼 수 있습니다'
                    : '메시지를 입력하세요',
  );
  let fileInput: HTMLInputElement | undefined = $state();

  function onPaste(e: ClipboardEvent) {
    if (!models.attachmentsEnabled) return;
    // A clipboard with text pastes the text; files are taken only without it.
    const files = pasteFiles(e.clipboardData);
    if (!files.length) return;
    e.preventDefault();
    atts.add(files);
  }
  // Not while an existing conversation loads (its prompt is not known yet).
  const hasSystemPrompt = $derived(ready && chat.systemPrompt.trim().length > 0);
  // Context used by the last answer (its input + output tokens).
  const contextTokens = $derived.by(() => {
    const msgs = view.messages;
    for (let i = msgs.length - 1; i >= 0; i--) {
      const m = msgs[i];
      if (m.role === 'assistant' && (m.input_tokens != null || m.output_tokens != null)) return (m.input_tokens ?? 0) + (m.output_tokens ?? 0);
    }
    return 0;
  });
  const contextLabel = $derived(
    contextTokens >= 1000 ? (contextTokens / 1000).toFixed(contextTokens >= 100_000 ? 0 : 1) + 'k' : String(contextTokens),
  );
  // On touch devices Enter inserts a newline (like most mobile chat UIs).
  const coarse = typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches;

  /** Touch: a 40px tall hit area around the 32px icon buttons (visuals unchanged). */
  const hit = 'pointer-coarse:after:absolute pointer-coarse:after:inset-x-0 pointer-coarse:after:-inset-y-1';

  function resize() {
    if (!textarea) return;
    textarea.style.height = 'auto';
    textarea.style.height = Math.min(textarea.scrollHeight, Math.round(window.innerHeight * 0.4)) + 'px';
  }

  $effect(() => {
    void text;
    resize();
  });

  $effect(() => {
    if (autofocus && !coarse) textarea?.focus();
  });

  /**
   * Keyboard focus fell to <body> (the focused control or this composer was
   * replaced): put it back on the composer that is shown now. Not on touch
   * (the keyboard would pop up), and never taken from another control.
   */
  function refocus() {
    if (coarse) return;
    const a = document.activeElement;
    if (!a || a === document.body || !a.isConnected) focusComposer();
  }

  // Why Enter did nothing (desktop: the send button with its tooltip is
  // replaced by the stop button while generating). One line, replaced on
  // each Enter, gone after a few seconds or once sending works.
  let hint = $state('');
  let hintTimer: ReturnType<typeof setTimeout> | undefined;
  function showHint(t: string) {
    hint = t;
    clearTimeout(hintTimer);
    hintTimer = setTimeout(() => (hint = ''), HINT_MS);
  }
  $effect(() => {
    if (canSend) hint = '';
  });
  $effect(() => () => clearTimeout(hintTimer));

  async function submit(fromKey = false) {
    if (!canSend) {
      if (text.trim() || !atts.empty) {
        // Touch has no hover tooltip to tell why the send button is dimmed.
        if (coarse) ui.toast(sendBlocked);
        // The guest notice above the composer already says it.
        else if (fromKey && !(mode.guest && guestBlock)) showHint(streaming ? sendBlocked + ' · Esc로 중지' : sendBlocked);
      }
      return;
    }
    const v = view;
    const value = v.draftText;
    v.draftText = '';
    const sending = chat.send(value);
    // The first message of a new chat replaces the home composer by the
    // conversation's (ChatPage): keep typing during the answer possible.
    void tick().then(() => requestAnimationFrame(refocus));
    const ok = await sending;
    if (!ok && !v.draftText) v.draftText = value; // restore on failure (same view, even if this Composer was replaced)
    refocus();
  }

  function onKeydown(e: KeyboardEvent) {
    // IME composition (e.g. Korean): Enter confirms the syllable; don't send.
    // keyCode 229 covers browsers that fire keydown after compositionend.
    if (coarse || e.isComposing || e.keyCode === 229) return;
    if (e.key === 'ArrowUp' && !e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey) {
      // Empty composer: edit the last own message (chat.lastEditable).
      const ta = e.currentTarget as HTMLTextAreaElement;
      const m = ta.value === '' && ta.selectionStart === 0 && atts.empty ? chat.lastEditable : null;
      if (!m) return;
      // Esc in the editor brings the transcript back to where it was.
      rememberEditReturn(view, m.id, document.querySelector<HTMLElement>('[data-scroller]'));
      if (chat.editLast()) e.preventDefault();
      return;
    }
    if (e.key !== 'Enter' || e.shiftKey) return;
    e.preventDefault();
    submit(true);
  }

  // A double click / double tap on Send lands its second click on the stop
  // button that just took its place: only that second click is ignored
  // (detail 2, or a tap right after the Send tap at the same spot), so a
  // deliberate click stops at once. Keyboard activation has detail 0; Esc is
  // not affected.
  let sendPress = { at: -Infinity, x: 0, y: 0 };
  function onSendClick(e: MouseEvent) {
    if (e.detail > 0) sendPress = { at: performance.now(), x: e.clientX, y: e.clientY };
  }
  const restOfDouble = (e: MouseEvent) =>
    e.detail > 1 || (e.detail > 0 && performance.now() - sendPress.at < DOUBLE_MS && Math.hypot(e.clientX - sendPress.x, e.clientY - sendPress.y) <= DOUBLE_PX);
  function onStop(e: MouseEvent) {
    if (restOfDouble(e)) return;
    chat.stop();
  }

  // The second click of a double click that started a turn (Send in a new
  // chat, whose composer moves away, or an answer's 다시 생성, whose row
  // hides) lands on the transcript and would take the focus (and select a
  // word) from this composer. Desktop only: a tap never focuses the list.
  let turnAt = -Infinity;
  $effect(() => {
    if (chat.current.busy) turnAt = performance.now();
  });
  $effect(() => {
    if (coarse) return;
    const onDown = (e: MouseEvent) => {
      if (e.detail < 2 || performance.now() - turnAt > TURN_GUARD_MS) return;
      const t = e.target as Element | null;
      if (t?.closest?.('[data-scroller]') && !t.closest('button, a, input, textarea, select, [contenteditable]')) e.preventDefault();
    };
    document.addEventListener('mousedown', onDown, true);
    return () => document.removeEventListener('mousedown', onDown, true);
  });
</script>

{#if mode.guest && (locked || (guestBlock && !showCount))}
  <p
    class="mb-2 rounded-lg px-3 py-2 text-sm {locked ? 'border border-danger/30 bg-danger/5 text-danger' : 'bg-muted text-muted-foreground'}"
    role="status"
    data-guest-block
  >
    {guestBlock}
  </p>
{/if}
<form
  class="relative rounded-2xl border border-input bg-card shadow-sm transition-colors focus-within:border-primary/60 {locked ? 'opacity-60' : ''}"
  onsubmit={(e) => {
    e.preventDefault();
    submit();
  }}
>
  <!-- At the right, next to the stop button it names, and never past the middle:
       the transcript's 맨 아래로 / 답변 처음으로 buttons sit centred just above. -->
  <div class="pointer-events-none absolute inset-x-0 bottom-full mb-2 flex justify-end px-2" role="status">
    {#if hint}
      <span class="max-w-[calc(50%-3.5rem)] rounded-lg motion-safe:animate-[tooltip-in_120ms_ease-out] border border-border bg-card px-2.5 py-1 text-xs break-keep text-muted-foreground shadow-sm" data-send-hint>{hint}</span>
    {/if}
  </div>
  <AttachmentChips list={atts} />
  <textarea
    bind:this={textarea}
    bind:value={view.draftText}
    onkeydown={onKeydown}
    onpaste={onPaste}
    rows="1"
    placeholder={locked ? '메시지를 보낼 수 없습니다' : '무엇이든 물어보세요'}
    disabled={locked}
    aria-label="메시지 입력"
    aria-keyshortcuts="/"
    data-composer
    class="block max-h-[40vh] w-full [@media(max-height:500px)]:max-h-[25vh] resize-none bg-transparent px-4 pt-3.5 pb-1 text-base leading-6 outline-none placeholder:text-muted-foreground"
  ></textarea>
  <!-- Two groups: on the narrowest phones (toolbar under 18rem, ~320px screens) the model group
       wraps to its own row instead of squeezing the model name to nothing. -->
  <div class="@container flex min-w-0 flex-wrap items-center gap-1 px-2 pt-1 pb-2 max-sm:gap-0.5">
    <div class="flex items-center gap-1 max-sm:gap-0.5">
    {#if mode.owner}
      <button
        type="button"
        class="relative inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground hover:bg-accent hover:text-foreground {hit}"
        aria-label={hasSystemPrompt ? '시스템 프롬프트 (설정됨)' : '시스템 프롬프트'}
        data-tooltip={hasSystemPrompt ? '시스템 프롬프트 (설정됨)' : '시스템 프롬프트'}
        data-system-prompt-button
        onclick={() => (ui.promptOpen = true)}
      >
        <Settings2 class="size-4" />
        {#if hasSystemPrompt}<span class="absolute top-1.5 right-1.5 size-1.5 rounded-full bg-primary"></span>{/if}
      </button>
    {/if}
    <ToolsPopover />
    {#if models.attachmentsEnabled}
      <button
        type="button"
        class="relative inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground hover:bg-accent hover:text-foreground {hit}"
        aria-label="파일 첨부"
        data-tooltip={attachTooltip(ready ? caps : null, codeExec, models.limits?.mime_types, models.limits?.media_max_bytes) + '\n끌어 놓기나 붙여넣기도 됩니다'}
        data-attach-button
        onclick={() => fileInput?.click()}
      >
        <Paperclip class="size-4" />
      </button>
      <input
        bind:this={fileInput}
        type="file"
        multiple
        accept={modelAccept(caps, models.limits?.mime_types)}
        class="hidden"
        data-attach-input
        onchange={(e) => {
          const input = e.currentTarget;
          if (input.files?.length) atts.add(Array.from(input.files));
          input.value = '';
        }}
      />
    {/if}
    </div>
    <div class="flex min-w-0 flex-1 items-center justify-end gap-1 max-sm:gap-0.5 @max-2xs:basis-full">
    {#if !ui.online}
      <span class="px-1 text-xs font-medium whitespace-nowrap text-danger">오프라인</span>
    {:else if showCount && maxChars}
      <span
        class="px-1 text-xs whitespace-nowrap tabular-nums {view.draftText.length > maxChars ? 'font-medium text-danger' : 'text-muted-foreground'}"
        data-tooltip="이 링크의 메시지 길이 한도"
        data-char-count
      >
        {view.draftText.length.toLocaleString('ko-KR')} / {maxChars.toLocaleString('ko-KR')}
      </span>
    {:else if contextTokens > 0 && mode.owner}
      <span class="px-1 text-xs whitespace-nowrap text-muted-foreground tabular-nums max-sm:hidden @max-lg:hidden" data-tooltip="마지막 응답의 입력+출력 토큰 {contextTokens.toLocaleString('ko-KR')}">
        컨텍스트 {contextLabel}
      </span>
    {/if}
    <ModelSelector disabled={streaming} />
    <ModelOptions />
    {#if streaming}
      <button
        type="button"
        class="inline-flex size-8 shrink-0 items-center justify-center rounded-lg bg-foreground text-background hover:opacity-85 active:opacity-70 pointer-coarse:size-10"
        aria-label="생성 중지"
        aria-keyshortcuts="Escape"
        data-tooltip="생성 중지"
        data-tooltip-kbd="Esc"
        onclick={onStop}
      >
        <Square class="size-3.5" fill="currentColor" />
      </button>
    {:else}
      <button
        type="submit"
        class="inline-flex size-8 shrink-0 items-center justify-center rounded-lg bg-primary text-primary-foreground transition-opacity hover:opacity-90 active:opacity-75 aria-disabled:cursor-default aria-disabled:opacity-40 pointer-coarse:size-10"
        aria-label="보내기"
        data-tooltip={canSend ? '보내기' : sendBlocked}
        data-tooltip-kbd={canSend && !coarse ? 'Enter' : undefined}
        aria-disabled={!canSend}
        data-send-button
        onclick={onSendClick}
      >
        <ArrowUp class="size-4" />
      </button>
    {/if}
    </div>
  </div>
</form>
