<script lang="ts">
  // One share link (design 8.3): state, usage bars, actions (policy, rotate,
  // revoke, delete, recalc), label/note/expiry edits, and read-only views of
  // its guest sessions (O16/O17), conversations (O19/O20), recent turns
  // (O18) and audit log (O22) during the retention window.
  import ArrowLeft from '@lucide/svelte/icons/arrow-left';
  import LinkArt from '../components/art/LinkArt.svelte';
  import RotateCw from '@lucide/svelte/icons/rotate-cw';
  import Ban from '@lucide/svelte/icons/ban';
  import Trash from '@lucide/svelte/icons/trash';
  import Pencil from '@lucide/svelte/icons/pencil';
  import RefreshCcw from '@lucide/svelte/icons/refresh-ccw';
  import Button from '../components/ui/Button.svelte';
  import Dialog from '../components/ui/Dialog.svelte';
  import QuotaBars from './QuotaBars.svelte';
  import AuditList from './AuditList.svelte';
  import GuestConversationView from './GuestConversationView.svelte';
  import { shareApi } from './api';
  import { STATE_CLASS, STATE_LABEL, OUTCOME_LABEL, dateTime, relative, shortDateTime } from './format';
  import { EXPIRY_PRESETS, expiresAtFor, koMessage, toLocalInput, type ExpiryPreset } from './policy';
  import { compact } from './quota';
  import { CREDIT_TOOLTIP, formatCredits } from './credits';
  import { router } from '../router.svelte';
  import { models } from '../state/models.svelte';
  import { ui } from '../state/ui.svelte';
  import { ApiError, AuthError } from '../api';
  import { errText } from '../errors';
  import type { GuestConversationSummary, Link, OwnerDevice, OwnerSession, UsageRow } from './types';

  let {
    id,
    onAction,
    onEditPolicy,
    onChanged,
  }: {
    id: string;
    onAction: (kind: 'revoke' | 'rotate' | 'delete', link: Link) => void;
    onEditPolicy: (link: Link) => void;
    onChanged: (link: Link) => void;
  } = $props();

  let link = $state<Link | null>(null);
  let error = $state('');
  let notFound = $state(false);

  async function load() {
    try {
      link = await shareApi.link(id);
      error = '';
    } catch (e) {
      if (e instanceof AuthError) return;
      if (e instanceof ApiError && e.status === 404) notFound = true;
      else error = errText(e);
    }
  }
  void load();

  function setLink(l: Link) {
    link = l;
    onChanged(l);
  }

  // ---- Label / note / expiry (O12) ----
  let editOpen = $state(false);
  let label = $state('');
  let note = $state('');
  let preset = $state<ExpiryPreset>('none');
  let custom = $state('');
  let keepExpiry = $state(true);
  let saving = $state(false);
  let editError = $state('');
  function openEdit() {
    if (!link) return;
    label = link.label;
    note = link.note;
    keepExpiry = true;
    preset = link.expires_at ? 'custom' : 'none';
    custom = toLocalInput(link.expires_at);
    editError = '';
    editOpen = true;
  }
  async function saveEdit(e?: SubmitEvent) {
    e?.preventDefault();
    if (!link) return;
    saving = true;
    editError = '';
    try {
      const patch: { label: string; note: string; expires_at?: string | null } = { label: label.trim(), note: note.trim() };
      if (link.state === 'active' && !keepExpiry) patch.expires_at = expiresAtFor(preset, custom);
      setLink(await shareApi.updateLink(link.id, patch));
      editOpen = false;
      ui.toast('저장했습니다');
    } catch (err) {
      if (!(err instanceof AuthError)) editError = errText(err);
    } finally {
      saving = false;
    }
  }

  async function recalc() {
    if (!link) return;
    try {
      const r = await shareApi.recalc(link.id);
      link = { ...link, quota: r.quota };
      ui.toast('사용량을 다시 맞췄습니다');
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('사용량을 다시 맞추지 못했습니다: ' + errText(e));
    }
  }

  // ---- Sub views ----
  type Sub = 'sessions' | 'devices' | 'conversations' | 'turns' | 'audit';
  let sub = $state<Sub>('sessions');

  // App user: the signed-in devices (O25, O26).
  let devices = $state<OwnerDevice[] | null>(null);
  let devicesError = $state('');
  async function loadDevices() {
    try {
      devices = (await shareApi.devices(id)).devices;
      devicesError = '';
    } catch (e) {
      if (!(e instanceof AuthError)) devicesError = errText(e);
    }
  }
  async function revokeDevice(d: OwnerDevice) {
    try {
      const r = await shareApi.revokeDevice(id, d.id);
      devices = (devices ?? []).map((x) => (x.id === r.id ? r : x));
      ui.toast('기기를 로그아웃시켰습니다');
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('로그아웃 실패: ' + errText(e));
    }
  }
  const deviceLive = (d: OwnerDevice) => !d.revoked_at && new Date(d.expires_at).getTime() > Date.now();

  let sessions = $state<OwnerSession[] | null>(null);
  let sessionsError = $state('');
  async function loadSessions() {
    try {
      sessions = (await shareApi.sessions(id)).sessions;
      sessionsError = '';
    } catch (e) {
      if (!(e instanceof AuthError)) sessionsError = errText(e);
    }
  }
  let revokeTarget = $state<OwnerSession | null>(null);
  let revokeOpen = $state(false);
  $effect(() => {
    if (revokeTarget) revokeOpen = true;
  });
  $effect(() => {
    if (!revokeOpen) revokeTarget = null;
  });
  async function revokeSession() {
    const s = revokeTarget;
    revokeOpen = false;
    if (!s) return;
    try {
      const r = await shareApi.revokeSession(id, s.id);
      sessions = (sessions ?? []).map((x) => (x.id === r.id ? r : x));
      ui.toast('세션을 종료했습니다');
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('세션 종료 실패: ' + errText(e));
    }
  }

  let convSession = $state(''); // filter by session id
  let convs = $state<GuestConversationSummary[] | null>(null);
  let convCursor = $state<string | null>(null);
  let convError = $state('');
  async function loadConvs(more = false) {
    try {
      const r = await shareApi.conversations(id, { session_id: convSession || undefined, limit: 50, cursor: more ? (convCursor ?? undefined) : undefined });
      convs = more ? [...(convs ?? []), ...r.conversations] : r.conversations;
      convCursor = r.next_cursor;
      convError = '';
    } catch (e) {
      if (!(e instanceof AuthError)) convError = errText(e);
    }
  }
  let viewConv = $state<GuestConversationSummary | null>(null);
  /** The turn whose weight snapshot is shown inline (touch: no tooltips). */
  let weightsTurn = $state<string | null>(null);
  let usageWidth = $state(0);

  let turns = $state<UsageRow[] | null>(null);
  let turnsCursor = $state<string | null>(null);
  let turnsError = $state('');
  async function loadTurns(more = false) {
    try {
      const r = await shareApi.usage(id, more ? (turnsCursor ?? undefined) : undefined);
      turns = more ? [...(turns ?? []), ...r.turns] : r.turns;
      turnsCursor = r.next_cursor;
      if (link && r.quota) link = { ...link, quota: r.quota };
      turnsError = '';
    } catch (e) {
      if (!(e instanceof AuthError)) turnsError = errText(e);
    }
  }

  $effect(() => {
    if (sub === 'sessions' && sessions === null) void loadSessions();
    if (sub === 'devices' && devices === null) void loadDevices();
    if (sub === 'turns' && turns === null) void loadTurns();
  });
  $effect(() => {
    void convSession;
    if (sub === 'conversations') void loadConvs();
  });

  function showConversations(sessionId: string) {
    convSession = sessionId;
    sub = 'conversations';
  }

  const sessionName = (s: { display_name: string; id: string }) => s.display_name || `게스트 ${s.id.slice(0, 6)}`;
  const tok = (n: number | undefined | null) => (n == null ? '–' : compact(n));
  /** The weight snapshot of a turn as a tooltip. */
  function weightsText(t: UsageRow): string {
    const w = t.weights;
    if (!w) return '크레딧 도입 전의 기록입니다';
    const name = w.unknown ? '맞는 항목 없음(가장 큰 가중치)' : `${w.label || w.pattern}`;
    return `${name}: 입력 ${formatCredits(w.input_per_mtok)} / 출력 ${formatCredits(w.output_per_mtok)} 크레딧(100만 토큰당), 검색 ${formatCredits(w.web_search)}, 읽기 ${formatCredits(w.web_fetch)}, 코드 ${formatCredits(w.code_exec_turn)} · 가중치 v${w.version}`;
  }
  const p = $derived(link?.policy);
  const features = $derived.by(() => {
    if (!p) return '';
    const f = p.features;
    const on: string[] = [];
    if (f.attachments) on.push('첨부');
    if (f.web_search) on.push('웹 검색');
    if (f.web_fetch) on.push('페이지 읽기');
    if (f.code_execution) on.push('코드 실행');
    if (f.show_thinking) on.push('생각 표시');
    if (f.fast) on.push('빠른 모드');
    return on.length ? on.join(', ') : '없음';
  });
  const SUBS = $derived<{ value: Sub; label: string }[]>([
    { value: 'sessions', label: '세션' },
    ...(link?.app_email ? [{ value: 'devices' as Sub, label: '기기' }] : []),
    { value: 'conversations', label: '대화' },
    { value: 'turns', label: '사용 기록' },
    { value: 'audit', label: '감사' },
  ]);
  const input = 'h-9 w-full rounded-lg border border-input bg-background px-2.5 text-sm outline-none focus:border-primary pointer-coarse:h-10';
