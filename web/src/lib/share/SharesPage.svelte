<script lang="ts">
  // Owner share link management (design 8.3), loaded on demand: tabs for
  // links, templates and the audit log, the kill switch (O1/O2), the policy
  // editor (create link / template, edit), the one-time URL display, and the
  // link detail page (/shares/{id}).
  import MenuIcon from '@lucide/svelte/icons/menu';
  import PanelLeft from '@lucide/svelte/icons/panel-left';
  import Plus from '@lucide/svelte/icons/plus';
  import Ellipsis from '@lucide/svelte/icons/ellipsis';
  import Eye from '@lucide/svelte/icons/eye';
  import RotateCw from '@lucide/svelte/icons/rotate-cw';
  import Ban from '@lucide/svelte/icons/ban';
  import Trash from '@lucide/svelte/icons/trash';
  import Pencil from '@lucide/svelte/icons/pencil';
  import LinkArt from '../components/art/LinkArt.svelte';
  import NoTemplates from '../components/art/NoTemplates.svelte';
  import Button from '../components/ui/Button.svelte';
  import Dialog from '../components/ui/Dialog.svelte';
  import Menu, { type MenuItem } from '../components/ui/Menu.svelte';
  import PolicyEditor, { type EditorTarget } from './PolicyEditor.svelte';
  import SecretUrlDialog from './SecretUrlDialog.svelte';
  import LinkActionDialogs, { type LinkAction } from './LinkActionDialogs.svelte';
  import ShareLinkDetail from './ShareLinkDetail.svelte';
  import AuditList from './AuditList.svelte';
  import WeightsEditor from './WeightsEditor.svelte';
  import QuotaBars from './QuotaBars.svelte';
  import { shareApi, shareURL, type LinkFilter } from './api';
  import { STATE_CLASS, STATE_LABEL, dateTime, relative } from './format';
  import { durationLabel } from './policy';
  import { router } from '../router.svelte';
  import { ui } from '../state/ui.svelte';
  import { ApiError, AuthError } from '../api';
  import { errText } from '../errors';
  import type { Link, Template } from './types';

  const route = $derived(router.route);
  const tab = $derived(route.name === 'shares' ? (route.tab ?? 'links') : 'links');
  const detailId = $derived(route.name === 'share' ? route.id : '');

  // ---- Kill switch (O1/O2) ----
  let enabled = $state<boolean | null>(null);
  /** The server has share links off (SHARE_LINKS=false: the owner API answers 404). */
  let unavailable = $state(false);
  let killOpen = $state(false);
  async function loadSettings() {
    try {
      enabled = (await shareApi.settings()).enabled;
      unavailable = false;
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) unavailable = true;
      else if (!(e instanceof AuthError)) ui.showError('공유 설정을 불러오지 못했습니다: ' + errText(e));
    }
  }
  async function setEnabled(v: boolean) {
    killOpen = false;
    try {
      enabled = (await shareApi.setSettings(v)).enabled;
      ui.toast(enabled ? '공유를 다시 켰습니다' : '모든 공유 링크를 중지했습니다');
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('공유 설정 변경 실패: ' + errText(e));
    }
  }
  void loadSettings();

  // ---- Links (O9) ----
  let filter = $state<LinkFilter>('active');
  let links = $state<Link[]>([]);
  let linksCursor = $state<string | null>(null);
  let linksLoaded = $state(false);
  let linksError = $state('');
  let linksLoading = $state(false);
  let linksGen = 0;
  async function loadLinks(more = false) {
    const gen = ++linksGen;
    linksLoading = true;
    try {
      const r = await shareApi.links(filter, more ? (linksCursor ?? undefined) : undefined);
      if (gen !== linksGen) return;
      links = more ? [...links, ...r.links] : r.links;
      linksCursor = r.next_cursor;
      linksError = '';
    } catch (e) {
      if (gen === linksGen && !(e instanceof AuthError)) linksError = errText(e);
    } finally {
      if (gen === linksGen) {
        linksLoading = false;
        linksLoaded = true;
      }
    }
  }
  $effect(() => {
    void filter;
    if (!unavailable) void loadLinks();
  });

  // ---- Templates (O5) ----
  let templates = $state<Template[]>([]);
  let templatesLoaded = $state(false);
  let templatesError = $state('');
  async function loadTemplates() {
    try {
      templates = (await shareApi.templates()).templates;
      templatesError = '';
    } catch (e) {
      if (!(e instanceof AuthError)) templatesError = errText(e);
    } finally {
      templatesLoaded = true;
    }
  }
  $effect(() => {
    if (tab === 'templates' && !templatesLoaded && !unavailable) void loadTemplates();
  });
  let deleteTemplate = $state<Template | null>(null);
  let deleteTemplateOpen = $state(false);
  $effect(() => {
    if (deleteTemplate) deleteTemplateOpen = true;
  });
  $effect(() => {
    if (!deleteTemplateOpen) deleteTemplate = null;
  });
  async function confirmDeleteTemplate() {
    const t = deleteTemplate;
    deleteTemplateOpen = false;
    if (!t) return;
    try {
      await shareApi.deleteTemplate(t.id);
      templates = templates.filter((x) => x.id !== t.id);
      ui.toast('템플릿을 삭제했습니다');
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('템플릿 삭제 실패: ' + errText(e));
    }
  }

  // ---- Editor, actions, one-time URL ----
  let editor = $state<EditorTarget | null>(null);
  let action = $state<LinkAction | null>(null);
  let secretUrl = $state('');
  let secretTitle = $state('');
  let secretWarnings = $state<string[]>([]);
  /** Bumped to make an open detail page reload after an action. */
  let detailRev = $state(0);

  function showSecret(path: string, title: string, warnings: string[] = []) {
    secretTitle = title;
    secretWarnings = warnings;
    secretUrl = shareURL(path);
  }

  function upsertLink(l: Link) {
    const i = links.findIndex((x) => x.id === l.id);
    const matches = filter === 'all' || l.state === filter;
    if (i >= 0) links = matches ? links.map((x) => (x.id === l.id ? l : x)) : links.filter((x) => x.id !== l.id);
    else if (matches) links = [l, ...links];
  }

  function onLinkCreated(l: Link, path: string | null, warnings: string[]) {
    editor = null;
    upsertLink(l);
    // An app user has no address to hand out: they sign in in the app.
    if (path) showSecret(path, '공유 링크를 만들었습니다', warnings);
    else ui.toast(`앱 사용자를 등록했습니다: ${l.app_email}`);
    router.navigate(`/shares/${l.id}`);
  }

  function onAction(l: Link, path?: string | null) {
    upsertLink(l);
    detailRev++;
    if (path) showSecret(path, '새 주소를 발급했습니다');
  }

  function onTemplateSaved(t: Template) {
    editor = null;
    templates = [...templates.filter((x) => x.id !== t.id), t].sort((a, b) => a.name.localeCompare(b.name, 'ko'));
  }

  function linkItems(l: Link): MenuItem[] {
    const out: MenuItem[] = [{ label: '자세히 보기', icon: Eye, onSelect: () => router.navigate(`/shares/${l.id}`) }];
    if (l.state === 'active') {
      out.push({ label: '정책 수정', icon: Pencil, onSelect: () => (editor = { kind: 'link-policy', link: l }) });
      if (!l.app_email) out.push({ label: '새 주소 발급', icon: RotateCw, onSelect: () => (action = { kind: 'rotate', link: l }) });
      out.push({ label: '폐기', icon: Ban, onSelect: () => (action = { kind: 'revoke', link: l }) });
    } else if (l.state === 'expired') {
      out.push({ label: '폐기', icon: Ban, onSelect: () => (action = { kind: 'revoke', link: l }) });
    }
    if (l.state !== 'deleting') out.push({ separator: true }, { label: '삭제', icon: Trash, danger: true, onSelect: () => (action = { kind: 'delete', link: l }) });
    return out;
  }

  const FILTERS: { value: LinkFilter; label: string }[] = [
    { value: 'active', label: '활성' },
    { value: 'expired', label: '만료' },
    { value: 'revoked', label: '폐기' },
    { value: 'deleting', label: '삭제 중' },
    { value: 'all', label: '전체' },
  ];
  const TABS = [
    { value: 'links', label: '링크', path: '/shares' },
    { value: 'templates', label: '템플릿', path: '/shares/templates' },
    { value: 'audit', label: '감사 기록', path: '/shares/audit' },
    { value: 'weights', label: '가중치', path: '/shares/weights' },
  ] as const;
