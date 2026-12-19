<script lang="ts">
  // One code execution step: the code (collapsible, highlighted, copy), its
  // output (stdout, stderr in the danger tone, a non-zero return code
  // badge), the files it produced, and running / incomplete states.
  import ChevronRight from '@lucide/svelte/icons/chevron-right';
  import SquareTerminal from '@lucide/svelte/icons/square-terminal';
  import FilePen from '@lucide/svelte/icons/file-pen';
  import LoaderCircle from '@lucide/svelte/icons/loader-circle';
  import Copy from '@lucide/svelte/icons/copy';
  import Check from '@lucide/svelte/icons/check';
  import GeneratedFiles from './GeneratedFiles.svelte';
  import { highlightCode, mdLibs } from '../../markdown.svelte';
  import { copyText, ui } from '../../state/ui.svelte';
  import type { AttachmentMeta, Part } from '../../types';

  type Code = Extract<Part, { type: 'code' }>;
  type Result = Extract<Part, { type: 'code_result' }>;

  let {
    code,
    result,
    attachments = [],
    gallery = [],
    streaming = false,
    canUse = false,
  }: {
    code: Code;
    result?: Result;
    /** The message's generated files (resolved from result.files). */
    attachments?: AttachmentMeta[];
    gallery?: AttachmentMeta[];
    /** The message is still streaming (a code part without result runs). */
    streaming?: boolean;
    canUse?: boolean;
  } = $props();

  const editor = $derived(code.tool === 'text_editor');
  const running = $derived(!result && streaming && code.status !== 'incomplete');
  const incomplete = $derived(!result && (code.status === 'incomplete' || !streaming));
  const lines = $derived(code.code ? code.code.split('\n').length : 0);
  const ACTIONS: Record<string, string> = { create: '파일 작성', view: '파일 보기', str_replace: '파일 수정' };
  const title = $derived(
    editor ? `${ACTIONS[code.command ?? ''] ?? '파일 편집'}${code.path ? ': ' + code.path : ''}` : code.tool === 'python' ? 'Python 실행' : '코드 실행',
  );

  // Open while it runs; afterwards short code stays open, long code folds
  // (a click pins the state).
  let pinned = $state<boolean | undefined>(undefined);
  const open = $derived(pinned ?? (running || lines <= 12));

  const html = $derived.by(() => {
    void mdLibs.version;
    return code.code && !running ? highlightCode(code.code, code.language || 'plaintext') : null;
  });

  const files = $derived(
    (result?.files ?? []).map((id) => attachments.find((a) => a.id === id)).filter((a): a is AttachmentMeta => !!a),
  );
  const rc = $derived(result?.return_code ?? 0);
  const status = $derived.by<{ text: string; danger?: boolean } | null>(() => {
    if (running) return { text: '실행 중…' };
    if (incomplete) return { text: '중단됨' };
    if (!result) return null;
    switch (result.outcome) {
      case 'timeout':
        return { text: '시간 초과', danger: true };
      case 'error':
        return { text: `오류${result.error_code ? ': ' + result.error_code : ''}`, danger: true };
      case 'failed':
        return { text: `종료 코드 ${rc}`, danger: true };
    }
    return null;
  });

  let copied = $state(false);
  let timer: ReturnType<typeof setTimeout> | undefined;
  $effect(() => () => clearTimeout(timer));
  async function copy() {
    if (await copyText(code.code)) {
      copied = true;
      ui.announce('복사됨');
      clearTimeout(timer);
      timer = setTimeout(() => (copied = false), 1500);
    }
  }
</script>

<div class="my-2 min-w-0 overflow-hidden rounded-xl border border-border bg-card text-sm" data-code-card data-status={running ? 'running' : incomplete ? 'incomplete' : (result?.outcome ?? 'done')}>
  <div class="flex items-center gap-1 pr-1 select-none">
    <button
      type="button"
      class="flex min-w-0 flex-1 items-center gap-1.5 px-3 py-2 text-left text-muted-foreground hover:text-foreground"
      aria-expanded={open}
      data-tooltip={open ? '코드 접기' : '코드 펼치기'}
      onclick={() => (pinned = !open)}
      data-code-toggle
    >
      {#if running}
        <LoaderCircle class="size-4 shrink-0 animate-spin" />
      {:else if editor}
        <FilePen class="size-4 shrink-0" />
      {:else}
        <SquareTerminal class="size-4 shrink-0" />
      {/if}
      <span class="min-w-0 truncate font-medium text-foreground">{title}</span>
      {#if code.language && !editor}<span class="shrink-0 font-mono text-xs">{code.language}</span>{/if}
      {#if status}
        <span
          class="shrink-0 rounded-md px-1.5 py-0.5 text-xs {status.danger ? 'bg-danger/10 text-danger' : 'bg-muted'}"
          data-code-status>{status.text}</span
        >
      {/if}
      <ChevronRight class="ml-auto size-4 shrink-0 transition-transform {open ? 'rotate-90' : ''}" />
    </button>
    {#if code.code}
      <button type="button" class="rounded-md p-1.5 text-muted-foreground hover:bg-accent hover:text-foreground pointer-coarse:p-3" aria-label="코드 복사" data-tooltip={copied ? '복사됨' : '코드 복사'} onclick={copy}>
        {#if copied}<Check class="size-4" />{:else}<Copy class="size-4" />{/if}
      </button>
    {/if}
  </div>
  {#if open && code.code}
    <pre class="max-h-96 overflow-auto border-t border-border bg-code px-3 py-2 font-mono text-xs leading-relaxed" data-code-body><code class="hljs">{#if html}{@html html}{:else}{code.code}{/if}</code></pre>
    {#if code.truncated}<p class="border-t border-border px-3 py-1 text-xs text-muted-foreground">코드가 길어 일부만 표시합니다</p>{/if}
  {/if}
  {#if result?.stdout || result?.stderr}
    <pre class="max-h-80 overflow-auto border-t border-border px-3 py-2 font-mono text-xs leading-relaxed whitespace-pre-wrap break-words [overflow-wrap:anywhere]" data-code-output>{#if result.stdout}{result.stdout}{/if}{#if result.stderr}<span class="text-danger" data-code-stderr>{result.stderr}</span>{/if}</pre>
    {#if result.truncated}<p class="border-t border-border px-3 py-1 text-xs text-muted-foreground">출력이 길어 일부만 표시합니다</p>{/if}
  {:else if result && result.outcome === 'ok' && !files.length && !editor}
    <p class="border-t border-border px-3 py-1.5 text-xs text-muted-foreground">출력 없음</p>
  {/if}
  {#if files.length || result?.files_failed}
    <div class="border-t border-border px-3">
      <GeneratedFiles {files} {gallery} {canUse} />
      {#if result?.files_failed}
        <p class="pb-2 text-xs text-danger" data-files-failed>파일 {result.files_failed}개를 저장하지 못함</p>
      {/if}
    </div>
  {/if}
</div>
