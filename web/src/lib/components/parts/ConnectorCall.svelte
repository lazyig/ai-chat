<script lang="ts">
  // One use of a connector: a tool search (one line) or a tool call (a card
  // with its input and output, and the approval buttons while it waits).
  import ChevronRight from '@lucide/svelte/icons/chevron-right';
  import LoaderCircle from '@lucide/svelte/icons/loader-circle';
  import Plug from '@lucide/svelte/icons/plug';
  import Search from '@lucide/svelte/icons/search';
  import ShieldQuestionMark from '@lucide/svelte/icons/shield-question-mark';
  import Button from '../ui/Button.svelte';
  import { ApiError, AuthError } from '../../api';
  import { connectorApi, connectorErrText, koConnectorError } from '../../connectors/api';
  import { ui } from '../../state/ui.svelte';
  import type { Part } from '../../types';

  let { part }: { part: Extract<Part, { type: 'mcp_call' }> } = $props();

  const running = $derived(part.status === 'running');
  const waiting = $derived(part.status === 'waiting' && !!part.approval);
  const server = $derived(part.server_name || part.server || '커넥터');
  const tool = $derived(part.tool_title || part.tool || '도구');

  let pinned = $state<boolean | undefined>(undefined);
  const open = $derived(pinned ?? waiting);

  /** Indented when it is (complete) JSON. */
  function pretty(s: string): string {
    try {
      return JSON.stringify(JSON.parse(s), null, 2);
    } catch {
      return s;
    }
  }
  const input = $derived(part.input && part.input !== '{}' ? (part.input_cut ? part.input + '…' : pretty(part.input)) : '');
  const output = $derived(part.output ? (part.output_cut ? part.output : pretty(part.output)) : '');

  const badge = $derived.by<{ text: string; danger?: boolean } | null>(() => {
    switch (part.status) {
      case 'running':
        return { text: '실행 중…' };
      case 'waiting':
        return { text: '승인 대기' };
      case 'denied':
        return { text: /declined/.test(part.error ?? '') ? '거부함' : '실행 안 함' };
      case 'incomplete':
        return { text: '중단됨' };
      case 'error':
        return { text: '오류', danger: true };
    }
    return null;
  });
  const DENIED: [RegExp, string][] = [
    [/in time/, '제시간에 승인하지 않아 실행하지 않았습니다'],
    [/declined/, ''],
  ];
  const errorText = $derived.by(() => {
    if (!part.error || part.error === 'the tool reported an error') return '';
    if (part.status === 'denied') for (const [re, text] of DENIED) if (re.test(part.error)) return text;
    return koConnectorError(part.error);
  });

  let sent = $state('');
  async function decide(decision: 'allow' | 'deny', always = false) {
    const id = part.approval;
    if (!id || sent === id) return;
    sent = id;
    try {
      await connectorApi.decide(id, decision, always);
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        ui.toast('이미 처리되었거나 끝난 요청입니다');
        return;
      }
      sent = '';
      if (!(e instanceof AuthError)) ui.showError('전달하지 못했습니다: ' + connectorErrText(e));
    }
  }
  // The answer stops here until the user decides: make sure the card is seen
  // (the chat does not follow a growing answer by itself).
  let card = $state<HTMLElement>();
  $effect(() => {
    if (!waiting) return;
    ui.announce(`${server}의 ${tool} 실행을 승인해 주세요`);
    const t = setTimeout(() => card?.scrollIntoView?.({ block: 'nearest' }), 400); // after the scroll of a new turn
    return () => clearTimeout(t);
  });
</script>

