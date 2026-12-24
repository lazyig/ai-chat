<script lang="ts">
  // A guest conversation as the owner sees it (O20, read-only, design 8.3):
  // the same markdown renderer (DOMPurify) as the chat; attachments and
  // generated files come from the owner endpoint O21. No actions.
  import FileText from '@lucide/svelte/icons/file-text';
  import Dialog from '../components/ui/Dialog.svelte';
  import Button from '../components/ui/Button.svelte';
  import Markdown from '../components/parts/Markdown.svelte';
  import ThinkingBlock from '../components/parts/ThinkingBlock.svelte';
  import SearchLine from '../components/parts/SearchLine.svelte';
  import ToolCallGroup from '../components/parts/ToolCallGroup.svelte';
  import Sources from '../components/parts/Sources.svelte';
  import { shareApi, ownerAttachmentURL } from './api';
  import { displayParts, messageSources } from '../parts';
  import { groupToolCalls } from '../toolGroups';
  import { preloadLibsFor } from '../markdown.svelte';
  import { models } from '../state/models.svelte';
  import { dateTime } from './format';
  import { AuthError } from '../api';
  import { errText, streamErrorText } from '../errors';
  import type { AttachmentMeta, Message } from '../types';
  import type { GuestConversationSummary } from './types';

  let { linkId, conversation, onClose }: { linkId: string; conversation: GuestConversationSummary; onClose: () => void } = $props();

  let open = $state(true);
  $effect(() => {
    if (!open) onClose();
  });

  let messages = $state<Message[]>([]);
  let hasMore = $state(false);
  let loading = $state(true);
  let error = $state('');

  async function load(before?: string) {
    loading = true;
    try {
      const d = await shareApi.conversation(linkId, conversation.id, { limit: 100, before });
      await preloadLibsFor(d.messages.map((m) => m.content), 300);
      messages = before ? [...d.messages, ...messages] : d.messages;
      hasMore = d.has_more_before;
      error = '';
    } catch (e) {
      if (!(e instanceof AuthError)) error = errText(e);
    } finally {
      loading = false;
    }
  }
  void load();

  const isImage = (a: AttachmentMeta) => /^image\/(png|jpeg|webp|gif)$/.test(a.mime_type);

  /** Status of an unfinished answer: the Korean error text (the server's in the tooltip). */
  function statusOf(m: Message): { text: string; detail?: string } {
    if (m.status === 'error') {
      const t = streamErrorText(m.error_kind, m.error);
      return { text: `오류: ${t.headline}`, detail: t.detail };
    }
    return { text: m.status === 'interrupted' ? '중단됨' : '생성 중' };
  }
</script>

{#snippet attachments(list: AttachmentMeta[] | undefined)}
  {#if list?.length}
    <div class="mt-1.5 flex flex-wrap gap-2">
      {#each list as a (a.id)}
        {#if isImage(a)}
          <a href={ownerAttachmentURL(linkId, a.id)} target="_blank" rel="noopener noreferrer" class="block overflow-hidden rounded-lg border border-border" data-tooltip={a.filename}>
            <img src={ownerAttachmentURL(linkId, a.id)} alt={a.filename} class="h-24 w-auto max-w-48 object-cover" loading="lazy" />
          </a>
        {:else}
          <a
            href={ownerAttachmentURL(linkId, a.id, true)}
            class="inline-flex max-w-60 items-center gap-1.5 rounded-lg border border-border px-2 py-1 text-xs hover:bg-accent"
            data-tooltip="내려받기"
          >
            <FileText class="size-3.5 shrink-0" /><span class="truncate">{a.filename}</span>
          </a>
        {/if}
      {/each}
    </div>
  {/if}
{/snippet}

<Dialog bind:open title={conversation.title || '새 대화'} description={`${conversation.display_name || '게스트'} · 읽기 전용`} wide>
  <div class="space-y-5" data-guest-conversation-view>
    {#if hasMore}
      <div class="text-center"><Button variant="ghost" size="sm" disabled={loading} onclick={() => load(messages[0]?.id)}>이전 메시지 보기</Button></div>
    {/if}
    {#if error}
      <p class="text-sm text-danger">{error}</p>
    {:else if loading && messages.length === 0}
      <div class="h-24 animate-pulse rounded-lg bg-accent/60"></div>
    {:else if messages.length === 0}
      <p class="text-sm text-muted-foreground">메시지가 없습니다.</p>
    {/if}
    {#each messages as m (m.id)}
      {#if m.role === 'user'}
        <div class="flex flex-col items-end">
          {#if m.content.trim()}
            <div class="max-w-[85%] rounded-2xl bg-bubble px-4 py-2.5 text-sm whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{m.content}</div>
          {/if}
          {@render attachments(m.attachments)}
          <time class="mt-1 text-xs text-muted-foreground" datetime={m.created_at}>{dateTime(m.created_at)}</time>
        </div>
      {:else if m.role === 'assistant'}
        {@const parts = m.parts?.length ? displayParts(m.parts) : null}
        {@const src = messageSources(m.parts)}
        <div class="text-sm">
          {#if parts}
            {#each groupToolCalls(parts) as b (b.key)}
              {@const p = b.kind === 'part' ? b.part : null}
              {#if b.kind === 'tools'}
                <ToolCallGroup parts={b.parts} />
              {:else if p?.type === 'thinking'}
                <ThinkingBlock text={p.text} answering />
              {:else if p?.type === 'text'}
                {#if p.text}<Markdown content={p.text} />{/if}
              {:else if p?.type === 'tool_call'}
                <SearchLine part={p} />
              {:else if p?.type === 'code'}
                <pre class="my-2 overflow-x-auto rounded-lg border border-border bg-code p-3 font-mono text-xs">{p.code}</pre>
              {:else if p?.type === 'code_result'}
                {#if p.stdout || p.stderr}
                  <pre class="my-2 max-h-48 overflow-auto rounded-lg border border-border bg-code p-3 font-mono text-xs text-muted-foreground">{p.stdout ?? ''}{p.stderr ?? ''}</pre>
                {/if}
              {/if}
            {/each}
            {#if parts.every((p) => p.type !== 'text') && m.content}<Markdown content={m.content} />{/if}
          {:else if m.content}
            <Markdown content={m.content} />
          {/if}
          {#if src.web.length || src.queries.length}<Sources sources={src.web} queries={src.queries} />{/if}
          {@render attachments(m.attachments)}
          <div class="mt-1 text-xs text-muted-foreground">
            {m.model ? (models.has(m.provider, m.model) ? models.label(m.provider, m.model) : m.model) : ''}
            {#if m.input_tokens != null || m.output_tokens != null}· 입력 {(m.input_tokens ?? 0).toLocaleString('ko-KR')} · 출력 {(m.output_tokens ?? 0).toLocaleString('ko-KR')}{/if}
            {#if m.status !== 'complete'}
              {@const st = statusOf(m)}
              · <span class={m.status === 'error' ? 'text-danger' : ''} data-tooltip={st.detail} data-guest-status>{st.text}</span>
            {/if}
          </div>
        </div>
      {/if}
    {/each}
  </div>
  {#snippet footer()}
    <Button onclick={() => (open = false)}>닫기</Button>
  {/snippet}
</Dialog>
