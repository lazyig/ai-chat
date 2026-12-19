<script lang="ts">
  // The owner's credit weight table (design 2.6, O24–O26): model family
  // patterns (first match wins; reorder, add, remove), tool weights, a live
  // preview of which entry each available model uses, inline validation,
  // save and reset to the built-in defaults.
  import ArrowUp from '@lucide/svelte/icons/arrow-up';
  import ArrowDown from '@lucide/svelte/icons/arrow-down';
  import Trash from '@lucide/svelte/icons/trash';
  import Plus from '@lucide/svelte/icons/plus';
  import TriangleAlert from '@lucide/svelte/icons/triangle-alert';
  import Button from '../components/ui/Button.svelte';
  import Dialog from '../components/ui/Dialog.svelte';
  import { shareApi, policyIssues } from './api';
  import { CREDIT_TOOLTIP, MAX_WEIGHT_ENTRIES, cloneWeights, fallbackWeights, formatCredits, koWeightMessage, matchIndex, validateWeights } from './credits';
  import { issuesAt } from './policy';
  import { relative } from './format';
  import { models } from '../state/models.svelte';
  import { ui } from '../state/ui.svelte';
  import { AuthError } from '../api';
  import { errText } from '../errors';
  import type { ModelWeight, PolicyIssue, WeightTable, WeightsView } from './types';

  let view = $state<WeightsView | null>(null);
  let table = $state<WeightTable | null>(null);
  let loadError = $state('');
  let serverIssues = $state<PolicyIssue[]>([]);
  let saving = $state(false);
  let resetOpen = $state(false);
  /** Shown after a first edit (no red fields on load). */
  let touched = $state(false);

  async function load() {
    try {
      setView(await shareApi.weights());
      loadError = '';
    } catch (e) {
      if (!(e instanceof AuthError)) loadError = errText(e);
    }
  }
  void load();

  function setView(v: WeightsView) {
    view = v;
    table = cloneWeights(v.weights);
    serverIssues = [];
    touched = false;
  }

  const localIssues = $derived(table ? validateWeights(table) : []);
  const issues = $derived([...(touched ? localIssues : []), ...serverIssues]);
  const dirty = $derived(!!table && !!view && JSON.stringify(table) !== JSON.stringify(view.weights));

  /** Every live model with the entry it matches (preview of the current edits). */
  const preview = $derived(
    table
      ? models.providers.flatMap((p) =>
          p.models.map((m) => {
            const ref = { provider: p.id, model: m.id };
            return { ref, name: m.name, index: matchIndex(table!.models, ref) };
          }),
        )
      : [],
  );
  const fallback = $derived(table ? fallbackWeights(table.models) : { input_per_mtok: 0, output_per_mtok: 0 });
  const unmatched = $derived(preview.filter((p) => p.index < 0));

  function edited() {
    touched = true;
    serverIssues = [];
  }

  function move(i: number, d: -1 | 1) {
    if (!table) return;
    const j = i + d;
    if (j < 0 || j >= table.models.length) return;
    const ms = [...table.models];
    [ms[i], ms[j]] = [ms[j], ms[i]];
    table.models = ms;
    edited();
  }

  function remove(i: number) {
    if (!table) return;
    table.models = table.models.filter((_, k) => k !== i);
    edited();
  }

  function add() {
    if (!table || table.models.length >= MAX_WEIGHT_ENTRIES) return;
    table.models = [...table.models, { pattern: '', label: '', input_per_mtok: 0, output_per_mtok: 0, approximate: false }];
    edited();
  }

  function num(raw: string): number {
    return raw.trim() === '' ? NaN : Number(raw);
  }

  function setWeight(m: ModelWeight, key: 'input_per_mtok' | 'output_per_mtok', raw: string) {
    m[key] = num(raw);
    m.approximate = false; // adjusted by the owner
    edited();
  }

  async function save() {
    if (!table) return;
    touched = true;
    if (localIssues.length) return;
    saving = true;
    try {
      setView(await shareApi.saveWeights(table));
      ui.toast('가중치를 저장했습니다');
    } catch (e) {
      if (e instanceof AuthError) return;
      const is = policyIssues(e, 'invalid_weights');
      if (is.length) serverIssues = is.map((x) => ({ ...x, message: koWeightMessage(x.message) }));
      else ui.showError('가중치 저장 실패: ' + errText(e));
    } finally {
      saving = false;
    }
  }

  async function reset() {
    resetOpen = false;
    try {
      setView(await shareApi.resetWeights());
      ui.toast('기본 가중치로 되돌렸습니다');
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError('기본값으로 되돌리기 실패: ' + errText(e));
    }
  }

  const val = (n: number) => (Number.isFinite(n) ? String(n) : '');
  const inputCls = (bad: boolean) =>
    `h-8 w-full min-w-0 rounded-md border bg-background px-2 text-sm outline-none focus:border-primary ${bad ? 'border-danger' : 'border-input'}`;
