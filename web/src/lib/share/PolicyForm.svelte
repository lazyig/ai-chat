<script lang="ts">
  // Every field of the share policy (design 2.1, 8.3): models, features,
  // link/session/turn limits, rate and concurrency, the fixed system prompt
  // and the welcome text. Edits `policy` in place; errors and warnings (local
  // and from /policy/validate) are shown next to their field by path.
  import TriangleAlert from '@lucide/svelte/icons/triangle-alert';
  import { models } from '../state/models.svelte';
  import {
    ATTACHMENT_KINDS,
    ATTACHMENTS_PER_MESSAGE,
    CONCURRENCY_FIELDS,
    defaultPolicy,
    EFFORTS,
    getPath,
    issuesAt,
    LINK_FIELDS,
    MAX_ALLOWED_MODELS,
    RATE_FIELDS,
    SESSION_FIELDS,
    setPath,
    SYSTEM_PROMPT_MAX,
    toDisplay,
    fromDisplay,
    TURN_FIELDS,
    WELCOME_MAX,
    type NumField,
  } from './policy';
  import { CREDIT_TOOLTIP } from './credits';
  import type { AttachmentKind, ModelRef, Policy, PolicyIssue } from './types';
  import type { Effort } from '../types';

  let { policy, issues = [], idPrefix = 'pf' }: { policy: Policy; issues?: PolicyIssue[]; idPrefix?: string } = $props();

  const uid = (path: string) => `${idPrefix}-${path.replace(/\./g, '-')}`;
  const sameModel = (a: ModelRef, b: ModelRef) => a.provider === b.provider && a.model === b.model;
  const isAllowed = (m: ModelRef) => policy.models.allowed.some((x) => sameModel(x, m));

  function toggleModel(m: ModelRef, on: boolean) {
    const rest = policy.models.allowed.filter((x) => !sameModel(x, m));
    policy.models.allowed = on ? [...rest, { ...m }] : rest;
    // Keep the default inside the allowed list.
    if (!policy.models.allowed.some((x) => sameModel(x, policy.models.default))) {
      policy.models.default = policy.models.allowed[0] ? { ...policy.models.allowed[0] } : { provider: '', model: '' };
    }
  }

  /** Allowed models the live list no longer offers (kept until removed). */
  const missing = $derived(policy.models.allowed.filter((m) => !models.has(m.provider, m.model)));
  const label = (m: ModelRef) => (models.has(m.provider, m.model) ? models.label(m.provider, m.model) : `${m.model} · ${m.provider}`);
  /** Gemini tools cannot be enforced for guests (design 2.4, 12 Q3). */
  const geminiAllowed = $derived(policy.models.allowed.some((m) => m.provider.startsWith('google')));

  function toggleKind(k: AttachmentKind, on: boolean) {
    const rest = policy.features.attachment_types.filter((x) => x !== k);
    policy.features.attachment_types = on ? ATTACHMENT_KINDS.map((x) => x.kind).filter((x) => x === k || rest.includes(x)) : rest;
  }

  function numInput(f: NumField, raw: string) {
    const v = raw.trim() === '' ? NaN : Number(raw);
    setPath(policy, f.path, fromDisplay(f, v));
  }

  function setNull(f: NumField, noLimit: boolean) {
    // Back from "no limit": the default value of that field.
    setPath(policy, f.path, noLimit ? null : ((getPath(defaultPolicy(), f.path) as number | null) ?? Math.max(1, f.min)));
  }

  const unitText: Record<string, string> = { tokens: '토큰', chars: '자', mb: 'MB', count: '', credits: '크레딧' };
</script>

