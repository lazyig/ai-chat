<script lang="ts">
  // Audit events (O22), for all links or one link, newest first.
  import Button from '../components/ui/Button.svelte';
  import { shareApi } from './api';
  import { ACTION_LABEL, dateTime, detailText } from './format';
  import { errText } from '../errors';
  import { router } from '../router.svelte';
  import type { AuditEvent } from './types';

  let { linkId = '' }: { linkId?: string } = $props();

  let events = $state<AuditEvent[]>([]);
  let cursor = $state<string | null>(null);
  let loading = $state(false);
  let error = $state('');
  let loaded = $state(false);

  async function load(more = false) {
    loading = true;
    try {
      const r = await shareApi.audit(linkId || undefined, more ? (cursor ?? undefined) : undefined);
      events = more ? [...events, ...r.events] : r.events;
      cursor = r.next_cursor;
      error = '';
    } catch (e) {
      error = errText(e);
    } finally {
      loading = false;
      loaded = true;
    }
  }

  $effect(() => {
    void linkId;
    void load();
  });
</script>

{#if error}
  <p class="text-sm text-danger">{error} <button type="button" class="ml-1 underline" onclick={() => load()}>다시 시도</button></p>
{:else if loaded && events.length === 0}
  <p class="text-sm text-muted-foreground">기록이 없습니다.</p>
{/if}
<ol class="divide-y divide-border" data-audit-list>
  {#each events as ev (ev.id)}
    <li class="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 py-2 text-sm">
      <time class="shrink-0 text-xs text-muted-foreground tabular-nums" datetime={ev.at}>{dateTime(ev.at)}</time>
      <span class="font-medium">{ACTION_LABEL[ev.action] ?? ev.action}</span>
      <span class="text-xs text-muted-foreground">{ev.actor}</span>
      {#if !linkId && ev.link_id}
        <a class="text-xs text-primary hover:underline" href={router.href(`/shares/${ev.link_id}`)} onclick={(e) => { e.preventDefault(); router.navigate(`/shares/${ev.link_id}`); }}>링크 보기</a>
      {/if}
      {#if detailText(ev.detail)}<span class="w-full text-xs break-all text-muted-foreground">{detailText(ev.detail)}</span>{/if}
    </li>
  {/each}
</ol>
{#if cursor}
  <div class="mt-2"><Button variant="ghost" size="sm" disabled={loading} onclick={() => load(true)}>더 보기</Button></div>
{/if}
