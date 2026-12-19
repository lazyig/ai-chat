<script lang="ts">
  // Per-conversation server tools: web search with its web fetch sub-option
  // (phase B) and code execution (phase C, hidden for models without it);
  // the owner's connectors (MCP servers) the model may use.
  // Unsupported web tools are disabled (the reason replaces the hint); tools the model
  // applied differently (SSE notice tools_effective) are told. Effort and thinking display sit next to the
  // model selector (ModelOptions).
  import Wrench from '@lucide/svelte/icons/wrench';
  import { chat } from '../state/chat.svelte';
  import { connectors } from '../state/connectors.svelte';
  import { aboutConnector } from '../connectors/api';
  import { router } from '../router.svelte';
  import { models } from '../state/models.svelte';
  import { mode } from '../mode.svelte';

  let open = $state(false);
  let root: HTMLDivElement | undefined = $state();
  let panel: HTMLDivElement | undefined = $state();
  // Like Menu: in the top layer the panel escapes the home scroller that
  // would clip it, and is placed from the button's rect, kept inside the
  // viewport (flipped below when there is more room, height capped).
  const topLayer = typeof HTMLElement !== 'undefined' && 'showPopover' in HTMLElement.prototype;
  const GAP = 8;
  const MARGIN = 8;

  function place() {
    if (!root || !panel) return;
    const r = root.getBoundingClientRect();
    const vv = window.visualViewport;
    const vTop = (vv?.offsetTop ?? 0) + MARGIN;
    const vBottom = (vv ? vv.offsetTop + vv.height : innerHeight) - MARGIN;
    const vLeft = (vv?.offsetLeft ?? 0) + MARGIN;
    const vRight = (vv ? vv.offsetLeft + vv.width : innerWidth) - MARGIN;
    panel.style.maxHeight = '';
    const { width, height } = panel.getBoundingClientRect();
    const above = r.top - GAP - vTop;
    const below = vBottom - r.bottom - GAP;
    const up = height <= above || above >= below;
    const room = Math.max(0, up ? above : below);
    if (height > room) panel.style.maxHeight = `${room}px`;
    panel.style.top = `${up ? r.top - GAP - Math.min(height, room) : r.bottom + GAP}px`;
    panel.style.left = `${Math.max(vLeft, Math.min(r.left, vRight - width))}px`;
  }

  const caps = $derived(models.caps(chat.selected.provider, chat.selected.model));
  const settings = $derived(chat.settings);
  const webSearch = $derived(!!settings.web_search);
  const webFetch = $derived(!!settings.web_fetch);
  const searchOK = $derived(!!caps?.web_search);
  const fetchOK = $derived(!!caps?.web_fetch);
  const codeExec = $derived(!!settings.code_execution);
  const codeOK = $derived(!!caps?.code_execution);
  // An existing conversation is still loading: its settings are unknown
  // (chat.settings is empty), so the button waits instead of showing the
  // defaults (no dot) and then flipping.
  const pending = $derived(!chat.current.ready);
  // Connectors: the owner's only; a model without function calling cannot use them.
  const showConnectors = $derived(!mode.guest && connectors.loaded && !connectors.unavailable);
  const connectorsOK = $derived(!!caps?.client_tools);
  const connectorOn = $derived((id: string) => !!settings.connectors?.includes(id));
  const nonDefault = $derived(
    !pending && ((webSearch && searchOK) || (codeExec && codeOK) || (connectorsOK && connectors.list.some((c) => connectorOn(c.id)))),
  );
  function manageConnectors() {
    open = false;
    router.navigate('/connectors');
  }
  // Guests see only the tools the link allows for this model (the server cut
  // the caps by the policy and what it can enforce: no Gemini tools, design
  // 2.4); with none, there is no tools button at all.
  const showSearch = $derived(!mode.guest || searchOK);
  const anyTool = $derived(!mode.guest || searchOK || codeOK);

  /** Tools the latest answer applied differently (notice tools_effective). */
  const appliedTools = $derived.by(() => {
    const msgs = chat.current.messages;
    for (let i = msgs.length - 1; i >= 0; i--) {
      if (msgs[i].role === 'assistant') {
        const m = msgs[i];
        return m.provider === chat.selected.provider && m.model === chat.selected.model ? m.effective_tools : undefined;
      }
    }
    return undefined;
  });

  $effect(() => {
    if (pending) open = false;
  });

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
    let frame = 0;
    const replace = (e?: Event) => {
      if (e?.target instanceof Node && panel?.contains(e.target)) return;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(place);
    };
    let ro: ResizeObserver | undefined;
    if (topLayer && panel) {
      if (!panel.matches(':popover-open')) panel.showPopover();
      place();
      document.addEventListener('scroll', replace, { capture: true, passive: true });
      window.addEventListener('resize', replace);
      window.visualViewport?.addEventListener('resize', replace);
      // The warnings appear and go with the switches: the height changes.
      if (typeof ResizeObserver !== 'undefined') {
        ro = new ResizeObserver(() => replace());
        ro.observe(panel);
      }
    }
    document.addEventListener('pointerdown', onDown, true);
    document.addEventListener('keydown', onKey, true);
    return () => {
      cancelAnimationFrame(frame);
      ro?.disconnect();
      document.removeEventListener('scroll', replace, { capture: true });
      window.removeEventListener('resize', replace);
      window.visualViewport?.removeEventListener('resize', replace);
      document.removeEventListener('pointerdown', onDown, true);
      document.removeEventListener('keydown', onKey, true);
    };
  });
