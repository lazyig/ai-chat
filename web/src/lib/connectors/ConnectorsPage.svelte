<script lang="ts">
  // Connector management (/connectors), loaded on demand: add, connect
  // (OAuth in the browser), permissions per connector and tool, remove. It
  // is also where the OAuth callback returns to (?connected / ?error).
  import { onMount } from 'svelte';
  import MenuIcon from '@lucide/svelte/icons/menu';
  import PanelLeft from '@lucide/svelte/icons/panel-left';
  import Plus from '@lucide/svelte/icons/plus';
  import Plug from '@lucide/svelte/icons/plug';
  import Ellipsis from '@lucide/svelte/icons/ellipsis';
  import ChevronRight from '@lucide/svelte/icons/chevron-right';
  import LoaderCircle from '@lucide/svelte/icons/loader-circle';
  import Button from '../components/ui/Button.svelte';
  import Dialog from '../components/ui/Dialog.svelte';
  import Menu, { type MenuItem } from '../components/ui/Menu.svelte';
  import ConnectorDialog from './ConnectorDialog.svelte';
  import { AuthError } from '../api';
  import { connectors } from '../state/connectors.svelte';
  import { ui } from '../state/ui.svelte';
  import { aboutConnector, connectorApi, connectorErrText, koConnectorError, type Connector, type ConnectorInput, type DefaultMode, type ToolMode } from './api';

  let dialogOpen = $state(false);
  let editing = $state<Connector | null>(null);
  let removing = $state<Connector | null>(null);
  let removeOpen = $state(false);
  let busy = $state<Record<string, boolean>>({});
  let expanded = $state<Record<string, boolean>>({});

  onMount(async () => {
    const q = new URLSearchParams(location.search);
    if (q.size) history.replaceState(null, '', location.pathname);
    await connectors.load();
    const error = q.get('error');
    if (error) ui.showError('연결하지 못했습니다: ' + koConnectorError(error));
    else if (q.has('connected')) {
      const c = connectors.list.find((x) => x.id === q.get('connector'));
      if (c?.authorized) await connect(c, false);
    }
  });

  async function act(c: Connector, what: string, run: () => Promise<void>) {
    if (busy[c.id]) return;
    busy[c.id] = true;
    try {
      await run();
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError(`${what}: ${connectorErrText(e)}`);
    } finally {
      busy[c.id] = false;
    }
  }

  const connect = (c: Connector, login = true) =>
    act(c, `${c.name}에 연결하지 못했습니다`, async () => {
      if ((await connectors.connect(c, login)) === 'connected') {
        const n = connectors.list.find((x) => x.id === c.id)?.tools.length ?? 0;
        ui.toast(`${c.name}에 연결했습니다 (도구 ${n}개)`);
      }
    });
  const update = (c: Connector, input: ConnectorInput) =>
    act(c, '저장하지 못했습니다', async () => connectors.put(await connectorApi.update(c.id, input)));

  function add() {
    editing = null;
    dialogOpen = true;
  }

  function menu(c: Connector): MenuItem[] {
    const out: MenuItem[] = [
      { label: '수정', onSelect: () => ((editing = c), (dialogOpen = true)) },
      { label: '도구 목록 새로고침', onSelect: () => void connect(c) },
    ];
    if (c.auth_type === 'oauth' && c.authorized)
      out.push({ label: '로그아웃', onSelect: () => void act(c, '로그아웃하지 못했습니다', async () => connectors.put(await connectorApi.disconnect(c.id))) });
    out.push({ label: '삭제', danger: true, onSelect: () => ((removing = c), (removeOpen = true)) });
    return out;
  }

  async function confirmRemove() {
    const c = removing;
    removeOpen = false;
    if (c) await act(c, '삭제하지 못했습니다', async () => {
      await connectors.remove(c.id);
      ui.toast(`${c.name} 커넥터를 삭제했습니다`);
    });
  }

  function status(c: Connector): { text: string; klass: string } {
    if (!c.authorized) return { text: '로그인 필요', klass: 'bg-muted text-muted-foreground' };
    if (c.last_error) return { text: '오류', klass: 'bg-danger/10 text-danger' };
    if (!c.tools_at) return { text: '확인 전', klass: 'bg-muted text-muted-foreground' };
    return { text: '연결됨', klass: 'bg-primary/10 text-foreground' };
  }

  const DEFAULTS: { value: DefaultMode; label: string }[] = [
    { value: 'auto', label: '읽기는 자동, 나머지는 확인' },
    { value: 'ask', label: '항상 확인' },
    { value: 'allow', label: '모두 자동 허용' },
  ];
  const MODES: { value: ToolMode | ''; label: string }[] = [
    { value: '', label: '기본값' },
    { value: 'allow', label: '자동 허용' },
    { value: 'ask', label: '매번 확인' },
    { value: 'off', label: '사용 안 함' },
  ];
  const select = 'h-8 rounded-lg border border-border bg-background px-2 text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring';