</script>

<!-- Landscape notch: clear of the right inset, and of the left one unless
     the docked sidebar already covers that edge. -->
<div
  class="flex h-full min-w-0 flex-1 flex-col pr-[env(safe-area-inset-right)] pl-[env(safe-area-inset-left)] {ui.sidebarOpen ? 'md:pl-0' : ''}"
  data-link-detail={id}
>
  <header class="flex h-14 shrink-0 items-center gap-1 px-2 md:px-3">
    <Button variant="ghost" size="icon-sm" aria-label="공유 링크 목록" data-tooltip="공유 링크 목록" data-tooltip-side="bottom" onclick={() => router.navigate('/shares')}>
      <ArrowLeft class="size-4" />
    </Button>
    <h1 class="min-w-0 flex-1 truncate px-1 text-sm font-medium">{link ? link.label || '이름 없음' : '공유 링크'}</h1>
  </header>

  <div class="min-h-0 flex-1 overflow-y-auto">
    <div class="mx-auto w-full max-w-4xl space-y-4 px-4 pb-[max(2rem,env(safe-area-inset-bottom))] md:px-6">
      {#if notFound}
        <div class="mt-8 text-center text-sm text-muted-foreground">
          <div class="mb-2 flex justify-center"><LinkArt kind="missing" /></div>
          링크를 찾을 수 없습니다. 이미 삭제되었을 수 있습니다.
        </div>
      {:else if error}
        <p class="mt-6 text-sm text-danger">{error} <button type="button" class="ml-1 underline" onclick={load}>다시 시도</button></p>
      {:else if !link}
        <div class="h-40 animate-pulse rounded-xl bg-accent/60" aria-label="불러오는 중"></div>
      {:else}
        <section class="rounded-xl border border-border bg-card p-4">
          <div class="flex flex-wrap items-center gap-2">
            <span class="rounded-full px-2 py-0.5 text-xs font-medium {STATE_CLASS[link.state]}" data-link-state>{STATE_LABEL[link.state]}</span>
            {#if link.app_email}
              <span class="text-xs text-muted-foreground" data-app-user>
                앱 사용자 <span class="font-medium text-foreground">{link.app_email}</span> · {link.app_bound ? 'Google 계정 연결됨' : '아직 로그인 안 함'}
              </span>
            {:else}
              <span class="font-mono text-xs text-muted-foreground" data-tooltip="공개 식별자 (비밀 부분은 다시 볼 수 없습니다)">/s/{link.public_id}#…</span>
            {/if}
            <span class="text-xs text-muted-foreground">정책 v{link.policy_version}</span>
            <div class="flex-1"></div>
            <Button variant="ghost" size="sm" onclick={openEdit} disabled={link.state === 'deleting'} data-edit-meta><Pencil class="size-4" />이름·만료</Button>
          </div>
          {#if link.note}<p class="mt-2 text-sm whitespace-pre-wrap wrap-anywhere text-muted-foreground">{link.note}</p>{/if}
          <dl class="mt-3 grid gap-x-6 gap-y-1 text-sm sm:grid-cols-2">
            <div class="flex gap-2"><dt class="shrink-0 whitespace-nowrap text-muted-foreground">만든 날</dt><dd class="min-w-0 wrap-anywhere">{dateTime(link.created_at)}</dd></div>
            <div class="flex gap-2"><dt class="shrink-0 whitespace-nowrap text-muted-foreground">만료</dt><dd class="min-w-0 wrap-anywhere">{link.expires_at ? `${dateTime(link.expires_at)} (${relative(link.expires_at)})` : '없음'}</dd></div>
            <div class="flex gap-2"><dt class="shrink-0 whitespace-nowrap text-muted-foreground">최근 사용</dt><dd class="min-w-0 wrap-anywhere">{link.last_used_at ? relative(link.last_used_at) : '없음'}</dd></div>
            {#if link.revoked_at}<div class="flex gap-2"><dt class="shrink-0 whitespace-nowrap text-muted-foreground">폐기</dt><dd class="min-w-0 wrap-anywhere">{dateTime(link.revoked_at)}</dd></div>{/if}
            {#if link.purge_after}
              <div class="flex gap-2 sm:col-span-2"><dt class="shrink-0 whitespace-nowrap text-muted-foreground">보존</dt><dd class="min-w-0 wrap-anywhere">{dateTime(link.purge_after)}에 게스트 데이터가 삭제됩니다</dd></div>
            {/if}
          </dl>
          {#if link.warnings?.length}
            <ul class="mt-3 space-y-1 text-xs text-amber-700 dark:text-amber-300">
              {#each link.warnings as w, i (i)}<li>• {koMessage(w)}</li>{/each}
            </ul>
          {/if}
          <div class="mt-4 flex flex-wrap gap-2">
            {#if link.state === 'active'}
              <Button variant="ghost" size="sm" class="border border-border" onclick={() => onEditPolicy(link!)} data-edit-policy><Pencil class="size-4" />정책 수정</Button>
              {#if !link.app_email}
                <Button variant="ghost" size="sm" class="border border-border" onclick={() => onAction('rotate', link!)} data-rotate><RotateCw class="size-4" />새 주소 발급</Button>
              {/if}
            {/if}
            {#if link.state === 'active' || link.state === 'expired'}
              <Button variant="ghost" size="sm" class="border border-border text-danger!" onclick={() => onAction('revoke', link!)} data-revoke><Ban class="size-4" />폐기</Button>
            {/if}
            {#if link.state !== 'deleting'}
              <Button variant="ghost" size="sm" class="border border-border text-danger!" onclick={() => onAction('delete', link!)} data-delete><Trash class="size-4" />삭제</Button>
              <Button variant="ghost" size="sm" onclick={recalc} data-tooltip="기록된 사용 내역으로 사용량 숫자를 다시 맞춥니다 (숫자가 이상할 때만)"><RefreshCcw class="size-4" />사용량 다시 맞추기</Button>
            {/if}
          </div>
          {#if link.state !== 'deleting'}
            <!-- The recalc tooltip, for touch screens (no hover). -->
            <p class="mt-2 hidden text-xs text-muted-foreground pointer-coarse:block" data-recalc-hint>사용량 다시 맞추기: 기록된 사용 내역으로 사용량 숫자를 다시 맞춥니다. 숫자가 이상할 때만 쓰세요.</p>
          {/if}
        </section>

        <section class="rounded-xl border border-border bg-card p-4">
          <h2 class="mb-3 text-sm font-semibold">사용량</h2>
          <QuotaBars quota={link.quota} />
          {#if p}
            <p class="mt-3 text-xs text-muted-foreground">
              모델: {p.models.allowed.map((m) => (models.has(m.provider, m.model) ? models.label(m.provider, m.model) : m.model)).join(', ') || '없음'}
              {p.models.guest_can_choose ? '' : ' (선택 불가)'} · 기능: {features}
            </p>
          {/if}
        </section>

        <section class="rounded-xl border border-border bg-card p-4">
          <div class="-mt-1 mb-3 flex gap-1 border-b border-border" role="tablist" aria-label="게스트 기록">
            {#each SUBS as s (s.value)}
              <button
                type="button"
                role="tab"
                aria-selected={sub === s.value}
                class="-mb-px border-b-2 px-3 py-2 text-sm whitespace-nowrap pointer-coarse:py-2.5 {sub === s.value ? 'border-primary font-medium' : 'border-transparent text-muted-foreground hover:text-foreground'}"
                onclick={() => (sub = s.value)}
              >
                {s.label}
              </button>
            {/each}
          </div>

          {#if sub === 'sessions'}
            {#if sessionsError}
              <p class="text-sm text-danger">{sessionsError}</p>
            {:else if sessions === null}
              <div class="h-16 animate-pulse rounded bg-accent/60"></div>
            {:else if sessions.length === 0}
              <p class="text-sm text-muted-foreground">아직 이 링크를 연 사람이 없습니다.</p>
            {:else}
              <ul class="divide-y divide-border" data-session-list>
                {#each sessions as s (s.id)}
                  <li class="flex flex-wrap items-center gap-x-3 gap-y-1 py-2 text-sm">
                    <span class="min-w-0 font-medium">{sessionName(s)}</span>
                    {#if s.revoked_at}<span class="rounded-full bg-danger/10 px-2 py-0.5 text-xs text-danger">종료됨</span>{/if}
                    <span class="text-xs text-muted-foreground">시작 {relative(s.created_at)} · 최근 {relative(s.last_seen_at)}</span>
                    <span class="text-xs text-muted-foreground tabular-nums">
                      턴 {s.usage.turns} · 입력 {tok(s.usage.input_tokens)} · 출력 {tok(s.usage.output_tokens)}{s.usage.credits != null
                        ? ` · ${formatCredits(s.usage.credits)} 크레딧`
                        : ''}{s.usage.conversations != null ? ` · 대화 ${s.usage.conversations}` : ''}
                    </span>
                    <div class="flex-1"></div>
                    <Button variant="ghost" size="sm" onclick={() => showConversations(s.id)}>대화 보기</Button>
                    {#if !s.revoked_at}
                      <Button variant="ghost" size="sm" class="text-danger!" onclick={() => (revokeTarget = s)}>세션 종료</Button>
                    {/if}
                  </li>
                {/each}
              </ul>
            {/if}
          {:else if sub === 'devices'}
            {#if devicesError}
              <p class="text-sm text-danger">{devicesError}</p>
            {:else if devices === null}
              <div class="h-16 animate-pulse rounded bg-accent/60"></div>
            {:else if devices.length === 0}
              <p class="text-sm text-muted-foreground">아직 앱에서 로그인한 기기가 없습니다.</p>
            {:else}
              <ul class="divide-y divide-border" data-device-list>
                {#each devices as d (d.id)}
                  <li class="flex flex-wrap items-center gap-x-3 gap-y-1 py-2 text-sm">
                    <span class="min-w-0 font-medium">{d.label || `기기 ${d.id.slice(0, 6)}`}</span>
                    {#if d.revoked_at}
                      <span class="rounded-full bg-muted px-2 py-0.5 text-xs text-muted-foreground">로그아웃됨</span>
                    {:else if !deviceLive(d)}
                      <span class="rounded-full bg-muted px-2 py-0.5 text-xs text-muted-foreground">만료됨</span>
                    {/if}
                    <span class="text-xs text-muted-foreground">로그인 {relative(d.created_at)} · 최근 {relative(d.last_seen_at)}</span>
                    <div class="flex-1"></div>
                    {#if deviceLive(d)}
                      <Button variant="ghost" size="sm" class="text-danger!" onclick={() => revokeDevice(d)}>로그아웃</Button>
                    {/if}
                  </li>
                {/each}
              </ul>
              <p class="mt-2 text-xs text-muted-foreground">로그아웃시킨 기기도 다시 로그인할 수 있습니다. 이 사람의 사용을 막으려면 세션을 종료하거나 링크를 폐기하세요.</p>
            {/if}
          {:else if sub === 'conversations'}
            <div class="mb-2 flex items-center gap-2">
              {#if convSession}
                <span class="text-xs text-muted-foreground">세션 {sessions?.find((s) => s.id === convSession)?.display_name || convSession.slice(0, 8)}의 대화</span>
                <button type="button" class="text-xs text-primary hover:underline pointer-coarse:-my-2 pointer-coarse:min-h-10 pointer-coarse:px-1" onclick={() => (convSession = '')}>전체 보기</button>
              {:else}
                <span class="text-xs text-muted-foreground">게스트 대화는 읽기 전용입니다.</span>
              {/if}
            </div>
            {#if convError}
              <p class="text-sm text-danger">{convError}</p>
            {:else if convs === null}
              <div class="h-16 animate-pulse rounded bg-accent/60"></div>
            {:else if convs.length === 0}
              <p class="text-sm text-muted-foreground">대화가 없습니다.</p>
            {:else}
              <ul class="divide-y divide-border" data-guest-conversations>
                {#each convs as c (c.id)}
                  <li>
                    <button type="button" class="flex w-full flex-wrap items-baseline gap-x-3 py-2 text-left text-sm hover:bg-accent/50" onclick={() => (viewConv = c)}>
                      <span class="min-w-0 flex-1 truncate font-medium">{c.title || '새 대화'}</span>
                      <span class="text-xs text-muted-foreground">{c.display_name || `게스트 ${c.session_id.slice(0, 6)}`} · {relative(c.updated_at)}</span>
                    </button>
                  </li>
                {/each}
              </ul>
              {#if convCursor}<Button variant="ghost" size="sm" onclick={() => loadConvs(true)}>더 보기</Button>{/if}
            {/if}
          {:else if sub === 'turns'}
            {#if turnsError}
              <p class="text-sm text-danger">{turnsError}</p>
            {:else if turns === null}
              <div class="h-16 animate-pulse rounded bg-accent/60"></div>
            {:else if turns.length === 0}
              <p class="text-sm text-muted-foreground">사용 기록이 없습니다.</p>
            {:else}
              <div class="scroll-x-cue overflow-x-auto" bind:clientWidth={usageWidth}>
                <table class="w-full min-w-[36rem] text-left text-xs" data-usage-table>
                  <thead class="text-muted-foreground">
                    <tr>
                      <th class="py-1.5 pr-3 font-medium">시각</th>
                      <th class="py-1.5 pr-3 font-medium">모델</th>
                      <th class="py-1.5 pr-3 font-medium">결과</th>
                      <th class="py-1.5 pr-3 text-right font-medium">입력</th>
                      <th class="py-1.5 pr-3 text-right font-medium">출력</th>
                      <th class="py-1.5 pr-3 text-right font-medium">검색·읽기·코드</th>
                      <th class="py-1.5 pr-3 text-right font-medium" data-tooltip={CREDIT_TOOLTIP}>크레딧</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y divide-border tabular-nums">
                    {#each turns as t (t.id)}
                      {@const c = t.charged ?? t.reserved}
                      <tr class={weightsTurn === t.id ? 'border-b-0!' : ''}>
                        <td class="py-1.5 pr-3 whitespace-nowrap"><span class="max-sm:hidden">{dateTime(t.created_at)}</span><span class="sm:hidden">{shortDateTime(t.created_at)}</span></td>
                        <td class="py-1.5 pr-3">{models.has(t.provider, t.model) ? models.label(t.provider, t.model) : t.model}</td>
                        <td class="py-1.5 pr-3">
                          {t.status === 'reserved' ? '진행 중(예약)' : (OUTCOME_LABEL[t.outcome ?? ''] ?? t.outcome ?? '')}{t.usage_final === false ? ' · 예약 청구' : ''}
                        </td>
                        <td class="py-1.5 pr-3 text-right">{tok(c.input_tokens)}</td>
                        <td class="py-1.5 pr-3 text-right">{tok(c.output_tokens)}</td>
                        <td class="py-1.5 pr-3 text-right">{c.web_searches}·{c.web_fetches}·{c.code_exec_turns}</td>
                        <td class="py-1.5 pr-3 text-right {t.weights?.unknown ? 'text-amber-600 dark:text-amber-400' : ''}" data-tooltip={weightsText(t)} data-usage-credits>
                          <!-- Touch: the weight tooltip opens as a row below. -->
                          <span class="pointer-coarse:hidden">{c.credits == null ? '–' : formatCredits(c.credits)}</span>
                          <button
                            type="button"
                            class="-my-1.5 -mr-3 hidden min-h-10 min-w-10 pr-3 text-right underline decoration-dotted underline-offset-2 pointer-coarse:inline-block"
                            aria-expanded={weightsTurn === t.id}
                            aria-label="{c.credits == null ? '–' : formatCredits(c.credits)} 크레딧, 가중치 보기"
                            onclick={() => (weightsTurn = weightsTurn === t.id ? null : t.id)}
                          >
                            {c.credits == null ? '–' : formatCredits(c.credits)}
                          </button>
                        </td>
                      </tr>
                      {#if weightsTurn === t.id}
                        <tr>
                          <td colspan="7" class="pb-2">
                            <!-- Pinned to the visible part of the scroller. -->
                            <p class="sticky left-0 text-muted-foreground" style:width="{usageWidth}px" data-usage-weights>{weightsText(t)}</p>
                          </td>
                        </tr>
                      {/if}
                    {/each}
                  </tbody>
                </table>
              </div>
              {#if turnsCursor}<Button variant="ghost" size="sm" onclick={() => loadTurns(true)}>더 보기</Button>{/if}
            {/if}
          {:else}
            <AuditList linkId={id} />
          {/if}
        </section>
      {/if}
    </div>
  </div>
</div>

{#if viewConv}
  <GuestConversationView linkId={id} conversation={viewConv} onClose={() => (viewConv = null)} />
{/if}

<Dialog bind:open={editOpen} title="이름·메모·만료">
  <form id="link-meta-form" class="space-y-3" onsubmit={saveEdit}>
    <div>
      <label for="lm-label" class="block text-xs font-medium">이름</label>
      <input id="lm-label" class="{input} mt-1" bind:value={label} maxlength="200" />
    </div>
    <div>
      <label for="lm-note" class="block text-xs font-medium">메모</label>
      <input id="lm-note" class="{input} mt-1" bind:value={note} maxlength="2000" />
    </div>
    {#if link?.state === 'active'}
      <fieldset class="space-y-2">
        <legend class="text-xs font-medium">만료</legend>
        <label class="flex items-center gap-2 text-sm pointer-coarse:min-h-10"><input type="checkbox" bind:checked={keepExpiry} />지금 만료 설정 유지</label>
        {#if !keepExpiry}
          <select class={input} bind:value={preset} aria-label="새 만료">
            {#each EXPIRY_PRESETS as o (o.value)}<option value={o.value}>{o.value === 'none' ? o.label : o.value === 'custom' ? o.label : `지금부터 ${o.label}`}</option>{/each}
          </select>
          {#if preset === 'custom'}<input type="datetime-local" class={input} bind:value={custom} aria-label="만료 시각" />{/if}
        {/if}
      </fieldset>
    {/if}
    {#if editError}<p class="text-sm text-danger" role="alert">{editError}</p>{/if}
  </form>
  {#snippet footer()}
    <Button variant="ghost" onclick={() => (editOpen = false)}>취소</Button>
    <Button type="submit" form="link-meta-form" disabled={saving}>저장</Button>
  {/snippet}
</Dialog>

<Dialog
  bind:open={revokeOpen}
  title="세션을 종료할까요?"
  description={revokeTarget ? `${sessionName(revokeTarget)}의 세션을 종료합니다. 진행 중인 응답은 중단되고, 그 브라우저로는 다시 참여할 수 없습니다. 링크를 가진 사람은 다른 브라우저로 새 세션을 만들 수 있으므로, 완전히 내보내려면 링크를 재발급하세요(재발급 시 모든 세션 종료).` : ''}
  initialFocus="[data-cancel]"
>
  {#snippet children()}{/snippet}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (revokeOpen = false)}>취소</Button>
    <Button variant="destructive" onclick={revokeSession}>종료</Button>
  {/snippet}
</Dialog>

<style>
  /* Edge shadows on a sideways scroller while more content lies that way:
     the covers scroll with the content (local), the shadows stay (scroll). */
  .scroll-x-cue {
    --cue: color-mix(in srgb, var(--foreground) 14%, transparent);
    background:
      linear-gradient(to right, var(--card) 40%, transparent) left / 1.5rem 100% no-repeat local,
      linear-gradient(to left, var(--card) 40%, transparent) right / 1.5rem 100% no-repeat local,
      radial-gradient(farthest-side at 0 50%, var(--cue), transparent) left / 0.75rem 100% no-repeat scroll,
      radial-gradient(farthest-side at 100% 50%, var(--cue), transparent) right / 0.75rem 100% no-repeat scroll;
  }
</style>
