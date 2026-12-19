<script lang="ts">
  // Guest header: remaining turns, an output token bar (the scope closer to
  // its limit), time left until the link expires (design 8.2). Orange past
  // 80%, red when exhausted. Click opens the per-metric details.
  import Gauge from '@lucide/svelte/icons/gauge';
  import { mode } from '../mode.svelte';
  import { METRIC_LABEL } from '../errors';
  import { exhaustedText, level, maxRatio, metricValue, minRemaining, timeLeft, usedRatio, type Level } from '../share/quota';
  import { CREDIT_TOOLTIP, formatCredits } from '../share/credits';
  import type { Metric } from '../share/types';

  const q = $derived(mode.quota);
  let open = $state(false);
  let root: HTMLDivElement | undefined = $state();

  // Re-render the time left every minute.
  let now = $state(Date.now());
  $effect(() => {
    const t = setInterval(() => (now = Date.now()), 60_000);
    return () => clearInterval(t);
  });

  const turnsLeft = $derived(q ? minRemaining(q, 'turns') : null);
  const outRatio = $derived(q ? maxRatio(q, 'output_tokens') : null);
  const turnRatio = $derived(q ? maxRatio(q, 'turns') : null);
  /** Remaining credits of the tighter scope (null: no credit cap). */
  const creditsLeft = $derived(q ? minRemaining(q, 'credits') : null);
  const creditRatio = $derived(q ? maxRatio(q, 'credits') : null);
  const exhausted = $derived(!!q?.exhausted);
  const lvl = $derived<Level>(level(Math.max(outRatio ?? 0, turnRatio ?? 0, creditRatio ?? 0, maxRatio(q ?? { link: {}, expires_at: null, exhausted: null }, 'input_tokens') ?? 0), exhausted));
  const left = $derived(timeLeft(q?.expires_at, now));
  const reason = $derived(exhaustedText(q));

  const color: Record<Level, string> = { ok: 'bg-primary', warn: 'bg-amber-500', danger: 'bg-danger' };
  const text: Record<Level, string> = { ok: 'text-muted-foreground', warn: 'text-amber-600 dark:text-amber-400', danger: 'text-danger' };

  const SESSION_KEYS = ['turns', 'credits', 'input_tokens', 'output_tokens', 'web_searches', 'web_fetches', 'code_exec_turns', 'conversations'];
  const LINK_KEYS = ['turns', 'credits', 'input_tokens', 'output_tokens', 'web_searches', 'web_fetches', 'code_exec_turns'];
  const rows = (src: Record<string, Metric> | undefined, keys: string[]) =>
    keys.map((k) => ({ key: k, m: src?.[k] })).filter((r): r is { key: string; m: Metric } => !!r.m && r.m.limit !== null);

  const summary = $derived(
    [
      turnsLeft !== null ? `남은 턴 ${turnsLeft.toLocaleString('ko-KR')}` : '',
      outRatio !== null ? `출력 토큰 ${Math.round(outRatio * 100)}% 사용` : '',
      creditsLeft !== null ? `남은 크레딧 ${formatCredits(creditsLeft)}` : '',
      left ? `만료까지 ${left}` : '',
    ]
      .filter(Boolean)
      .join(', '),
  );

  $effect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      if (root && !root.contains(e.target as Node)) open = false;
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.isComposing) {
        e.preventDefault();
        e.stopPropagation();
        open = false;
        (root?.querySelector('[aria-haspopup]') as HTMLElement | null)?.focus();
      }
    };
    document.addEventListener('pointerdown', onDown, true);
    document.addEventListener('keydown', onKey, true);
    return () => {
      document.removeEventListener('pointerdown', onDown, true);
      document.removeEventListener('keydown', onKey, true);
    };
  });
</script>

