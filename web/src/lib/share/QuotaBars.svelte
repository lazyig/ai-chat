<script lang="ts">
  // The owner's view of a link's usage counters (Quota.link): one bar per metric.
  import { METRIC_LABEL } from '../errors';
  import { CREDIT_TOOLTIP } from './credits';
  import { level, metricValue, usedRatio } from './quota';
  import type { Metric, Quota } from './types';

  let { quota, compact = false }: { quota: Quota; compact?: boolean } = $props();

  const KEYS = ['turns', 'input_tokens', 'output_tokens', 'web_searches', 'web_fetches', 'code_exec_turns', 'sessions', 'attach_bytes', 'credits'];
  const COMPACT_KEYS = ['turns', 'output_tokens', 'sessions', 'credits'];
  const rows = $derived(
    (compact ? COMPACT_KEYS : KEYS)
      .map((k) => ({ key: k, m: (quota.link as Record<string, Metric>)[k] }))
      // Credits in the compact view only with a credit cap.
      .filter((r): r is { key: string; m: Metric } => !!r.m && !(compact && r.key === 'credits' && r.m.limit === null)),
  );
  const color = { ok: 'bg-primary', warn: 'bg-amber-500', danger: 'bg-danger' };
</script>

<ul class={compact ? (rows.length > 3 ? 'grid grid-cols-2 gap-3 sm:grid-cols-4' : 'grid grid-cols-3 gap-3') : 'grid gap-x-6 gap-y-3 sm:grid-cols-2'} data-quota-bars>
  {#each rows as r (r.key)}
    {@const ratio = usedRatio(r.m)}
    {@const exhausted = quota.exhausted?.scope === 'link' && quota.exhausted.metric === r.key}
    {@const l = level(ratio, exhausted)}
    <li class="min-w-0" data-quota-key={r.key}>
      <div class="flex items-baseline justify-between gap-2 text-xs">
        <span class="truncate text-muted-foreground" data-tooltip={r.key === 'credits' ? CREDIT_TOOLTIP : undefined}>{METRIC_LABEL[r.key] ?? r.key}</span>
        {#if !compact}<span class="shrink-0 tabular-nums {l === 'danger' ? 'text-danger' : ''}">{metricValue(r.key, r.m)}</span>{/if}
      </div>
      {#if compact}<div class="truncate text-xs tabular-nums">{metricValue(r.key, r.m)}</div>{/if}
      <div class="mt-1 h-1.5 overflow-hidden rounded-full bg-accent" aria-hidden="true">
        <div class="h-full rounded-full {color[l]}" style:width="{Math.round((ratio ?? 0) * 100)}%"></div>
      </div>
    </li>
  {/each}
</ul>