</script>

{#snippet toggle(o: { title: string; hint: string; checked: boolean; ok: boolean; off: string; data: string; onchange: (v: boolean) => void })}
  <label class="flex items-center justify-between gap-3 {o.ok ? '' : 'opacity-50'}">
    <span>
      <span class="block font-medium">{o.title}</span>
      <span class="line-clamp-3 text-xs break-keep text-muted-foreground">{o.ok ? o.hint : o.off}</span>
    </span>
    <input
      type="checkbox"
      role="switch"
      class="peer sr-only"
      checked={o.checked}
      disabled={!o.ok}
      data-toggle={o.data}
      onchange={(e) => o.onchange(e.currentTarget.checked)}
    />
    <span
      aria-hidden="true"
      class="relative h-5 w-9 shrink-0 rounded-full bg-input transition-colors peer-checked:bg-primary peer-focus-visible:ring-2 peer-focus-visible:ring-ring after:absolute after:top-0.5 after:left-0.5 after:size-4 after:rounded-full after:bg-white after:shadow after:transition-transform peer-checked:after:translate-x-4"
    ></span>
  </label>
{/snippet}

{#if anyTool}
<div class="relative" bind:this={root}>
  <button
    type="button"
    class="relative inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-50 {pending && chat.current.loading
      ? 'animate-pulse motion-reduce:animate-none'
      : ''} pointer-coarse:after:absolute pointer-coarse:after:inset-x-0 pointer-coarse:after:-inset-y-1"
    aria-label="도구"
    data-tooltip={`도구 (${['웹 검색', codeOK && '코드 실행', showConnectors && '커넥터'].filter(Boolean).join(', ')})`}
    aria-haspopup="dialog"
    aria-expanded={open}
    data-tools-button
    disabled={pending}
    onclick={() => (open = !open)}
  >
    <Wrench class="size-4" />
    {#if nonDefault}<span class="absolute top-1.5 right-1.5 size-1.5 rounded-full bg-primary"></span>{/if}
  </button>
  {#if open}
    <div
      bind:this={panel}
      role="dialog"
      aria-label="도구"
      popover={topLayer ? 'manual' : undefined}
      class="z-30 w-72 max-w-[calc(100vw-1rem)] overflow-y-auto overscroll-contain rounded-xl border border-border bg-card p-3 text-sm text-foreground shadow-lg {topLayer
        ? 'fixed inset-auto m-0'
        : 'absolute bottom-full left-0 mb-2'}"
      data-tools-popover
    >
      {#if showSearch}
      {@render toggle({
        title: '웹 검색',
        hint: appliedTools?.web_search === false ? '커넥터와 함께 쓸 수 없어 이 모델에서는 적용되지 않음' : '모델이 필요할 때 웹을 검색하고 출처를 보여 줍니다',
        checked: webSearch && searchOK,
        ok: searchOK,
        off: '이 모델은 웹 검색을 지원하지 않습니다',
        data: 'web-search',
        onchange: (v: boolean) => chat.setSettings({ web_search: v }),
      })}
      {#if !mode.guest || fetchOK}
      <div class="mt-2 ml-4 border-l border-border pl-3">
        {@render toggle({
          title: '페이지 읽기',
          hint: appliedTools?.web_fetch === false ? '이 모델에서는 적용되지 않음' : '대화나 검색 결과에 나온 주소의 내용을 읽습니다',
          checked: webFetch && fetchOK && webSearch && searchOK,
          ok: fetchOK && webSearch && searchOK,
          off: !fetchOK ? '이 모델은 페이지 읽기를 지원하지 않습니다' : '웹 검색을 켜야 쓸 수 있습니다',
          data: 'web-fetch',
          onchange: (v: boolean) => chat.setSettings({ web_fetch: v }),
        })}
      </div>
      {/if}
      {/if}
      {#if webSearch && searchOK}
        <p class="mt-2 rounded-lg bg-muted px-2.5 py-1.5 text-xs break-keep text-muted-foreground" data-tools-warning>
          켜면 모델이 자동으로 검색{webFetch && fetchOK ? '·페이지 읽기' : ''}를 합니다. 대화 내용이 검색어{webFetch && fetchOK ? '나 주소' : ''}에 들어갈 수 있습니다.
          {#if appliedTools?.web_search === 'basic'}<br />이 모델에서는 기본 검색(결과 필터링 없음)으로 적용됩니다.{/if}
        </p>
      {/if}
      {#if codeOK}
        <div class="{showSearch ? 'mt-3 border-t border-border pt-3' : ''}" data-code-section>
          {@render toggle({
            title: '코드 실행',
            hint: appliedTools?.code_execution === false ? '이 모델에서는 적용되지 않음' : '모델이 샌드박스에서 코드를 실행하고 결과와 파일을 보여 줍니다',
            checked: codeExec,
            ok: true,
            off: '',
            data: 'code-execution',
            onchange: (v: boolean) => chat.setSettings({ code_execution: v }),
          })}
          {#if codeExec}
            <p class="mt-2 rounded-lg bg-muted px-2.5 py-1.5 text-xs break-keep text-muted-foreground" data-code-warning>
              켜면 모델이 필요할 때 자동으로 코드를 실행합니다. 대화 내용이 실행 환경에 들어갈 수 있습니다.
            </p>
          {/if}
        </div>
      {/if}
      {#if showConnectors}
        <div class="{showSearch || codeOK ? 'mt-3 border-t border-border pt-3' : ''} space-y-2" data-connector-section>
          <div class="flex items-center justify-between">
            <span class="text-xs font-medium text-muted-foreground">커넥터</span>
            <button type="button" class="text-xs text-primary hover:underline" onclick={manageConnectors} data-manage-connectors>{connectors.list.length ? '관리' : '추가'}</button>
          </div>
          {#each connectors.list as c (c.id)}
            {@render toggle({
              title: c.name,
              hint: appliedTools?.connectors === false ? '이 모델에서는 적용되지 않음' : aboutConnector(c) || '필요할 때 도구를 불러옵니다',
              checked: connectorOn(c.id) && connectorsOK && c.authorized,
              ok: connectorsOK && c.authorized,
              off: connectorsOK ? '로그인이 필요합니다' : '이 모델은 도구 호출을 지원하지 않습니다',
              data: 'connector-' + c.slug,
              onchange: (v: boolean) => chat.setConnector(c.id, v),
            })}
          {/each}
        </div>
      {/if}
    </div>
  {/if}
</div>
{/if}
