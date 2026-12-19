<script lang="ts" module>
  export type EditorTarget =
    | { kind: 'link-create'; templateId?: string }
    | { kind: 'link-policy'; link: import('./types').Link }
    | { kind: 'template-create' }
    | { kind: 'template-edit'; template: import('./types').Template };
</script>

<script lang="ts">
  // The editor page for a policy: creating a link (from the defaults or a
  // template, every field editable, design 2.3), changing a link's policy,
  // and creating/editing templates. Local checks run on every change; the
  // server's /policy/validate (O4) runs debounced and its errors and
  // warnings are shown by field path.
  import ArrowLeft from '@lucide/svelte/icons/arrow-left';
  import TriangleAlert from '@lucide/svelte/icons/triangle-alert';
  import Button from '../components/ui/Button.svelte';
  import PolicyForm from './PolicyForm.svelte';
  import { shareApi, policyIssues } from './api';
  import {
    clonePolicy,
    defaultPolicy,
    EXPIRY_PRESETS,
    expiresAtFor,
    FORM_PATHS,
    koMessage,
    presetOf,
    toLocalInput,
    unplacedIssues,
    validatePolicy,
    type ExpiryPreset,
  } from './policy';
  import { models } from '../state/models.svelte';
  import { ui } from '../state/ui.svelte';
  import { AuthError } from '../api';
  import { errText } from '../errors';
  import type { Link, Policy, PolicyIssue, Template } from './types';
  import { untrack } from 'svelte';

  let {
    target,
    onCancel,
    onLinkCreated,
    onLinkSaved,
    onTemplateSaved,
  }: {
    target: EditorTarget;
    onCancel: () => void;
    onLinkCreated?: (link: Link, sharePath: string | null, warnings: string[]) => void;
    onLinkSaved?: (link: Link) => void;
    onTemplateSaved?: (t: Template) => void;
  } = $props();

  const isLink = $derived(target.kind === 'link-create' || target.kind === 'link-policy');
  const forTarget = $derived<'link' | 'template'>(isLink ? 'link' : 'template');
  const heading = $derived(
    target.kind === 'link-create' ? '새 공유 링크' : target.kind === 'link-policy' ? '링크 정책 수정' : target.kind === 'template-create' ? '새 템플릿' : '템플릿 수정',
  );

  let policy = $state<Policy | null>(null);
  let templates = $state<Template[]>([]);
  let source = $state(''); // '' = defaults, else template id
  let defaults: Policy | null = null;

  // Link fields
  let label = $state('');
  let note = $state('');
  let preset = $state<ExpiryPreset>('none');
  let custom = $state(toLocalInput(null));
  /** App user (link creation, only when the server has the app sign-in). */
  let appLogin = $state(false);
  let appEmail = $state('');
  // Template fields
  let name = $state('');
  let description = $state('');
  let durPreset = $state<ExpiryPreset>('none');
  let durCustomDays = $state(14);

  let saving = $state(false);
  let loadError = $state('');
  let serverIssues = $state<PolicyIssue[]>([]);
  let serverWarnings = $state<string[]>([]);
  let formError = $state('');

  // ---- Initial state ----
  $effect(() => {
    const t = target;
    untrack(() => void init(t));
  });

  async function init(t: EditorTarget) {
    loadError = '';
    if (t.kind === 'link-policy') {
      policy = clonePolicy(t.link.policy);
      return;
    }
    if (t.kind === 'template-edit') {
      policy = clonePolicy(t.template.policy);
      name = t.template.name;
      description = t.template.description;
      durPreset = presetOf(t.template.default_duration_seconds);
      if (durPreset === 'custom' && t.template.default_duration_seconds) durCustomDays = Math.max(1, Math.round(t.template.default_duration_seconds / 86400));
      return;
    }
    // New link or template: the server's defaults (O3), else the local ones.
    await models.load();
    try {
      defaults = (await shareApi.defaults()).policy;
    } catch (e) {
      if (e instanceof AuthError) return;
      defaults = defaultPolicy({ provider: models.defaultProvider, model: models.defaultModel });
    }
    if (t.kind === 'link-create') {
      try {
        templates = (await shareApi.templates()).templates;
      } catch {
        templates = [];
      }
      try {
        appLogin = !!(await shareApi.settings()).app_login;
      } catch {
        appLogin = false;
      }
      source = t.templateId && templates.some((x) => x.id === t.templateId) ? t.templateId : '';
      applySource();
    } else {
      policy = clonePolicy(defaults);
    }
  }

  /** Fills the form from the chosen source (link creation). */
  function applySource() {
    const tpl = templates.find((x) => x.id === source);
    policy = clonePolicy(tpl ? tpl.policy : (defaults ?? defaultPolicy({ provider: models.defaultProvider, model: models.defaultModel })));
    if (tpl) {
      preset = presetOf(tpl.default_duration_seconds);
      if (preset === 'custom' && tpl.default_duration_seconds) custom = toLocalInput(null, tpl.default_duration_seconds * 1000);
      if (!label.trim()) label = tpl.name;
    }
    serverIssues = [];
    serverWarnings = [];
  }

  // ---- Validation ----
  const local = $derived(policy ? validatePolicy(policy, { maxAttachments: models.limits?.max_per_message }) : { errors: [], warnings: [] });
  const issues = $derived.by<PolicyIssue[]>(() => {
    const seen = new Set<string>();
    const out: PolicyIssue[] = [];
    for (const i of [...local.errors, ...serverIssues]) {
      const k = i.path + '\u0000' + i.message;
      if (!seen.has(k)) {
        seen.add(k);
        out.push(i);
      }
    }
    return out;
  });
  const warnings = $derived([...new Set([...local.warnings, ...serverWarnings])]);
  const summary = $derived(unplacedIssues(issues, FORM_PATHS));

  // Debounced server validation (O4) of the current policy.
  $effect(() => {
    if (!policy) return;
    const snapshot = JSON.stringify(policy);
    const target = forTarget;
    if (local.errors.length) {
      serverIssues = [];
      return;
    }
    const ac = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const r = await shareApi.validate(JSON.parse(snapshot) as Policy, target, ac.signal);
        serverIssues = [];
        serverWarnings = (r.warnings ?? []).map(koMessage);
      } catch (e) {
        if (ac.signal.aborted) return;
        const found = policyIssues(e);
        serverIssues = found;
        if (!found.length) serverWarnings = [];
      }
    }, 600);
    return () => {
      clearTimeout(timer);
      ac.abort();
    };
  });

  function templateDuration(): number | null {
    if (durPreset === 'none') return null;
    if (durPreset === 'custom') {
      const d = Math.round(Number(durCustomDays));
      if (!Number.isFinite(d) || d < 1) throw new Error('기본 만료 기간은 1일 이상이어야 합니다');
      return d * 86400;
    }
    return EXPIRY_PRESETS.find((p) => p.value === durPreset)!.seconds;
  }

  async function save(e?: SubmitEvent) {
    e?.preventDefault();
    if (!policy || saving) return;
    formError = '';
    if (local.errors.length) {
      formError = '표시된 항목을 고친 뒤 저장하세요.';
      focusFirstIssue();
      return;
    }
    saving = true;
    try {
      const body = clonePolicy(policy);
      if (target.kind === 'link-create') {
        const expires_at = expiresAtFor(preset, custom);
        const r = await shareApi.createLink({
          label: label.trim(),
          note: note.trim() || undefined,
          template_id: source || null,
          policy: body,
          expires_at,
          app_email: appLogin && appEmail.trim() ? appEmail.trim() : undefined,
        });
        onLinkCreated?.(r.link, r.share_path, [...new Set([...(r.warnings ?? []), ...(r.link.warnings ?? [])].map(koMessage))]);
      } else if (target.kind === 'link-policy') {
        const l = await shareApi.updateLink(target.link.id, { policy: body });
        ui.toast('정책을 저장했습니다');
        onLinkSaved?.(l);
      } else {
        if (!name.trim()) throw new Error('템플릿 이름을 입력하세요');
        const input = { name: name.trim(), description: description.trim(), policy: body, default_duration_seconds: templateDuration() };
        const t = target.kind === 'template-create' ? await shareApi.createTemplate(input) : await shareApi.updateTemplate(target.template.id, input);
        ui.toast('템플릿을 저장했습니다');
        onTemplateSaved?.(t);
      }
    } catch (err) {
      if (err instanceof AuthError) return;
      const found = policyIssues(err);
      if (found.length) {
        serverIssues = found;
        formError = '서버가 정책을 거절했습니다. 표시된 항목을 확인하세요.';
        focusFirstIssue();
      } else {
        formError = errText(err);
      }
    } finally {
      saving = false;
    }
  }

  function focusFirstIssue() {
    queueMicrotask(() => document.querySelector<HTMLElement>('[data-policy-form] [aria-invalid="true"]')?.focus());
  }

  const input = 'h-9 w-full rounded-lg border border-input bg-background px-2.5 text-sm outline-none focus:border-primary pointer-coarse:h-10';