{#snippet issueList(path: string)}
  {#each issuesAt(issues, path) as is, i (i)}
    <p class="mt-1 text-xs text-danger" id={i === 0 ? uid(path) + '-err' : undefined}>{is.message}</p>
  {/each}
{/snippet}

{#snippet num(f: NumField)}
  {@const raw = getPath(policy, f.path) as number | null | undefined}
  {@const v = raw === undefined ? null : raw}
  {@const bad = issuesAt(issues, f.path).length > 0}
  <div class="min-w-0">
    <label for={uid(f.path)} class="block text-xs font-medium" data-tooltip={f.unit === 'credits' ? CREDIT_TOOLTIP : undefined}>{f.label}</label>
    <div class="mt-1 flex items-center gap-2">
      <div class="relative min-w-0 flex-1">
        <input
          id={uid(f.path)}
          type="number"
          inputmode={f.unit === 'mb' || f.unit === 'credits' ? 'decimal' : 'numeric'}
          step={f.unit === 'mb' || f.unit === 'credits' ? 'any' : '1'}
          min={toDisplay(f, f.min)}
          max={toDisplay(f, f.max)}
          value={v === null || (typeof v === 'number' && Number.isNaN(v)) ? '' : toDisplay(f, v)}
          disabled={v === null}
          aria-invalid={bad}
          aria-describedby={bad ? uid(f.path) + '-err' : undefined}
          oninput={(e) => numInput(f, e.currentTarget.value)}
          data-field={f.path}
          class="h-9 w-full rounded-lg border bg-background px-2.5 {f.unit === 'credits' ? 'pr-14' : 'pr-12'} text-sm tabular-nums outline-none focus:border-primary disabled:opacity-50 {bad
            ? 'border-danger'
            : 'border-input'}"
        />
        {#if unitText[f.unit]}<span class="pointer-events-none absolute top-1/2 right-2.5 -translate-y-1/2 text-xs text-muted-foreground">{unitText[f.unit]}</span>{/if}
      </div>
      {#if f.nullable}
        <label class="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground pointer-coarse:min-h-10">
          <input type="checkbox" checked={v === null} onchange={(e) => setNull(f, e.currentTarget.checked)} data-null-toggle={f.path} />
          제한 없음
        </label>
      {/if}
    </div>
    {#if f.hint}<p class="mt-1 text-xs break-keep text-muted-foreground">{f.hint}</p>{/if}
    {@render issueList(f.path)}
  </div>
{/snippet}

{#snippet sw(o: { label: string; hint?: string; checked: boolean; disabled?: boolean; data: string; onchange: (v: boolean) => void })}
  <label class="flex items-start justify-between gap-3 py-1.5 pointer-coarse:py-2.5 {o.disabled ? 'opacity-50' : ''}">
    <span class="min-w-0">
      <span class="block text-sm">{o.label}</span>
      {#if o.hint}<span class="block text-xs break-keep text-muted-foreground">{o.hint}</span>{/if}
    </span>
    <input type="checkbox" role="switch" class="peer sr-only" checked={o.checked} disabled={o.disabled} data-switch={o.data} onchange={(e) => o.onchange(e.currentTarget.checked)} />
    <span
      aria-hidden="true"
      class="relative mt-0.5 h-5 w-9 shrink-0 rounded-full bg-input transition-colors peer-checked:bg-primary peer-focus-visible:ring-2 peer-focus-visible:ring-ring after:absolute after:top-0.5 after:left-0.5 after:size-4 after:rounded-full after:bg-white after:shadow after:transition-transform peer-checked:after:translate-x-4"
    ></span>
  </label>
{/snippet}

{#snippet section(title: string, desc: string)}
  <h3 class="text-sm font-semibold">{title}</h3>
  {#if desc}<p class="mt-0.5 text-xs break-keep text-muted-foreground">{desc}</p>{/if}
{/snippet}

<div class="space-y-4" data-policy-form>
  <!-- Models -->
  <section class="rounded-xl border border-border p-4">
    {@render section('모델', '게스트가 쓸 수 있는 모델입니다. 서버의 실시간 모델 목록에서 고릅니다.')}
    <fieldset class="mt-3" aria-describedby={issuesAt(issues, 'models.allowed').length ? uid('models.allowed') + '-err' : undefined}>
      <legend class="sr-only">허용 모델</legend>
      {#if !models.loaded}
        <p class="text-xs text-muted-foreground">모델 목록을 불러오는 중…</p>
      {:else if models.providers.length === 0}
        <p class="text-xs text-danger">{models.error || '사용 가능한 모델이 없습니다'}</p>
      {/if}
      <div class="max-h-64 space-y-3 overflow-y-auto pr-1">
        {#each models.providers as p (p.id)}
          <div>
            <div class="mb-1 text-xs font-medium text-muted-foreground" data-tooltip={p.full_name}>{p.name}{p.id === 'openai' ? ' (소유자 전용)' : ''}</div>
            <div class="grid gap-x-4 gap-y-1 sm:grid-cols-2">
              {#each p.models as m (m.id)}
                {@const ref = { provider: p.id, model: m.id }}
                <label class="flex min-w-0 items-center gap-2 text-sm pointer-coarse:min-h-10">
                  <input
                    type="checkbox"
                    checked={isAllowed(ref)}
                    disabled={!isAllowed(ref) && (p.id === 'openai' || policy.models.allowed.length >= MAX_ALLOWED_MODELS)}
                    onchange={(e) => toggleModel(ref, e.currentTarget.checked)}
                    data-model-option="{p.id}/{m.id}"
                  />
                  <span class="truncate">{m.name}</span>
                </label>
              {/each}
            </div>
          </div>
        {/each}
        {#if missing.length}
          <div>
            <div class="mb-1 text-xs font-medium text-amber-700 dark:text-amber-300">지금 목록에 없는 모델</div>
            {#each missing as m (m.provider + '/' + m.model)}
              <label class="flex items-center gap-2 text-sm pointer-coarse:min-h-10">
                <input type="checkbox" checked onchange={() => toggleModel(m, false)} />
                <span class="truncate">{m.model} · {m.provider}</span>
              </label>
            {/each}
          </div>
        {/if}
      </div>
      {@render issueList('models.allowed')}
    </fieldset>
    <div class="mt-3 grid gap-3 sm:grid-cols-2">
      <div>
        <label for={uid('models.default')} class="block text-xs font-medium">기본 모델</label>
        <select
          id={uid('models.default')}
          class="mt-1 h-9 w-full rounded-lg border border-input bg-background px-2 text-sm outline-none focus:border-primary"
          value={`${policy.models.default.provider}\u0000${policy.models.default.model}`}
          onchange={(e) => {
            const [provider, model] = e.currentTarget.value.split('\u0000');
            policy.models.default = { provider, model };
          }}
          disabled={policy.models.allowed.length === 0}
          data-field="models.default"
        >
          {#each policy.models.allowed as m (m.provider + '/' + m.model)}
            <option value={`${m.provider}\u0000${m.model}`}>{label(m)}</option>
          {/each}
        </select>
        {@render issueList('models.default')}
      </div>
      <div class="self-end">
        {@render sw({
          label: '게스트가 모델 선택',
          hint: '끄면 기본 모델로만 답합니다',
          checked: policy.models.guest_can_choose,
          data: 'guest_can_choose',
          onchange: (v) => (policy.models.guest_can_choose = v),
        })}
      </div>
    </div>
    {#if geminiAllowed && (policy.features.web_search || policy.features.code_execution)}
      <p class="mt-2 rounded-lg bg-muted px-2.5 py-1.5 text-xs break-keep text-muted-foreground">
        Gemini 모델에서는 게스트에게 웹 검색·코드 실행을 쓸 수 없습니다(사용량을 미리 묶을 수 없음). Gemini를 고르면 해당 버튼이 숨겨집니다.
      </p>
    {/if}
  </section>

  <!-- Features -->
  <section class="rounded-xl border border-border p-4">
    {@render section('기능', '게스트가 실제로 쓸 수 있는 기능은 여기서 켠 기능 중 모델이 지원하고 한도가 남은 것입니다.')}
    <div class="mt-2 divide-y divide-border">
      <div class="pb-2">
        {@render sw({ label: '첨부', checked: policy.features.attachments, data: 'attachments', onchange: (v) => (policy.features.attachments = v) })}
        {#if policy.features.attachments}
          <fieldset class="mt-1 flex flex-wrap gap-x-4 gap-y-1">
            <legend class="sr-only">첨부 형식</legend>
            {#each ATTACHMENT_KINDS as k (k.kind)}
              <label class="flex items-center gap-1.5 text-sm pointer-coarse:min-h-10">
                <input type="checkbox" checked={policy.features.attachment_types.includes(k.kind)} onchange={(e) => toggleKind(k.kind, e.currentTarget.checked)} data-kind={k.kind} />
                {k.label}
              </label>
            {/each}
          </fieldset>
          {@render issueList('features.attachment_types')}
          <div class="mt-2 max-w-60">{@render num(ATTACHMENTS_PER_MESSAGE)}</div>
        {/if}
      </div>
      <div class="py-2">
        {@render sw({
          label: '웹 검색',
          hint: '모델이 게스트의 대화를 검색어에 넣을 수 있습니다',
          checked: policy.features.web_search,
          data: 'web_search',
          onchange: (v) => {
            policy.features.web_search = v;
            if (!v) policy.features.web_fetch = false;
          },
        })}
        {@render sw({
          label: '페이지 읽기',
          hint: '웹 검색이 켜져 있어야 합니다',
          checked: policy.features.web_fetch,
          disabled: !policy.features.web_search,
          data: 'web_fetch',
          onchange: (v) => (policy.features.web_fetch = v),
        })}
        {@render issueList('features.web_fetch')}
        {@render sw({
          label: '코드 실행',
          hint: '프로바이더 샌드박스에서 실행됩니다. 앱은 실행 시간이 아니라 코드 실행 턴 수로만 제한합니다',
          checked: policy.features.code_execution,
          data: 'code_execution',
          onchange: (v) => {
            policy.features.code_execution = v;
            if (!v) policy.features.attachment_types = policy.features.attachment_types.filter((k) => k !== 'office');
          },
        })}
      </div>
      <div class="py-2">
        {@render sw({ label: '생각 표시', checked: policy.features.show_thinking, data: 'show_thinking', onchange: (v) => (policy.features.show_thinking = v) })}
        {@render sw({ label: '빠른 모드 (토큰 크레딧 2배)', checked: !!policy.features.fast, data: 'fast', onchange: (v) => (policy.features.fast = v) })}
        <div class="flex items-center justify-between gap-3 py-1.5">
          <label for={uid('features.max_effort')} class="text-sm">최대 Effort</label>
          <select
            id={uid('features.max_effort')}
            class="h-8 rounded-lg border border-input bg-background px-2 text-sm outline-none focus:border-primary"
            value={policy.features.max_effort}
            onchange={(e) => (policy.features.max_effort = e.currentTarget.value as Effort)}
            data-field="features.max_effort"
          >
            {#each EFFORTS as o (o.value)}<option value={o.value}>{o.label}</option>{/each}
          </select>
        </div>
      </div>
      <div class="pt-2">
        {@render sw({ label: '다시 생성', checked: policy.features.regenerate, data: 'regenerate', onchange: (v) => (policy.features.regenerate = v) })}
        {@render sw({ label: '마지막 메시지 수정', checked: policy.features.edit, data: 'edit', onchange: (v) => (policy.features.edit = v) })}
        {@render sw({
          label: '대화 삭제',
          hint: '삭제된 대화는 소유자도 볼 수 없습니다',
          checked: policy.features.delete_conversations,
          data: 'delete_conversations',
          onchange: (v) => (policy.features.delete_conversations = v),
        })}
      </div>
    </div>
    {@render issueList('features.attachments')}
  </section>

  <!-- Limits -->
  <section class="rounded-xl border border-border p-4">
    {@render section(
      '링크 전체 한도 (필수)',
      '링크를 가진 모든 사람이 함께 쓰는 상한입니다. 쿠키를 지워도 우회할 수 없습니다. 토큰 한도는 사용량 상한이며 금액 상한이 아닙니다. 크레딧 한도는 선택이며, 공유 링크 > 가중치 탭의 가중치로 계산합니다(1 크레딧 ≈ $1 기준의 상대값).',
    )}
    <div class="mt-3 grid gap-3 sm:grid-cols-2">
      {#each LINK_FIELDS as f (f.path)}{@render num(f)}{/each}
    </div>
  </section>

  <section class="rounded-xl border border-border p-4">
    {@render section('세션(사람) 한도', '브라우저 하나의 상한입니다. 제한 없음이면 링크 한도만 적용됩니다.')}
    <div class="mt-3 grid gap-3 sm:grid-cols-2">
      {#each SESSION_FIELDS as f (f.path)}{@render num(f)}{/each}
    </div>
  </section>

  <section class="rounded-xl border border-border p-4">
    {@render section('응답 한도', '응답 하나(턴)에 쓰는 최대치입니다.')}
    <div class="mt-3 grid gap-3 sm:grid-cols-2">
      {#each TURN_FIELDS as f (f.path)}{@render num(f)}{/each}
    </div>
  </section>

  <section class="rounded-xl border border-border p-4">
    {@render section('속도와 동시성', '')}
    <div class="mt-3 grid gap-3 sm:grid-cols-2">
      {#each RATE_FIELDS as f (f.path)}{@render num(f)}{/each}
      {#each CONCURRENCY_FIELDS as f (f.path)}{@render num(f)}{/each}
    </div>
  </section>

  <!-- Prompt and welcome -->
  <section class="rounded-xl border border-border p-4">
    {@render section('시스템 프롬프트', '모든 게스트 대화에 고정으로 적용됩니다. 게스트에게는 보이지 않습니다.')}
    <div class="mt-2 flex items-start gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-200" role="note">
      <TriangleAlert class="mt-0.5 size-3.5 shrink-0" />
      <span>게스트는 프롬프트 인젝션으로 내용을 알아낼 수 있습니다. 비밀번호, 키, 개인 정보 같은 비밀을 넣지 마세요.</span>
    </div>
    <textarea
      id={uid('system_prompt')}
      bind:value={policy.system_prompt}
      rows="5"
      maxlength={SYSTEM_PROMPT_MAX}
      aria-label="시스템 프롬프트"
      placeholder="예: 우리 제품 문서에 관한 질문에만 친절하게 한국어로 답하세요."
      class="mt-2 w-full resize-y rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none focus:border-primary"
      data-field="system_prompt"
    ></textarea>
    {@render issueList('system_prompt')}
  </section>

  <section class="rounded-xl border border-border p-4">
    {@render section('환영 문구', '게스트의 빈 대화 화면에 일반 텍스트로 보입니다.')}
    <textarea
      id={uid('welcome')}
      bind:value={policy.welcome}
      rows="3"
      maxlength={WELCOME_MAX}
      aria-label="환영 문구"
      placeholder="예: 궁금한 점을 물어보세요. 대화는 30일 뒤 삭제됩니다."
      class="mt-2 w-full resize-y rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none focus:border-primary"
      data-field="welcome"
    ></textarea>
    <p class="mt-1 text-right text-xs text-muted-foreground tabular-nums">{policy.welcome.length.toLocaleString('ko-KR')} / {WELCOME_MAX.toLocaleString('ko-KR')}</p>
    {@render issueList('welcome')}
  </section>
</div>