</script>

{#if editor}
  <PolicyEditor
    target={editor}
    onCancel={() => (editor = null)}
    {onLinkCreated}
    onLinkSaved={(l) => {
      editor = null;
      onAction(l);
    }}
    {onTemplateSaved}
  />
{:else if detailId}
  {#key detailId + ':' + detailRev}
    <ShareLinkDetail
      id={detailId}
      onAction={(kind, l) => (action = { kind, link: l })}
      onEditPolicy={(l) => (editor = { kind: 'link-policy', link: l })}
      onChanged={upsertLink}
    />
  {/key}
{:else}
  <!-- Landscape notch: clear of the right inset, and of the left one unless
       the docked sidebar already covers that edge. -->
  <div
    class="flex h-full min-w-0 flex-1 flex-col pr-[env(safe-area-inset-right)] pl-[env(safe-area-inset-left)] {ui.sidebarOpen ? 'md:pl-0' : ''}"
    data-shares-page
  >
    <header class="flex h-14 shrink-0 items-center gap-1 px-2 md:px-3">
      <Button variant="ghost" size="icon-sm" class="md:hidden" aria-label="사이드바 열기" data-tooltip="사이드바 열기" data-tooltip-side="bottom" onclick={() => (ui.drawerOpen = true)}>
        <MenuIcon class="size-4" />
      </Button>
      {#if !ui.sidebarOpen}
        <Button variant="ghost" size="icon-sm" class="max-md:hidden" aria-label="사이드바 펼치기" data-tooltip="사이드바 펼치기" data-tooltip-side="bottom" onclick={() => ui.toggleSidebar()}>
          <PanelLeft class="size-4" />
        </Button>
      {/if}
      <h1 class="min-w-0 flex-1 truncate px-1 text-sm font-medium">공유 링크</h1>
      {#if enabled !== null}
        <label
          class="mr-1 flex items-center gap-2 text-xs text-muted-foreground pointer-coarse:mr-0 pointer-coarse:min-h-10 pointer-coarse:px-2" data-tooltip={enabled ? '끄면 모든 링크가 즉시 막힙니다' : '공유가 중지되어 있습니다'} data-tooltip-side="bottom">
          <span class="whitespace-nowrap" data-kill-label>{enabled ? '공유 켜짐' : '공유 중지됨'}</span>
          <input
            type="checkbox"
            role="switch"
            class="peer sr-only"
            checked={enabled}
            aria-label="공유 사용"
            data-kill-switch
            onchange={(e) => {
              const v = e.currentTarget.checked;
              e.currentTarget.checked = !!enabled; // the dialog/response decides
              if (v) void setEnabled(true);
              else killOpen = true;
            }}
          />
          <span
            aria-hidden="true"
            class="relative h-5 w-9 shrink-0 rounded-full bg-input transition-colors peer-checked:bg-primary peer-focus-visible:ring-2 peer-focus-visible:ring-ring after:absolute after:top-0.5 after:left-0.5 after:size-4 after:rounded-full after:bg-white after:shadow after:transition-transform peer-checked:after:translate-x-4"
          ></span>
        </label>
      {/if}
    </header>

    <div class="min-h-0 flex-1 overflow-y-auto">
      <div class="mx-auto w-full max-w-4xl px-4 pb-[max(2rem,env(safe-area-inset-bottom))] md:px-6">
        {#if unavailable}
          <div class="mt-8 rounded-xl border border-border p-6 text-center">
            <div class="mb-3 flex justify-center text-muted-foreground"><LinkArt kind="off" /></div>
            <h2 class="text-base font-semibold">공유 링크를 사용할 수 없습니다</h2>
            <p class="mt-2 text-sm text-muted-foreground">서버에서 공유 링크 기능이 꺼져 있습니다(SHARE_LINKS). 켜면 여기서 링크를 만들고 관리할 수 있습니다.</p>
          </div>
        {:else}
          {#if enabled === false}
            <p class="mt-2 rounded-lg border border-danger/30 bg-danger/5 px-3 py-2 text-sm text-danger" role="status">공유가 중지되어 있습니다. 모든 링크가 막혀 있습니다.</p>
          {/if}
          <!-- The tablist scrolls sideways rather than wrapping its labels on a
               narrow screen; -mb-px lays the active underline over the border. -->
          <div class="mt-2 flex items-end gap-2 border-b border-border">
            <div class="-mb-px flex min-w-0 flex-1 gap-1 overflow-x-auto sm:gap-2 [scrollbar-width:none]" role="tablist" aria-label="공유 링크 화면">
              {#each TABS as t (t.value)}
                <button
                  type="button"
                  role="tab"
                  aria-selected={tab === t.value}
                  class="shrink-0 border-b-2 px-3 py-2 text-sm whitespace-nowrap max-sm:px-2 pointer-coarse:py-2.5 {tab === t.value
                    ? 'border-primary font-medium text-foreground'
                    : 'border-transparent text-muted-foreground hover:text-foreground'}"
                  onclick={() => router.navigate(t.path)}
                >
                  {t.label}
                </button>
              {/each}
            </div>
            {#if tab === 'links'}
              <Button size="sm" class="mb-1 shrink-0 max-sm:aspect-square max-sm:px-0" aria-label="새 링크" onclick={() => (editor = { kind: 'link-create' })} data-new-link
                ><Plus class="size-4" /><span class="max-sm:sr-only">새 링크</span></Button
              >
            {:else if tab === 'templates'}
              <Button size="sm" class="mb-1 shrink-0 max-sm:aspect-square max-sm:px-0" aria-label="새 템플릿" onclick={() => (editor = { kind: 'template-create' })} data-new-template
                ><Plus class="size-4" /><span class="max-sm:sr-only">새 템플릿</span></Button
              >
            {/if}
          </div>

          {#if tab === 'links'}
            <div class="mt-3 flex flex-wrap gap-1 pointer-coarse:gap-2" role="group" aria-label="상태 필터">
              {#each FILTERS as f (f.value)}
                <button
                  type="button"
                  aria-pressed={filter === f.value}
                  class="relative h-7 rounded-full border px-3 text-xs pointer-coarse:h-9 pointer-coarse:after:absolute pointer-coarse:after:-inset-y-0.5 pointer-coarse:after:inset-x-0 {filter === f.value ? 'border-primary bg-primary/10 font-medium text-foreground' : 'border-border text-muted-foreground hover:text-foreground'}"
                  onclick={() => (filter = f.value)}
                >
                  {f.label}
                </button>
              {/each}
            </div>
            {#if linksError}
              <p class="mt-4 text-sm text-danger">{linksError} <button type="button" class="ml-1 underline" onclick={() => loadLinks()}>다시 시도</button></p>
            {:else if !linksLoaded}
              <div class="mt-4 space-y-3" aria-label="불러오는 중">
                {#each [1, 2] as i (i)}<div class="h-28 animate-pulse rounded-xl bg-accent/60"></div>{/each}
              </div>
            {:else if links.length === 0}
              <div class="mt-8 text-center text-sm text-muted-foreground">
                <div class="mb-2 flex justify-center"><LinkArt kind="empty" /></div>
                {filter === 'active' ? '활성 링크가 없습니다. 새 링크를 만들어 보세요.' : '해당하는 링크가 없습니다.'}
              </div>
            {/if}
            <ul class="mt-3 space-y-3" data-link-list>
              {#each links as l (l.id)}
                <li class="rounded-xl border border-border bg-card p-4" data-link-row={l.id}>
                  <div class="flex items-start gap-2">
                    <a
                      class="min-w-0 flex-1"
                      href={router.href(`/shares/${l.id}`)}
                      onclick={(e) => {
                        e.preventDefault();
                        router.navigate(`/shares/${l.id}`);
                      }}
                    >
                      <div class="flex flex-wrap items-center gap-2">
                        <span class="truncate font-medium">{l.label || '이름 없음'}</span>
                        <span class="rounded-full px-2 py-0.5 text-xs font-medium {STATE_CLASS[l.state]}" data-link-state>{STATE_LABEL[l.state]}</span>
                      </div>
                      <div class="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-xs text-muted-foreground">
                        {#if l.app_email}
                          <span data-app-user>앱 사용자 {l.app_email}{l.app_bound ? '' : ' (아직 로그인 안 함)'}</span>
                        {:else}
                          <span class="font-mono">/s/{l.public_id}</span>
                        {/if}
                        <span data-tooltip={l.expires_at ? dateTime(l.expires_at) : undefined}>
                          {l.expires_at ? `만료 ${relative(l.expires_at)}` : '만료 없음'}
                        </span>
                        <span>{l.last_used_at ? `최근 사용 ${relative(l.last_used_at)}` : '아직 사용 안 함'}</span>
                      </div>
                    </a>
                    <Menu items={linkItems(l)} label="링크 메뉴" align="end">
                      {#snippet trigger({ open, toggle, id })}
                        <Button variant="ghost" size="icon-sm" aria-label="링크 메뉴" data-tooltip="링크 메뉴" aria-haspopup="menu" aria-expanded={open} aria-controls={id} onclick={toggle}>
                          <Ellipsis class="size-4" />
                        </Button>
                      {/snippet}
                    </Menu>
                  </div>
                  {#if l.quota}<div class="mt-3"><QuotaBars quota={l.quota} compact /></div>{/if}
                </li>
              {/each}
            </ul>
            {#if linksCursor}
              <div class="mt-3 text-center"><Button variant="ghost" size="sm" disabled={linksLoading} onclick={() => loadLinks(true)}>더 보기</Button></div>
            {/if}
          {:else if tab === 'templates'}
            <p class="mt-3 text-xs text-muted-foreground">템플릿은 새 링크 양식을 채우는 시작점입니다. 템플릿을 고쳐도 이미 만든 링크는 바뀌지 않습니다.</p>
            {#if templatesError}
              <p class="mt-4 text-sm text-danger">{templatesError} <button type="button" class="ml-1 underline" onclick={() => loadTemplates()}>다시 시도</button></p>
            {:else if templatesLoaded && templates.length === 0}
              <div class="mt-8 text-center text-sm text-muted-foreground">
                <div class="mb-2 flex justify-center"><NoTemplates /></div>
                템플릿이 없습니다.
              </div>
            {/if}
            <ul class="mt-3 space-y-3" data-template-list>
              {#each templates as t (t.id)}
                <!-- A real basis on the text: on a narrow card the actions wrap
                     below it instead of squeezing it. -->
                <li class="flex flex-wrap items-start gap-3 rounded-xl border border-border bg-card p-4">
                  <div class="min-w-0 flex-[1_1_14rem]">
                    <div class="font-medium wrap-anywhere">{t.name}</div>
                    {#if t.description}<p class="mt-0.5 text-sm wrap-anywhere text-muted-foreground">{t.description}</p>{/if}
                    <div class="mt-1 text-xs text-muted-foreground">
                      기본 만료 {durationLabel(t.default_duration_seconds)} · 턴 {t.policy.limits.link.turns.toLocaleString('ko-KR')} · 수정 {relative(t.updated_at)}
                    </div>
                  </div>
                  <div class="ml-auto flex shrink-0 gap-1">
                    <Button variant="ghost" size="sm" onclick={() => (editor = { kind: 'link-create', templateId: t.id })}>링크 만들기</Button>
                    <Button variant="ghost" size="icon-sm" aria-label="템플릿 수정" data-tooltip="템플릿 수정" onclick={() => (editor = { kind: 'template-edit', template: t })}>
                      <Pencil class="size-4" />
                    </Button>
                    <Button variant="ghost" size="icon-sm" aria-label="템플릿 삭제" data-tooltip="템플릿 삭제" onclick={() => (deleteTemplate = t)}>
                      <Trash class="size-4" />
                    </Button>
                  </div>
                </li>
              {/each}
            </ul>
          {:else if tab === 'weights'}
            <WeightsEditor />
          {:else}
            <div class="mt-3"><AuditList /></div>
          {/if}
        {/if}
      </div>
    </div>
  </div>
{/if}

<LinkActionDialogs bind:action onDone={onAction} />
<SecretUrlDialog bind:url={secretUrl} title={secretTitle} warnings={secretWarnings} />

<Dialog bind:open={killOpen} title="모든 공유 링크를 중지할까요?" description="새 요청을 즉시 거부하고 진행 중인 게스트 응답도 몇 초 안에 끊습니다. 링크와 데이터는 그대로이며 다시 켤 수 있습니다." initialFocus="[data-cancel]">
  {#snippet children()}{/snippet}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (killOpen = false)}>취소</Button>
    <Button variant="destructive" onclick={() => setEnabled(false)} data-confirm-kill>중지</Button>
  {/snippet}
</Dialog>

<Dialog
  bind:open={deleteTemplateOpen}
  title="템플릿을 삭제할까요?"
  description={deleteTemplate ? `"${deleteTemplate.name}" 템플릿이 삭제됩니다. 이 템플릿으로 만든 링크는 그대로입니다.` : ''}
  initialFocus="[data-cancel]"
>
  {#snippet children()}{/snippet}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (deleteTemplateOpen = false)}>취소</Button>
    <Button variant="destructive" onclick={confirmDeleteTemplate}>삭제</Button>
  {/snippet}
</Dialog>