{#if part.action === 'search'}
  <div class="my-1 flex min-w-0 items-center gap-1.5 text-sm text-muted-foreground" data-mcp-call="search" data-status={part.status}>
    {#if running}<LoaderCircle class="size-3.5 shrink-0 animate-spin" />{:else}<Search class="size-3.5 shrink-0" />{/if}
    <span class="shrink-0">{part.server_name ? `${part.server_name} 도구` : '커넥터 도구'} {running ? '찾는 중' : '찾음'}{part.query ? ':' : ''}</span>
    {#if part.query}<span class="min-w-0 truncate" data-tooltip={part.query}>{part.query}</span>{/if}
    {#if part.status === 'done' && part.found !== undefined}<span class="shrink-0">({part.found}개)</span>{/if}
    {#if part.status === 'incomplete'}<span class="shrink-0">(중단됨)</span>{/if}
    {#if part.error}<span class="shrink-0 text-danger" data-tooltip={koConnectorError(part.error)}>({part.status === 'error' ? '오류' : '일부 서버 오류'})</span>{/if}
  </div>
{:else}
  <div
    bind:this={card}
    class="my-2 min-w-0 scroll-mb-4 overflow-hidden rounded-xl border bg-card text-sm {waiting ? 'border-primary/50' : 'border-border'}"
    data-mcp-call="call"
    data-status={part.status}
  >
    <button
      type="button"
      class="flex w-full min-w-0 items-center gap-1.5 px-3 py-2 text-left text-muted-foreground hover:text-foreground"
      aria-expanded={open}
      onclick={() => (pinned = !open)}
    >
      {#if running}
        <LoaderCircle class="size-4 shrink-0 animate-spin" />
      {:else if waiting}
        <ShieldQuestionMark class="size-4 shrink-0 text-primary" />
      {:else}
        <Plug class="size-4 shrink-0" />
      {/if}
      <span class="shrink-0">{server}</span>
      <span class="min-w-0 truncate font-medium text-foreground" data-tooltip={part.tool}>{tool}</span>
      {#if badge}<span class="shrink-0 rounded-md px-1.5 py-0.5 text-xs {badge.danger ? 'bg-danger/10 text-danger' : 'bg-muted'}">{badge.text}</span>{/if}
      <ChevronRight class="ml-auto size-4 shrink-0 transition-transform {open ? 'rotate-90' : ''}" />
    </button>
    {#if open}
      <div class="space-y-2 border-t border-border px-3 py-2">
        {#if input}
          <div>
            <div class="mb-1 text-xs text-muted-foreground">입력</div>
            <pre class="max-h-60 overflow-auto rounded-lg bg-muted p-2 font-mono text-xs break-words whitespace-pre-wrap" data-mcp-input>{input}</pre>
          </div>
        {:else if waiting}
          <p class="text-xs text-muted-foreground">입력 없이 실행합니다.</p>
        {/if}
        {#if output}
          <div>
            <div class="mb-1 text-xs text-muted-foreground">결과{part.output_cut ? ' (앞부분)' : ''}</div>
            <pre class="max-h-80 overflow-auto rounded-lg bg-muted p-2 font-mono text-xs break-words whitespace-pre-wrap" data-mcp-output>{output}</pre>
          </div>
        {/if}
        {#if !input && !output && !errorText && !waiting}<p class="text-xs text-muted-foreground">표시할 내용이 없습니다.</p>{/if}
      </div>
    {/if}
    {#if errorText}<p class="border-t border-border px-3 py-2 text-xs break-words {part.status === 'error' ? 'text-danger' : 'text-muted-foreground'}">{errorText}</p>{/if}
    {#if waiting}
      <div class="flex flex-wrap items-center gap-2 border-t border-border px-3 py-2" data-mcp-approval>
        <span class="mr-auto text-sm">이 도구를 실행할까요?</span>
        <Button variant="ghost" size="sm" disabled={sent === part.approval} onclick={() => decide('deny')} data-deny>거부</Button>
        <Button variant="ghost" size="sm" disabled={sent === part.approval} onclick={() => decide('allow', true)} data-tooltip="앞으로 이 도구는 묻지 않고 실행합니다" data-always>항상 허용</Button>
        <Button size="sm" disabled={sent === part.approval} onclick={() => decide('allow')} data-allow>허용</Button>
      </div>
    {/if}
  </div>
{/if}