</script>

{#snippet errs(path: string)}
  {#each issuesAt(issues, path) as is, i (i)}<p class="mt-0.5 text-xs text-danger">{is.message}</p>{/each}
{/snippet}

<div class="mt-3 space-y-4" data-weights-editor>
  <div class="rounded-xl border border-border p-4 text-sm">
    <h2 class="font-semibold">
      크레딧 가중치
      <span class="ml-1 cursor-help text-xs font-normal text-muted-foreground underline decoration-dotted" data-tooltip={CREDIT_TOOLTIP}>1 크레딧 ≈ $1 기준의 상대값</span>
    </h2>
    <p class="mt-1 text-xs text-muted-foreground">
      링크 정책의 크레딧 한도는 입력·출력 토큰 수와 도구 사용 수에 아래 가중치를 곱해 계산합니다. 모델은 위에서부터 처음 맞는 패턴(<code>provider:model</code>, <code>*</code>·<code>?</code> 사용)의 가중치를 씁니다.
      맞는 패턴이 없으면 표에서 가장 큰 가중치로 계산합니다(보수적). 가중치를 바꿔도 이미 기록된 턴의 크레딧은 바뀌지 않습니다.
    </p>
    {#if view}
      <p class="mt-2 text-xs text-muted-foreground" data-weights-status>
        {view.is_default ? '기본값 사용 중' : `사용자 설정 v${view.version}`}{view.is_default ? '' : ` · 수정 ${relative(view.updated_at)}`}
      </p>
    {/if}
  </div>

  {#if loadError}
    <p class="text-sm text-danger">{loadError} <button type="button" class="ml-1 underline" onclick={() => load()}>다시 시도</button></p>
  {:else if !table}
    <div class="h-40 animate-pulse rounded-xl bg-accent/60" aria-label="불러오는 중"></div>
  {:else}
    <section class="rounded-xl border border-border p-4">
      <div class="flex items-center gap-2">
        <h3 class="flex-1 text-sm font-semibold">모델 가중치 <span class="text-xs font-normal text-muted-foreground">(크레딧 / 100만 토큰)</span></h3>
        <Button variant="ghost" size="sm" onclick={add} disabled={table.models.length >= MAX_WEIGHT_ENTRIES} data-add-weight><Plus class="size-4" />항목 추가</Button>
      </div>
      {@render errs('models')}
      <!-- relative: the containing block of the sr-only header label (else it
           sits outside the scroller and widens the whole page). -->
      <div class="relative mt-2 overflow-x-auto">
        <table class="w-full min-w-[40rem] text-left text-sm" data-weights-table>
          <thead class="text-xs text-muted-foreground">
            <tr>
              <th class="w-8 py-1 pr-2 font-medium">#</th>
              <th class="py-1 pr-2 font-medium">패턴</th>
              <th class="py-1 pr-2 font-medium">이름</th>
              <th class="w-24 py-1 pr-2 font-medium">입력</th>
              <th class="w-24 py-1 pr-2 font-medium">출력</th>
              <th class="w-28 py-1 font-medium"><span class="sr-only">순서·삭제</span></th>
            </tr>
          </thead>
          <tbody>
            {#each table.models as m, i (i)}
              {@const p = `models.${i}`}
              <tr class="align-top" data-weight-row={i}>
                <td class="py-1.5 pr-2 text-xs text-muted-foreground tabular-nums">{i + 1}</td>
                <td class="py-1.5 pr-2">
                  <input
                    class={inputCls(issuesAt(issues, p + '.pattern').length > 0)}
                    value={m.pattern}
                    placeholder="anthropic:claude-opus-*"
                    aria-label="{i + 1}번 패턴"
                    oninput={(e) => {
                      m.pattern = e.currentTarget.value;
                      edited();
                    }}
                    data-weight-pattern={i}
                  />
                  {@render errs(p + '.pattern')}
                </td>
                <td class="py-1.5 pr-2">
                  <div class="flex items-center gap-1">
                    <input
                      class={inputCls(issuesAt(issues, p + '.label').length > 0)}
                      value={m.label}
                      aria-label="{i + 1}번 이름"
                      oninput={(e) => {
                        m.label = e.currentTarget.value;
                        edited();
                      }}
                    />
                    {#if m.approximate}
                      <span class="shrink-0 rounded-full bg-amber-500/15 px-1.5 py-0.5 text-[11px] text-amber-700 dark:text-amber-300" data-tooltip="대략적인 초기값입니다. 실제 가격에 맞게 조정하세요" data-approximate={i}
                        >대략값 · 조정 필요</span
                      >
                    {/if}
                  </div>
                  {@render errs(p + '.label')}
                </td>
                <td class="py-1.5 pr-2">
                  <input
                    type="number"
                    step="any"
                    min="0"
                    inputmode="decimal"
                    class="{inputCls(issuesAt(issues, p + '.input_per_mtok').length > 0)} tabular-nums"
                    value={val(m.input_per_mtok)}
                    aria-label="{i + 1}번 입력 가중치"
                    oninput={(e) => setWeight(m, 'input_per_mtok', e.currentTarget.value)}
                    data-weight-input={i}
                  />
                  {@render errs(p + '.input_per_mtok')}
                </td>
                <td class="py-1.5 pr-2">
                  <input
                    type="number"
                    step="any"
                    min="0"
                    inputmode="decimal"
                    class="{inputCls(issuesAt(issues, p + '.output_per_mtok').length > 0)} tabular-nums"
                    value={val(m.output_per_mtok)}
                    aria-label="{i + 1}번 출력 가중치"
                    oninput={(e) => setWeight(m, 'output_per_mtok', e.currentTarget.value)}
                    data-weight-output={i}
                  />
                  {@render errs(p + '.output_per_mtok')}
                </td>
                <td class="py-1.5 whitespace-nowrap">
                  <Button variant="ghost" size="icon-sm" aria-label="{i + 1}번 위로" data-tooltip="위로" disabled={i === 0} onclick={() => move(i, -1)} data-move-up={i}><ArrowUp class="size-4" /></Button>
                  <Button variant="ghost" size="icon-sm" aria-label="{i + 1}번 아래로" data-tooltip="아래로" disabled={i === table.models.length - 1} onclick={() => move(i, 1)} data-move-down={i}
                    ><ArrowDown class="size-4" /></Button
                  >
                  <Button variant="ghost" size="icon-sm" aria-label="{i + 1}번 삭제" data-tooltip="삭제" onclick={() => remove(i)} data-remove-weight={i}><Trash class="size-4" /></Button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </section>

    <section class="rounded-xl border border-border p-4">
      <h3 class="text-sm font-semibold">도구 가중치 <span class="text-xs font-normal text-muted-foreground">(크레딧 / 1회)</span></h3>
      <p class="mt-0.5 text-xs text-muted-foreground">페이지 읽기 내용은 입력 토큰으로도 청구됩니다. 코드 실행은 코드 실행을 선언한 응답(턴)마다 셉니다.</p>
      <div class="mt-3 grid gap-3 sm:grid-cols-3">
        {#each [{ key: 'web_search', label: '웹 검색' }, { key: 'web_fetch', label: '페이지 읽기' }, { key: 'code_exec_turn', label: '코드 실행 턴' }] as f (f.key)}
          {@const k = f.key as 'web_search' | 'web_fetch' | 'code_exec_turn'}
          <div>
            <label class="block text-xs font-medium" for="tw-{k}">{f.label}</label>
            <input
              id="tw-{k}"
              type="number"
              step="any"
              min="0"
              inputmode="decimal"
              class="mt-1 {inputCls(issuesAt(issues, 'tools.' + k).length > 0)} tabular-nums"
              value={val(table.tools[k])}
              oninput={(e) => {
                table!.tools[k] = num(e.currentTarget.value);
                edited();
              }}
              data-tool-weight={k}
            />
            {@render errs('tools.' + k)}
          </div>
        {/each}
      </div>
    </section>

    <section class="rounded-xl border border-border p-4" data-weights-preview>
      <h3 class="text-sm font-semibold">지금 쓸 수 있는 모델</h3>
      {#if unmatched.length}
        <div class="mt-2 flex items-start gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-200" role="note" data-unmatched-warning>
          <TriangleAlert class="mt-0.5 size-3.5 shrink-0" />
          <span>
            맞는 패턴이 없는 모델 {unmatched.length}개는 가장 큰 가중치(입력 {formatCredits(fallback.input_per_mtok)} / 출력 {formatCredits(fallback.output_per_mtok)} 크레딧)로 계산합니다:
            {unmatched.map((u) => u.name || u.ref.model).join(', ')}
          </span>
        </div>
      {/if}
      {#if preview.length === 0}
        <p class="mt-2 text-xs text-muted-foreground">모델 목록이 없습니다.</p>
      {:else}
        <ul class="mt-2 grid gap-x-4 gap-y-1 text-xs sm:grid-cols-2">
          {#each preview as p (p.ref.provider + '/' + p.ref.model)}
            {@const w = p.index >= 0 ? table.models[p.index] : null}
            <li class="flex min-w-0 justify-between gap-2" data-preview-model="{p.ref.provider}/{p.ref.model}" data-preview-index={p.index}>
              <span class="truncate">{p.name || p.ref.model} <span class="text-muted-foreground">· {p.ref.provider}</span></span>
              <span class="shrink-0 tabular-nums {w ? 'text-muted-foreground' : 'text-amber-600 dark:text-amber-400'}">
                {#if w}{p.index + 1}번 · {formatCredits(w.input_per_mtok)} / {formatCredits(w.output_per_mtok)}{:else}맞는 항목 없음{/if}
              </span>
            </li>
          {/each}
        </ul>
      {/if}
    </section>

    <div class="flex flex-wrap items-center gap-2 pb-4">
      <Button onclick={save} disabled={saving || !dirty} data-save-weights>{saving ? '저장 중…' : '저장'}</Button>
      <Button variant="ghost" onclick={() => view && setView(view)} disabled={!dirty}>변경 취소</Button>
      <div class="flex-1"></div>
      <Button variant="ghost" onclick={() => (resetOpen = true)} disabled={!!view?.is_default && !dirty} data-reset-weights>기본값으로 재설정</Button>
    </div>
  {/if}
</div>

<Dialog bind:open={resetOpen} title="기본 가중치로 되돌릴까요?" description="저장한 가중치를 지우고 내장 기본값을 씁니다. 이미 기록된 턴의 크레딧은 바뀌지 않습니다." initialFocus="[data-cancel]">
  {#snippet children()}{/snippet}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (resetOpen = false)}>취소</Button>
    <Button variant="destructive" onclick={reset} data-confirm-reset>되돌리기</Button>
  {/snippet}
</Dialog>