</script>

<div class="flex min-h-0 flex-1 flex-col" data-connectors-page>
  <header class="flex h-14 shrink-0 items-center gap-2 px-3">
    {#if ui.isMobile}
      <Button variant="ghost" size="icon-sm" aria-label="대화 목록 열기" onclick={() => (ui.drawerOpen = true)}><MenuIcon class="size-4" /></Button>
    {:else if !ui.sidebarOpen}
      <Button variant="ghost" size="icon-sm" aria-label="사이드바 열기" data-tooltip="사이드바 열기" onclick={() => ui.toggleSidebar()}><PanelLeft class="size-4" /></Button>
    {/if}
    <h1 class="text-[15px] font-semibold">커넥터</h1>
    {#if !connectors.unavailable}
      <Button size="sm" class="ml-auto" onclick={add} data-add-connector><Plus class="size-4" />추가</Button>
    {/if}
  </header>
  <div class="min-h-0 flex-1 overflow-y-auto">
    <div class="mx-auto w-full max-w-3xl px-4 pb-10">
      <p class="text-sm text-muted-foreground">
        MCP 서버를 연결하면 모델이 대화 중에 그 서비스의 도구를 쓸 수 있습니다. 도구 정보는 미리 싣지 않고, 모델이 필요할 때 검색해 불러옵니다.
      </p>
      {#if connectors.unavailable}
        <p class="mt-8 text-center text-sm text-muted-foreground">이 서버는 커넥터를 지원하지 않습니다.</p>
      {:else if connectors.error}
        <p class="mt-4 text-sm text-danger">{connectors.error} <button type="button" class="ml-1 underline" onclick={() => connectors.load()}>다시 시도</button></p>
      {:else if !connectors.loaded}
        <div class="mt-4 h-24 animate-pulse rounded-xl bg-accent/60" aria-label="불러오는 중"></div>
      {:else if connectors.list.length === 0}
        <div class="mt-10 text-center text-sm text-muted-foreground">
          <Plug class="mx-auto mb-2 size-6" />
          연결된 커넥터가 없습니다.
        </div>
      {/if}
      <ul class="mt-4 space-y-3" data-connector-list>
        {#each connectors.list as c (c.id)}
          {@const st = status(c)}
          <li class="rounded-xl border border-border bg-card p-4" data-connector={c.slug}>
            <div class="flex items-start gap-2">
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="truncate font-medium">{c.name}</span>
                  <span class="rounded-full px-2 py-0.5 text-xs font-medium {st.klass}" data-connector-status>{st.text}</span>
                  {#if busy[c.id]}<LoaderCircle class="size-3.5 animate-spin text-muted-foreground" />{/if}
                </div>
                <div class="mt-0.5 truncate font-mono text-xs text-muted-foreground" data-tooltip={c.url}>{c.url}</div>
                {#if aboutConnector(c)}<p class="mt-1 line-clamp-2 text-sm text-muted-foreground">{aboutConnector(c)}</p>{/if}
                {#if c.last_error}<p class="mt-1 text-xs break-words text-danger">{koConnectorError(c.last_error)}</p>{/if}
              </div>
              {#if !c.authorized && c.auth_type === 'oauth'}
                <Button size="sm" disabled={busy[c.id]} onclick={() => connect(c)} data-connect>로그인</Button>
              {:else if !c.tools_at || c.last_error}
                <Button size="sm" variant="ghost" disabled={busy[c.id]} onclick={() => connect(c)} data-connect>연결 확인</Button>
              {/if}
              <Menu items={menu(c)} label="커넥터 메뉴" align="end">
                {#snippet trigger({ open, toggle, id })}
                  <Button variant="ghost" size="icon-sm" aria-label="{c.name} 메뉴" aria-haspopup="menu" aria-expanded={open} aria-controls={id} onclick={toggle}>
                    <Ellipsis class="size-4" />
                  </Button>
                {/snippet}
              </Menu>
            </div>
            <div class="mt-3 flex flex-wrap items-center gap-x-4 gap-y-2 text-xs">
              <label class="flex items-center gap-2">
                <span class="text-muted-foreground">도구 실행</span>
                <select class={select} value={c.default_mode} data-default-mode onchange={(e) => update(c, { default_mode: e.currentTarget.value as DefaultMode })}>
                  {#each DEFAULTS as d (d.value)}<option value={d.value}>{d.label}</option>{/each}
                </select>
              </label>
              {#if c.tools.length}
                <button
                  type="button"
                  class="inline-flex items-center gap-1 text-muted-foreground hover:text-foreground"
                  aria-expanded={!!expanded[c.id]}
                  data-tools-toggle
                  onclick={() => (expanded[c.id] = !expanded[c.id])}
                >
                  <ChevronRight class="size-3.5 transition-transform {expanded[c.id] ? 'rotate-90' : ''}" />
                  도구 {c.tools.length}개
                </button>
              {/if}
            </div>
            {#if c.default_mode === 'allow'}
              <p class="mt-2 text-xs text-muted-foreground">쓰기·삭제 도구도 확인 없이 실행됩니다.</p>
            {/if}
            {#if expanded[c.id]}
              <ul class="mt-3 divide-y divide-border border-t border-border">
                {#each c.tools as t (t.name)}
                  <li class="flex items-start gap-3 py-2" data-tool={t.name}>
                    <div class="min-w-0 flex-1">
                      <div class="flex flex-wrap items-center gap-x-2 text-sm">
                        <span>{t.title || t.name}</span>
                        {#if t.title}<span class="font-mono text-xs text-muted-foreground">{t.name}</span>{/if}
                        {#if t.read_only}<span class="rounded bg-muted px-1.5 text-xs text-muted-foreground">읽기</span>{/if}
                      </div>
                      {#if t.description}<p class="mt-0.5 line-clamp-2 text-xs text-muted-foreground">{t.description}</p>{/if}
                    </div>
                    <select
                      class="{select} shrink-0"
                      aria-label="{t.title || t.name} 권한"
                      value={c.tool_modes[t.name] ?? ''}
                      onchange={(e) => update(c, { tool_modes: { [t.name]: e.currentTarget.value as ToolMode | '' } })}
                    >
                      {#each MODES as m (m.value)}<option value={m.value}>{m.label}</option>{/each}
                    </select>
                  </li>
                {/each}
              </ul>
            {/if}
          </li>
        {/each}
      </ul>
    </div>
  </div>
</div>

<ConnectorDialog bind:open={dialogOpen} target={editing} onSaved={(c, now) => now && void connect(c)} />

<Dialog
  bind:open={removeOpen}
  title="커넥터를 삭제할까요?"
  description={removing ? `"${removing.name}"의 주소, 권한, 저장된 인증 정보가 지워집니다. 지난 대화 내용은 그대로입니다.` : ''}
  initialFocus="[data-cancel]"
>
  {#snippet children()}{/snippet}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (removeOpen = false)}>취소</Button>
    <Button variant="destructive" onclick={confirmRemove} data-confirm-remove>삭제</Button>
  {/snippet}
</Dialog>
