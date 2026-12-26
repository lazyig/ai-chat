<script lang="ts">
  import Copy from '@lucide/svelte/icons/copy';
  import Check from '@lucide/svelte/icons/check';
  import RefreshCw from '@lucide/svelte/icons/refresh-cw';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import Info from '@lucide/svelte/icons/info';
  import TriangleAlert from '@lucide/svelte/icons/triangle-alert';
  import Pencil from '@lucide/svelte/icons/pencil';
  import ArrowUpToLine from '@lucide/svelte/icons/arrow-up-to-line';
  import Markdown from './parts/Markdown.svelte';
  import MessageEditor from './MessageEditor.svelte';
  import AttachmentGrid from './parts/AttachmentGrid.svelte';
  import ThinkingBlock from './parts/ThinkingBlock.svelte';
  import ConnectorCall from './parts/ConnectorCall.svelte';
  import SearchLine from './parts/SearchLine.svelte';
  import ToolCallGroup from './parts/ToolCallGroup.svelte';
  import Sources from './parts/Sources.svelte';
  import CodeCard from './parts/CodeCard.svelte';
  import GeneratedFiles from './parts/GeneratedFiles.svelte';
  import { displayParts, messageSources, messageVisible, textProjection } from '../parts';
  import { groupToolCalls } from '../toolGroups';
  import { copyAnswer } from '../copyAnswer';
  import { streamErrorText } from '../errors';
  import { isTallAnswer, scrollerOf, scrollToAnswerStart } from '../answerScroll';
  import Menu, { type MenuItem } from './ui/Menu.svelte';
  import { ui } from '../state/ui.svelte';
  import { models } from '../state/models.svelte';
  import { chat } from '../state/chat.svelte';
  import { TOO_LONG_KINDS } from '../errors';
  import { formatWait, mode } from '../mode.svelte';
  import type { Message, Part } from '../types';

  type ModelRef = { provider: string; model: string };

  let {
    message,
    isLast = false,
    busy = false,
    canEdit = false,
    onRegenerate,
    onEdit,
  }: {
    message: Message;
    isLast?: boolean;
    busy?: boolean;
    /** This is the last user message and may be edited and resent. */
    canEdit?: boolean;
    /** Regenerate the last answer, optionally with another model. */
    onRegenerate?: (model?: ModelRef) => void;
    onEdit?: (text: string) => Promise<boolean>;
  } = $props();

  const created = $derived(new Date(message.created_at));
  const timeLabel = $derived.by(() => {
    const d = created;
    if (Number.isNaN(d.getTime())) return '';
    const now = new Date();
    const hm = d.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit' });
    if (d.toDateString() === now.toDateString()) return hm;
    const md = d.toLocaleDateString('ko-KR', d.getFullYear() === now.getFullYear() ? { month: 'short', day: 'numeric' } : { dateStyle: 'medium' });
    return `${md} ${hm}`;
  });
  const timeTitle = $derived(Number.isNaN(created.getTime()) ? '' : created.toLocaleString('ko-KR', { dateStyle: 'full', timeStyle: 'medium' }));
  const fmt = (n: number) => n.toLocaleString('ko-KR');
  const usageLabel = $derived(
    message.input_tokens != null || message.output_tokens != null
      ? `입력 ${fmt(message.input_tokens ?? 0)} · 출력 ${fmt(message.output_tokens ?? 0)} 토큰`
      : '',
  );

  const view = $derived(chat.current);
  const editing = $derived(view.edit?.messageId === message.id);

  const startEdit = () => chat.startEdit(message);

  // ---- Long user messages: clamped (app.css .msg-clamp) until expanded ----
  const lineCount = $derived(message.content.split('\n').length);
  /** Cheap pre-check; the clamp itself decides (wrapped lines count too). */
  const maybeLong = $derived(message.role === 'user' && (lineCount > 12 || message.content.length > 600));
  let clampEl: HTMLDivElement | undefined = $state();
  let fits = $state(false);
  let expanded = $state(false);
  const clamped = $derived(maybeLong && !fits && !expanded);
  const uid = $props.id();
  const clampId = uid + '-text';
  $effect(() => {
    const el = clampEl;
    if (!el || !clamped) return;
    // Measured once laid out (an offscreen message has no size yet).
    const ro = new ResizeObserver(() => {
      if (el.clientHeight > 0 && el.scrollHeight <= el.clientHeight + 1) fits = true;
    });
    ro.observe(el);
    return () => ro.disconnect();
  });
  let clampToggle: HTMLButtonElement | undefined = $state();
  function toggleClamp() {
    expanded = !expanded;
    // Collapsing a long message: keep its toggle (now far above) in view.
    if (!expanded) requestAnimationFrame(() => clampToggle?.scrollIntoView({ block: 'nearest' }));
  }

  const visible = $derived(messageVisible(message));
  /**
   * Assistant parts in order, adjacent text joined (displayParts). A
   * text-only row (parts null) renders its content; parts without any text
   * part but with content (an older server streamed text without indexes)
   * get the content appended.
   */
  const segments = $derived.by<Part[] | null>(() => {
    const ps = message.parts;
    if (!ps || ps.length === 0) return null;
    const out = displayParts(ps);
    if (!out.some((p) => p.type === 'text') && message.content) return [...out, { i: Number.MAX_SAFE_INTEGER, type: 'text', text: message.content }];
    return out;
  });

  /** Segments with runs of adjacent tool calls as one row. */
  const blocks = $derived(segments ? groupToolCalls(segments) : null);
  /** A connector call waits for the user: nothing is being generated. */
  const waitingForApproval = $derived(segments?.some((p) => p.type === 'mcp_call' && p.status === 'waiting') ?? false);

  type CodeResult = Extract<Part, { type: 'code_result' }>;
  /** Code execution results by the index of their code part. */
  const results = $derived.by(() => {
    const m = new Map<number, CodeResult>();
    for (const p of message.parts ?? []) if (p.type === 'code_result') m.set(p.code_i, p);
    return m;
  });
  const codeIdx = $derived(new Set((message.parts ?? []).filter((p) => p.type === 'code').map((p) => p.i)));
  /** Generated files of the answer (assistant attachments). */
  const generated = $derived(message.role === 'assistant' ? (message.attachments ?? []) : []);
  const canUseFiles = $derived(!!models.limits?.attachments && message.conversation_id === view.id && message.status !== 'streaming');
  const fileOf = (id: string) => generated.filter((a) => a.id === id);
  // Sandbox paths are meaningful only inside the assistant message that
  // owns the saved attachment. A path reused by different containers is ambiguous.
  const sandboxFiles = $derived.by(() => {
    const files = new Map(generated.map((a) => [a.id, a]));
    const refs = new Map<string, (typeof generated)[number]>();
    const ambiguous = new Set<string>();
    for (const p of message.parts ?? []) {
      if (p.type !== 'file' || !p.sandbox_path) continue;
      const file = files.get(p.attachment_id);
      if (!file || ambiguous.has(p.sandbox_path)) continue;
      const previous = refs.get(p.sandbox_path);
      if (previous && previous.id !== file.id) {
        refs.delete(p.sandbox_path);
        ambiguous.add(p.sandbox_path);
      } else refs.set(p.sandbox_path, file);
    }
    return refs;
  });
  /**
   * Generated files no part refers to (e.g. published right before a crash,
   * so the saved parts never listed them): shown after the parts.
   */
  const unlisted = $derived.by(() => {
    if (!generated.length) return [];
    const seen = new Set<string>();
    for (const p of message.parts ?? []) {
      if (p.type === 'code_result') for (const id of p.files ?? []) seen.add(id);
      else if (p.type === 'file') seen.add(p.attachment_id);
    }
    return generated.filter((a) => !seen.has(a.id));
  });

  /** All sources of the message (shown once, after the answer). */
  const sources = $derived(messageSources(message.parts));
  /** Search Suggestions are served once the message is saved (not while streaming). */
  const suggestionFor = $derived(sources.suggestion && message.status !== 'streaming' && message.status !== 'error' ? message.id : null);

  let copied = $state(false);
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  $effect(() => () => clearTimeout(copyTimer));
  async function copy() {
    // The whole answer (code runs, outputs, sources), with rich text where possible.
    if (await copyAnswer(message)) {
      copied = true;
      ui.announce('복사됨');
      clearTimeout(copyTimer);
      copyTimer = setTimeout(() => (copied = false), 1500);
    }
  }

  const streaming = $derived(message.status === 'streaming');
  const canRegenerate = $derived(isLast && !busy && message.role === 'assistant' && !streaming && mode.canRegenerate);
  const canChooseOther = $derived(canRegenerate && models.providers.length > 0 && mode.canChooseModel);

  // ---- Waiting for the first token: the caret, then after 2s the elapsed time ----
  const shows = (p: Part) => (p.type === 'text' ? !!p.text : p.type !== 'sources');
  const waiting = $derived(streaming && !message.content && !(segments ?? []).some(shows));
  let waitStart = $state(0);
  let now = $state(0);
  $effect(() => {
    if (!waiting) return;
    const t0 = Date.now();
    // A row loaded while it already waits (reload, another tab): since it was created.
    const created = Date.parse(message.created_at);
    waitStart = !message.id.startsWith('tmp-') && created < t0 - 5000 && created > t0 - 86_400_000 ? created : t0;
    now = t0;
    const timer = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(timer);
  });
  const waitSec = $derived(waiting ? Math.max(0, Math.floor((now - waitStart) / 1000)) : 0);
  // The 20s hint is said once through the app-wide live region: the
  // transcript is aria-busy while it streams, so a region in it may stay silent.
  let hintSaid = false;
  $effect(() => {
    if (!waiting) hintSaid = false;
    else if (waitSec >= 20 && !hintSaid) {
      hintSaid = true;
      ui.announce('모델이 생각 중일 수 있어요');
    }
  });

  // ---- "답변 처음으로" for a long last answer ----
  let root: HTMLDivElement | undefined = $state();
  let tall = $state(false);
  $effect(() => {
    const el = root;
    const sc = el && isLast && !streaming ? scrollerOf(el) : null;
    if (!el || !sc) {
      tall = false;
      return;
    }
    const ro = new ResizeObserver(() => (tall = isTallAnswer(el, sc)));
    ro.observe(el);
    ro.observe(sc);
    return () => ro.disconnect();
  });

  // ---- A retry of this failed answer failed again (chat.retryFailed) ----
  const retryFailed = $derived(view.retryFailed?.messageId === message.id ? view.retryFailed : null);
  const retryTime = $derived(retryFailed ? new Date(retryFailed.at).toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit' }) : '');
  let flash = $state(false);
  $effect(() => {
    if (!retryFailed) return;
    void retryFailed.at;
    flash = true;
    const t = setTimeout(() => (flash = false), 2400);
    return () => clearTimeout(t);
  });

  /** The user prompt this answer replies to (for "새 채팅에서 계속"). */
  function promptMessage(): Message | undefined {
    const msgs = view.messages;
    for (let i = msgs.indexOf(message) - 1; i >= 0; i--) if (msgs[i].role === 'user') return msgs[i];
    for (let i = msgs.length - 1; i >= 0; i--) if (msgs[i].role === 'user') return msgs[i];
    return undefined;
  }

  /** Continues with the prompt (text and attachments) in a new chat. */
  function continueNew() {
    const p = promptMessage();
    chat.continueInNewChat(p ? textProjection({ content: p.content, parts: null }) : '', p?.attachments ?? []);
  }

  type Action = { label: string; hint?: string; run: () => void };
  type Notice = {
    text: string;
    danger?: boolean;
    icon?: boolean;
    action?: Action;
    /** Offer "다른 모델로…" (the regenerate-with-model menu). */
    otherModel?: boolean;
    /** The server's own text (owner only). */
    detail?: string;
  };
  const notice = $derived.by<Notice | null>(() => {
    if (message.role !== 'assistant') return null;
    const regen = canRegenerate ? { hint: '같은 모델로 응답을 다시 생성합니다', run: () => onRegenerate?.() } : null;
    if (message.status === 'complete' && message.error === 'max_tokens') {
      // Server notice: cut off at the output token limit (see api.NoticeMaxTokens).
      return { text: '최대 토큰에 도달해 응답이 잘렸습니다', icon: true, action: regen ? { label: '다시 생성', ...regen } : undefined };
    }
    if (message.status === 'complete' && message.error === 'output_too_large') {
      return { text: '출력 한도에 도달해 응답이 잘렸습니다', icon: true, action: regen ? { label: '다시 생성', ...regen } : undefined };
    }
    if (message.status === 'interrupted' && message.error === 'pause_too_large') {
      return { text: '도구 결과가 너무 커서 중단됨', icon: true, action: regen ? { label: '다시 생성', ...regen } : undefined };
    }
    if (message.status === 'interrupted' && message.error === 'pause_limit') {
      return { text: '도구 실행이 너무 길어 중단됨', icon: true, action: regen ? { label: '다시 생성', ...regen } : undefined };
    }
    if (message.status === 'interrupted') return { text: '중단됨', action: regen ? { label: '다시 생성', ...regen } : undefined };
    if (message.status === 'error') {
      // A failed retry shows its own (newer) error.
      const kind = retryFailed ? retryFailed.kind : message.error_kind;
      const t = retryFailed ? streamErrorText(retryFailed.kind, retryFailed.error) : streamErrorText(message.error_kind, message.error);
      const tooLong = !!kind && TOO_LONG_KINDS.has(kind);
      const action = tooLong
        ? { label: '새 채팅에서 계속', hint: '질문을 새 대화로 옮겨 다시 보냅니다', run: continueNew }
        : regen && t.retry
          ? { label: '다시 시도', ...regen }
          : undefined;
      return {
        text: t.headline,
        danger: true,
        icon: true,
        action,
        otherModel: !tooLong && t.otherModel && canChooseOther,
        detail: mode.owner ? t.detail : undefined,
      };
    }
    return null;
  });

  // "Regenerate with…": every model except the one of this answer.
  let regenMenuOpen = $state(false);
  let otherMenuOpen = $state(false);
  const regenItems = $derived.by<MenuItem[]>(() => {
    const out: MenuItem[] = [{ header: '다른 모델로 다시 생성' }];
    for (const p of models.providers) {
      for (const m of p.models) {
        out.push({
          label: models.providers.length > 1 ? `${m.name} · ${p.name}` : m.name,
          checked: p.id === message.provider && m.id === message.model,
          onSelect: () => onRegenerate?.({ provider: p.id, model: m.id }),
        });
      }
    }
    return out;
  });

  // Touch: 40px hit areas (the rows shift by -1.5 so the icons stay aligned).
  const iconBtn = 'rounded-md p-1.5 hover:bg-accent hover:text-foreground pointer-coarse:p-3';

  // Model ID, full date and token usage live in tooltips, which never show on
  // touch: there, tapping the model/time label reveals them inline.
  let detailsOpen = $state(false);
  const detailsId = uid;
</script>

{#snippet statusRow(n: Notice)}
  {@const actionBtn = 'font-medium text-primary hover:underline pointer-coarse:-mx-2 pointer-coarse:-my-2.5 pointer-coarse:px-2 pointer-coarse:py-2.5'}
  <div
    class="mt-3 flex flex-wrap items-start gap-x-2 gap-y-1 text-sm transition-shadow duration-700 motion-reduce:transition-none {n.danger
      ? 'rounded-lg border border-danger/30 bg-danger/5 px-3 py-2'
      : 'items-center text-muted-foreground'} {flash ? 'rounded-lg ring-2 ring-danger/40' : ''}"
    data-notice
  >
    {#if retryFailed}
      <!-- The restored answer looks as before: say that the retry ran and failed. -->
      <p class="basis-full font-medium {n.danger ? 'text-danger' : ''}" data-retry-failed>
        다시 시도했지만 실패했습니다 · <time datetime={new Date(retryFailed.at).toISOString()}>{retryTime}</time>{#if !n.danger}<span class="font-normal">
            — {streamErrorText(retryFailed.kind, retryFailed.error).headline}</span
          >{/if}
      </p>
    {/if}
    {#if n.icon}<TriangleAlert class="mt-0.5 size-4 shrink-0 {n.danger ? 'text-danger' : ''}" />{/if}
    <span class="min-w-0 break-words {n.danger ? 'flex-1 text-danger' : ''}">{n.text}</span>
    {#if n.action || n.otherModel}
      <!-- Phones: the actions get their own line, so the headline keeps the width. -->
      <span class="flex flex-wrap items-center gap-x-3 gap-y-1 {n.danger ? 'max-sm:basis-full max-sm:pl-6' : ''}">
        {#if n.action}
          {#if !n.danger}<span aria-hidden="true" class="-mr-1">·</span>{/if}
          <button type="button" class={actionBtn} data-tooltip={n.action.hint} onclick={n.action.run}>{n.action.label}</button>
        {/if}
        {#if n.otherModel}
          <Menu items={regenItems} bind:open={otherMenuOpen} label="다른 모델로 다시 생성" side="top" contentClass="max-h-80 overflow-y-auto">
            {#snippet trigger({ open, toggle, id })}
              <button
                type="button"
                class={actionBtn}
                data-tooltip="다른 모델로 다시 생성합니다"
                aria-haspopup="menu"
                aria-expanded={open}
                aria-controls={id}
                onclick={toggle}
                data-other-model>다른 모델로…</button
              >
            {/snippet}
          </Menu>
        {/if}
      </span>
    {/if}
    {#if n.detail}
      <details class="basis-full text-xs text-muted-foreground" data-error-detail>
        <!-- Touch: a 40px target, mostly below the text (the actions' targets
             reach down to it from above), sunk into the box padding. -->
        <summary class="w-fit cursor-pointer select-none hover:text-foreground pointer-coarse:-mb-3 pointer-coarse:pt-1.5 pointer-coarse:pb-[1.125rem]">자세히</summary>
        <p class="mt-1 break-words whitespace-pre-wrap [overflow-wrap:anywhere]">{n.detail}</p>
      </details>
    {/if}
  </div>
{/snippet}

{#snippet waitStatus()}
  {#if waitSec < 2}
    <div class="caret-only h-7" aria-label="응답 생성 중"></div>
  {:else}
    <!-- Not a live region: only the later hint is announced (ui.announce), not every second. -->
    <div class="wait-status" data-wait-status>
      <span>응답을 기다리는 중 · {formatWait(waitSec)}</span>
      {#if waitSec >= 20}
        <span class="wait-status-hint">모델이 생각 중일 수 있어요<span class="pointer-coarse:hidden">{' (Esc로 중지)'}</span></span>
      {/if}
    </div>
  {/if}
{/snippet}

{#if message.role === 'user'}
  <div class="group flex flex-col items-end">
    {#if editing}
      <MessageEditor {message} {busy} {onEdit} />
    {:else}
      {#if message.attachments?.length}
        <div class="mb-1.5 flex w-full justify-end"><AttachmentGrid attachments={message.attachments} /></div>
      {/if}
      {#if message.content.trim() || !message.attachments?.length}
        <div class="max-w-[85%] rounded-2xl bg-bubble px-4 py-2.5">
          <div bind:this={clampEl} id={clampId} class="whitespace-pre-wrap break-words [overflow-wrap:anywhere] {clamped ? 'msg-clamp' : ''}">{message.content}</div>
          {#if maybeLong && !fits}
            <button
              bind:this={clampToggle}
              type="button"
              class="mt-1 text-sm font-medium text-primary select-none hover:underline pointer-coarse:-my-2 pointer-coarse:py-2.5"
              aria-expanded={expanded}
              aria-controls={clampId}
              onclick={toggleClamp}
              data-clamp-toggle
            >
              {#if expanded}접기{:else}<span class="sm:hidden">더 보기</span><span class="max-sm:hidden">전체 보기 · {lineCount}줄</span>{/if}
            </button>
          {/if}
        </div>
      {/if}
    {/if}
    <div
      class="mt-1 flex h-7 items-center gap-0.5 text-muted-foreground transition-opacity pointer-coarse:-mr-1.5 pointer-coarse:h-10 md:can-hover:opacity-0 md:can-hover:group-hover:opacity-100 md:can-hover:focus-within:opacity-100 {editing
        ? 'invisible'
        : ''}"
    >
      {#if timeLabel}
        <time class="mr-1 text-xs" datetime={message.created_at} data-tooltip={timeTitle}>{timeLabel}</time>
      {/if}
      {#if canEdit && !busy}
        <button type="button" class={iconBtn} aria-label="메시지 수정" data-tooltip="메시지 수정" onclick={startEdit}>
          <Pencil class="size-4" />
        </button>
      {/if}
      <button type="button" class={iconBtn} aria-label="메시지 복사" data-tooltip={copied ? '복사됨' : '메시지 복사'} onclick={copy}>
        {#if copied}<Check class="size-4" />{:else}<Copy class="size-4" />{/if}
      </button>
    </div>
  </div>
{:else if message.role === 'assistant'}
  <!-- tabindex=-1: focus can land here (답변 처음으로, screen readers after a regenerate). -->
  <div
    class="group rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:ring-offset-4 focus-visible:ring-offset-background"
    tabindex="-1"
    bind:this={root}
    data-answer
  >
    {#if blocks && segments}
      {#each blocks as b, k (b.key)}
        {@const last = k === blocks.length - 1}
        {#if b.kind === 'tools'}
          <ToolCallGroup parts={b.parts} />
        {:else if b.part.type === 'thinking'}
          {@const p = b.part}
          <ThinkingBlock text={p.text} active={streaming && last} answering={!last} />
        {:else if b.part.type === 'text'}
          {@const p = b.part}
          {#if p.text}<Markdown content={p.text} streaming={streaming && last} {sandboxFiles} />{/if}
        {:else if b.part.type === 'tool_call'}
          {@const p = b.part}
          <SearchLine part={p} />
        {:else if b.part.type === 'mcp_call'}
          <ConnectorCall part={b.part} />
        {:else if b.part.type === 'code'}
          {@const p = b.part}
          <CodeCard code={p} result={results.get(p.i)} attachments={generated} gallery={generated} {streaming} canUse={canUseFiles} />
        {:else if b.part.type === 'code_result'}
          {@const p = b.part}
          {#if !codeIdx.has(p.code_i)}
            <CodeCard code={{ i: p.i, type: 'code', language: '', code: '', status: 'done' }} result={p} attachments={generated} gallery={generated} {streaming} canUse={canUseFiles} />
          {/if}
        {:else if b.part.type === 'file'}
          {@const p = b.part}
          <GeneratedFiles files={fileOf(p.attachment_id)} gallery={generated} canUse={canUseFiles} />
        {/if}
      {/each}
      {#if waiting}
        {@render waitStatus()}
      {:else if streaming && !['text', 'thinking', 'tool_call', 'code'].includes(segments.at(-1)?.type ?? '') && !waitingForApproval}
        <div class="caret-only h-7" aria-label="응답 생성 중"></div>
      {/if}
      {#if sources.web.length || sources.queries.length || suggestionFor}
        <Sources sources={sources.web} queries={sources.queries} {suggestionFor} />
      {/if}
    {:else if message.content}
      <Markdown content={message.content} {streaming} {sandboxFiles} />
    {:else if streaming}
      {@render waitStatus()}
    {/if}
    {#if unlisted.length && !streaming}
      <GeneratedFiles files={unlisted} gallery={generated} canUse={canUseFiles} />
    {/if}

    {#if notice}{@render statusRow(notice)}{/if}

    {#if !streaming && visible}
      <div
        class="mt-2 flex h-7 items-center gap-0.5 text-muted-foreground transition-opacity pointer-coarse:-ml-1.5 pointer-coarse:h-10 {isLast || regenMenuOpen
          ? ''
          : 'md:can-hover:opacity-0 md:can-hover:group-hover:opacity-100 md:can-hover:focus-within:opacity-100'}"
      >
        <button type="button" class={iconBtn} aria-label="응답 복사" data-tooltip={copied ? '복사됨' : '응답 복사'} onclick={copy}>
          {#if copied}<Check class="size-4" />{:else}<Copy class="size-4" />{/if}
        </button>
        {#if tall && root}
          {@const el = root}
          <button type="button" class={iconBtn} aria-label="답변 처음으로" data-tooltip="답변 처음으로" onclick={() => scrollToAnswerStart(el)} data-jump-start>
            <ArrowUpToLine class="size-4" />
          </button>
        {/if}
        {#if canRegenerate}
          <span class="inline-flex items-center">
            <button type="button" class={iconBtn} aria-label="다시 생성" data-tooltip="다시 생성" onclick={() => onRegenerate?.()}>
              <RefreshCw class="size-4" />
            </button>
            {#if canChooseOther}
              <!-- Touch: a divider and no overlap, so a tap meant for the menu can't regenerate. -->
              <span class="hidden h-4 w-px bg-border pointer-coarse:block" aria-hidden="true"></span>
              <Menu items={regenItems} bind:open={regenMenuOpen} label="다른 모델로 다시 생성" side="top" contentClass="max-h-80 overflow-y-auto">
                {#snippet trigger({ open, toggle, id })}
                  <button
                    type="button"
                    class="-ml-1 rounded-md px-0.5 py-1.5 hover:bg-accent hover:text-foreground pointer-coarse:ml-0 pointer-coarse:h-10 pointer-coarse:px-2.5"
                    aria-label="다른 모델로 다시 생성"
                    data-tooltip="다른 모델로 다시 생성"
                    aria-haspopup="menu"
                    aria-expanded={open}
                    aria-controls={id}
                    onclick={toggle}
                  >
                    <ChevronDown class="size-3.5" />
                  </button>
                {/snippet}
              </Menu>
            {/if}
          </span>
        {/if}
        <span
          class="ml-2 flex min-w-0 items-center gap-1.5 text-xs pointer-coarse:hidden {isLast
            ? 'transition-opacity md:can-hover:opacity-0 md:can-hover:group-hover:opacity-100 md:can-hover:group-has-[:focus-visible]:opacity-100'
            : ''}"
        >
          {#if message.model}
            <span class="truncate" data-tooltip={[message.provider + ' · ' + message.model, usageLabel].filter(Boolean).join('\n')}>{models.label(message.provider, message.model)}</span>
          {/if}
          {#if timeLabel}
            <span aria-hidden="true">·</span>
            <time datetime={message.created_at} data-tooltip={timeTitle} class="shrink-0">{timeLabel}</time>
          {/if}
          {#if usageLabel}
            <span aria-hidden="true" class="max-sm:hidden">·</span>
            <span class="shrink-0 max-sm:hidden" data-tooltip="이 응답의 토큰 사용량">{usageLabel}</span>
          {/if}
        </span>
        {#if message.model || timeLabel}
          <!-- Touch twin of the label above (only one of the two is ever displayed). -->
          <button
            type="button"
            class="ml-1 hidden h-10 min-w-0 items-center gap-1.5 rounded-md px-1 text-xs pointer-coarse:inline-flex"
            aria-expanded={detailsOpen}
            aria-controls={detailsId}
            onclick={() => (detailsOpen = !detailsOpen)}
            data-meta-toggle
          >
            {#if message.model}<span class="truncate">{models.label(message.provider, message.model)}</span>{/if}
            {#if message.model && timeLabel}<span aria-hidden="true">·</span>{/if}
            {#if timeLabel}<time datetime={message.created_at} class="shrink-0">{timeLabel}</time>{/if}
            {#if usageLabel}
              <span aria-hidden="true" class="max-sm:hidden">·</span>
              <span class="shrink-0 max-sm:hidden">{usageLabel}</span>
            {/if}
            <Info class="size-3 shrink-0 {detailsOpen ? 'text-foreground' : ''}" />
          </button>
        {/if}
      </div>
      {#if detailsOpen}
        <dl id={detailsId} class="hidden flex-col gap-0.5 pb-1 text-xs text-muted-foreground pointer-coarse:flex" data-meta-details>
          {#if message.model}<div><dt class="sr-only">모델</dt><dd>{message.provider} · {message.model}</dd></div>{/if}
          {#if timeTitle}<div><dt class="sr-only">시각</dt><dd>{timeTitle}</dd></div>{/if}
          {#if usageLabel}<div><dt class="sr-only">토큰 사용량</dt><dd>{usageLabel}</dd></div>{/if}
        </dl>
      {/if}
    {/if}
  </div>
{/if}