</script>

<!-- Landscape notch: clear of the right inset, and of the left one unless
     the docked sidebar already covers that edge. -->
<form
  class="flex h-full min-w-0 flex-1 flex-col pr-[env(safe-area-inset-right)] pl-[env(safe-area-inset-left)] {ui.sidebarOpen ? 'md:pl-0' : ''}"
  onsubmit={save}
  data-policy-editor={target.kind}
  novalidate
>
  <header class="flex h-14 shrink-0 items-center gap-2 border-b border-border px-3 md:px-4">
    <Button variant="ghost" size="icon-sm" aria-label="뒤로" data-tooltip="취소하고 돌아가기" data-tooltip-side="bottom" onclick={onCancel}>
      <ArrowLeft class="size-4" />
    </Button>
    <h1 class="min-w-0 flex-1 truncate text-sm font-medium">{heading}</h1>
    <Button variant="ghost" size="sm" class="max-sm:hidden" onclick={onCancel}>취소</Button>
    <Button type="submit" size="sm" disabled={saving || !policy} data-save>{target.kind === 'link-create' ? '링크 만들기' : '저장'}</Button>
  </header>

  <div class="min-h-0 flex-1 overflow-y-auto">
    <div class="mx-auto w-full max-w-3xl space-y-4 px-4 py-4 pb-[max(2rem,env(safe-area-inset-bottom))] md:px-6">
      {#if loadError}
        <p class="text-sm text-danger" role="alert">{loadError}</p>
      {/if}

      {#if target.kind === 'link-create'}
        <section class="space-y-3 rounded-xl border border-border p-4">
          <div>
            <label for="pe-source" class="block text-xs font-medium">시작점</label>
            <select
              id="pe-source"
              class="{input} mt-1"
              value={source}
              onchange={(e) => {
                source = e.currentTarget.value;
                applySource();
              }}
              data-source
            >
              <option value="">기본값에서 시작</option>
              {#each templates as t (t.id)}<option value={t.id}>템플릿: {t.name}</option>{/each}
            </select>
            <p class="mt-1 text-xs text-muted-foreground">고른 값으로 아래 양식을 채웁니다. 링크에는 지금 양식의 값이 복사되어 저장되고, 템플릿을 나중에 바꿔도 링크는 그대로입니다.</p>
          </div>
          <div class="grid gap-3 sm:grid-cols-2">
            <div>
              <label for="pe-label" class="block text-xs font-medium">이름</label>
              <input id="pe-label" class="{input} mt-1" bind:value={label} maxlength="200" placeholder="예: 스터디 그룹" data-label />
            </div>
            <div>
              <label for="pe-expiry" class="block text-xs font-medium">만료</label>
              <select id="pe-expiry" class="{input} mt-1" bind:value={preset} data-expiry>
                {#each EXPIRY_PRESETS as p (p.value)}<option value={p.value}>{p.label}</option>{/each}
              </select>
              {#if preset === 'custom'}
                <input type="datetime-local" class="{input} mt-2" bind:value={custom} aria-label="만료 시각" data-expiry-custom />
              {/if}
            </div>
          </div>
          <div>
            <label for="pe-note" class="block text-xs font-medium">메모 (나만 보기)</label>
            <input id="pe-note" class="{input} mt-1" bind:value={note} maxlength="2000" placeholder="누구에게 보냈는지 등" />
          </div>
          {#if appLogin}
            <div>
              <label for="pe-app-email" class="block text-xs font-medium">앱 사용자 Google 계정 (선택)</label>
              <input id="pe-app-email" type="email" class="{input} mt-1" bind:value={appEmail} maxlength="254" autocomplete="off" placeholder="name@example.com" data-app-email />
              <p class="mt-1 text-xs text-muted-foreground">
                입력하면 공유 주소 대신 앱 사용자가 됩니다. 이 사람은 앱에서 이 Google 계정으로 로그인하고, 다시 설치하거나 기기를 바꿔도 같은 대화가 이어집니다.
              </p>
            </div>
          {/if}
        </section>
      {:else if target.kind === 'link-policy'}
        <p class="flex items-start gap-2 rounded-lg bg-muted px-3 py-2 text-xs text-muted-foreground">
          <TriangleAlert class="mt-0.5 size-3.5 shrink-0" />
          사용량은 유지됩니다. 한도를 지금까지 쓴 양보다 낮추면 링크가 바로 소진 상태가 됩니다. 진행 중인 응답은 이전 정책으로 끝납니다.
        </p>
      {:else}
        <section class="space-y-3 rounded-xl border border-border p-4">
          <div class="grid gap-3 sm:grid-cols-2">
            <div>
              <label for="pe-name" class="block text-xs font-medium">템플릿 이름 (필수)</label>
              <input id="pe-name" class="{input} mt-1" bind:value={name} maxlength="200" required data-template-name />
            </div>
            <div>
              <label for="pe-dur" class="block text-xs font-medium">기본 만료 기간</label>
              <select id="pe-dur" class="{input} mt-1" bind:value={durPreset}>
                {#each EXPIRY_PRESETS as p (p.value)}<option value={p.value}>{p.value === 'custom' ? '직접 입력 (일)' : p.label}</option>{/each}
              </select>
              {#if durPreset === 'custom'}
                <input type="number" min="1" step="1" class="{input} mt-2" bind:value={durCustomDays} aria-label="기본 만료 기간 (일)" />
              {/if}
            </div>
          </div>
          <div>
            <label for="pe-desc" class="block text-xs font-medium">설명</label>
            <input id="pe-desc" class="{input} mt-1" bind:value={description} maxlength="2000" />
          </div>
        </section>
      {/if}

      {#if warnings.length}
        <ul class="space-y-1 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-200" data-policy-warnings>
          {#each warnings as w, i (i)}<li>• {w}</li>{/each}
        </ul>
      {/if}
      {#if summary.length}
        <ul class="space-y-1 rounded-lg border border-danger/30 bg-danger/5 px-3 py-2 text-xs text-danger" role="alert">
          {#each summary as s, i (i)}<li>• {s.path ? `${s.path}: ` : ''}{s.message}</li>{/each}
        </ul>
      {/if}

      {#if policy}
        <PolicyForm {policy} {issues} />
      {:else}
        <div class="space-y-3" aria-label="불러오는 중">
          {#each [1, 2, 3] as i (i)}<div class="h-32 animate-pulse rounded-xl bg-accent/60"></div>{/each}
        </div>
      {/if}

      {#if formError}
        <p class="text-sm text-danger" role="alert" data-form-error>{formError}</p>
      {/if}
      <div class="flex justify-end gap-2">
        <Button variant="ghost" onclick={onCancel}>취소</Button>
        <Button type="submit" disabled={saving || !policy}>{target.kind === 'link-create' ? '링크 만들기' : '저장'}</Button>
      </div>
    </div>
  </div>
</form>
