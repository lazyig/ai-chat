<script lang="ts">
  // One line per server tool call (B1 simple form): "검색함: query" /
  // "페이지 읽음: url", with a spinner while it runs. `wrap` (inside an
  // expanded ToolCallGroup) shows the whole query or URL instead of a
  // truncated one with a tooltip, which touch never shows.
  import Search from '@lucide/svelte/icons/search';
  import FileText from '@lucide/svelte/icons/file-text';
  import LoaderCircle from '@lucide/svelte/icons/loader-circle';
  import type { Part } from '../../types';
  import { safeURL } from '../../parts';

  let { part, wrap = false }: { part: Extract<Part, { type: 'tool_call' }>; wrap?: boolean } = $props();

  const fetch = $derived(part.tool === 'web_fetch');
  const running = $derived(part.status === 'running');
  const verb = $derived(fetch ? (running ? '페이지 읽는 중' : '페이지 읽음') : running ? '검색 중' : '검색함');
  const subject = $derived((fetch ? part.input?.url : part.input?.query) ?? '');
  const ERRORS: Record<string, string> = {
    max_uses_exceeded: '사용 횟수 초과',
    too_many_requests: '요청이 너무 많음',
    query_too_long: '검색어가 너무 김',
    unavailable: '일시적으로 사용할 수 없음',
    url_not_accessible: '페이지에 접근할 수 없음',
    url_not_allowed: '허용되지 않은 주소',
    unsupported_content_type: '지원하지 않는 형식',
  };
  const suffix = $derived(
    part.status === 'incomplete' ? '중단됨' : part.status === 'error' ? `오류${part.error ? ': ' + (ERRORS[part.error] ?? part.error) : ''}` : '',
  );
</script>

<div class="my-1 flex min-w-0 gap-1.5 text-sm text-muted-foreground {wrap ? 'items-start' : 'items-center'}" data-tool-call={part.tool} data-status={part.status}>
  {#if running}
    <LoaderCircle class="size-3.5 shrink-0 animate-spin motion-reduce:animate-none {wrap ? 'mt-[0.2rem]' : ''}" />
  {:else if fetch}
    <FileText class="size-3.5 shrink-0 {wrap ? 'mt-[0.2rem]' : ''}" />
  {:else}
    <Search class="size-3.5 shrink-0 {wrap ? 'mt-[0.2rem]' : ''}" />
  {/if}
  <span class="shrink-0">{verb}{subject ? ':' : ''}</span>
  {#if wrap && subject}
    <!-- The suffix follows the text inline; a query breaks between words, a URL anywhere. -->
    <span class="min-w-0 break-words">
      {#if fetch && safeURL(subject)}
        <a class="[overflow-wrap:anywhere] hover:underline" href={subject} target="_blank" rel="noopener noreferrer nofollow">{subject}</a>
      {:else}
        {subject}
      {/if}
      {#if suffix}<span class="{part.status === 'error' ? 'text-danger' : ''}">({suffix})</span>{/if}
    </span>
  {:else}
    {#if subject}
      {#if fetch && safeURL(subject)}
        <a class="min-w-0 truncate hover:underline" href={subject} target="_blank" rel="noopener noreferrer nofollow" data-tooltip={subject}>{subject}</a>
      {:else}
        <span class="min-w-0 truncate" data-tooltip={subject}>{subject}</span>
      {/if}
    {/if}
    {#if suffix}<span class="shrink-0 {part.status === 'error' ? 'text-danger' : ''}">({suffix})</span>{/if}
  {/if}
</div>