{#if q}
  <div class="relative shrink-0" bind:this={root} data-quota-indicator data-quota-level={lvl}>
    <button
      type="button"
      class="inline-flex h-8 items-center gap-2 rounded-lg px-2 text-xs tabular-nums hover:bg-accent pointer-coarse:h-10 {text[lvl]}"
      aria-label="사용 한도: {exhausted ? reason : summary}"
      data-tooltip={exhausted ? reason : '사용 한도 자세히'}
      data-tooltip-side="bottom"
      aria-haspopup="dialog"
      aria-expanded={open}
      onclick={() => (open = !open)}
    >
      <Gauge class="size-4 shrink-0" />
      {#if turnsLeft !== null}<span data-quota-turns>{exhausted ? '한도 소진' : `${turnsLeft.toLocaleString('ko-KR')}턴`}</span>{/if}
      {#if outRatio !== null}
        <span class="h-1.5 w-10 overflow-hidden rounded-full bg-foreground/15 max-sm:hidden" aria-hidden="true">
          <span class="block h-full rounded-full {color[lvl]}" style:width="{Math.max(4, Math.round((1 - outRatio) * 100))}%"></span>
        </span>
      {/if}
      {#if creditsLeft !== null && !exhausted}<span class="max-sm:hidden" data-quota-credits>{formatCredits(creditsLeft)} 크레딧</span>{/if}
      {#if left}<span class="max-sm:hidden" data-quota-time>{left}</span>{/if}
    </button>
    {#if open}
      <!-- Capped to the viewport below the header (~4.5rem) and scrollable: on
           short screens the link expiry at the end would be cut off. -->
      <div
        role="dialog"
        aria-label="사용 한도"
        class="absolute top-full right-0 z-30 mt-1 max-h-[calc(100dvh-4.5rem-env(safe-area-inset-bottom))] w-72 overflow-y-auto overscroll-contain rounded-xl border border-border bg-card p-3 text-sm text-foreground shadow-lg max-sm:fixed max-sm:top-14 max-sm:right-2 max-sm:[@media(max-height:500px)]:top-11 max-sm:left-2 max-sm:w-auto"
        data-quota-popover
      >
        {#if reason}<p class="mb-2 rounded-lg bg-danger/10 px-2.5 py-1.5 text-xs text-danger">{reason}</p>{/if}
        {#each [{ title: '내 세션', list: rows(q.session as Record<string, Metric> | undefined, SESSION_KEYS) }, { title: '이 링크 전체', list: rows(q.link as Record<string, Metric>, LINK_KEYS) }] as sec (sec.title)}
          {#if sec.list.length}
            <h3 class="mt-2 mb-1 text-xs font-medium text-muted-foreground first:mt-0">{sec.title}</h3>
            <ul class="space-y-1.5">
              {#each sec.list as r (r.key)}
                {@const ratio = usedRatio(r.m) ?? 0}
                {@const l = level(ratio)}
                <li>
                  <div class="flex justify-between gap-2 text-xs"><span data-tooltip={r.key === 'credits' ? CREDIT_TOOLTIP : undefined}>{METRIC_LABEL[r.key] ?? r.key}</span><span class="tabular-nums {text[l]}">{metricValue(r.key, r.m)}</span></div>
                  <div class="mt-0.5 h-1 overflow-hidden rounded-full bg-accent" aria-hidden="true">
                    <div class="h-full rounded-full {color[l]}" style:width="{Math.round(ratio * 100)}%"></div>
                  </div>
                </li>
              {/each}
            </ul>
          {/if}
        {/each}
        {#if creditsLeft !== null}
          <p class="mt-3 text-xs text-muted-foreground" data-credit-note>크레딧: {CREDIT_TOOLTIP}</p>
        {/if}
        {#if q.expires_at}
          <p class="mt-3 text-xs text-muted-foreground">
            링크 만료: {new Date(q.expires_at).toLocaleString('ko-KR', { dateStyle: 'medium', timeStyle: 'short' })}{left ? ` (${left} 남음)` : ''}
          </p>
        {/if}
      </div>
    {/if}
  </div>
{/if}
