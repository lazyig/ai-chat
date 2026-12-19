<script lang="ts">
  // Model options next to the model selector: effort (a small dropdown
  // showing the current level), thinking display and fast mode (icon
  // toggles). Each shows only when the selected model supports it; the effort the model
  // actually applied (SSE notice tools_effective) is told when it differs.
  // Labels collapse to icons on narrow screens.
  import Gauge from '@lucide/svelte/icons/gauge';
  import Brain from '@lucide/svelte/icons/brain';
  import Zap from '@lucide/svelte/icons/zap';
  import Menu, { type MenuItem } from './ui/Menu.svelte';
  import { chat } from '../state/chat.svelte';
  import { models } from '../state/models.svelte';
  import type { Effort } from '../types';
  import { appliedEffortFor, appliedEffortNote, effortLabel as label, effortOptions } from '../modelOptions';

  let { disabled = false }: { disabled?: boolean } = $props();
  let open = $state(false);

  const caps = $derived(models.caps(chat.selected.provider, chat.selected.model));
  // An existing conversation is still loading: its settings are not known
  // (chat.settings is empty), so the controls are disabled placeholders
  // instead of showing the defaults and then flipping.
  const pending = $derived(!chat.current.ready);
  const pulse = $derived(pending && chat.current.loading ? 'animate-pulse motion-reduce:animate-none' : '');
  const settings = $derived(chat.settings);
  const effort = $derived<Effort>(settings.effort ?? '');
  const showThinking = $derived(!pending && !!settings.show_thinking);
  const efforts = $derived(caps?.efforts ?? []);
  const thinkingOK = $derived(!!caps?.thinking_display);
  const fast = $derived(!pending && !!settings.fast);
  const fastOK = $derived(!!caps?.fast);

  const options = $derived(effortOptions(efforts));

  /** What the latest answer of this model reported for this effort (undefined: nothing; '' = not applied). */
  const applied = $derived.by<string | undefined>(() => {
    const msgs = chat.current.messages;
    for (let i = msgs.length - 1; i >= 0; i--) {
      if (msgs[i].role === 'assistant') return appliedEffortFor(msgs[i], chat.selected.provider, chat.selected.model, effort);
    }
    return undefined;
  });
  const appliedNote = $derived(appliedEffortNote(applied, effort));

  const items = $derived.by<MenuItem[]>(() => {
    const out: MenuItem[] = [{ header: 'Effort (생각·응답의 깊이)' }];
    for (const v of options) {
      out.push({ label: v === '' ? '기본 (모델 기본값)' : label(v), checked: effort === v, onSelect: () => chat.setSettings({ effort: v }) });
    }
    if (appliedNote) out.push({ separator: true }, { header: appliedNote });
    return out;
  });

  const btn =
    'relative inline-flex h-8 shrink-0 items-center gap-1 rounded-lg px-2 text-sm text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-50 pointer-coarse:after:absolute pointer-coarse:after:inset-x-0 pointer-coarse:after:-inset-y-1';
</script>

{#if efforts.length}
  <Menu {items} bind:open label="Effort" side="top" align="end">
    {#snippet trigger({ open, toggle, id })}
      <button
        type="button"
        class="{btn} max-sm:px-1.5 {effort !== '' && !pending ? 'text-foreground' : ''} {pulse}"
        aria-label={pending ? 'Effort (불러오는 중)' : `Effort: ${label(effort)}${appliedNote ? ` (${appliedNote})` : ''}`}
        data-tooltip={pending ? '생각·응답의 깊이 (Effort)' : `생각·응답의 깊이 (Effort): ${label(effort)}${appliedNote ? `\n${appliedNote}` : ''}`}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={id}
        data-effort-button
        data-effort-current={pending ? undefined : effort || 'default'}
        disabled={disabled || pending}
        onclick={toggle}
      >
        <Gauge class="size-4 shrink-0" />
        <!-- While loading: reserves the label's width without naming a level. -->
        <span class="whitespace-nowrap max-sm:hidden @max-md:hidden {pending ? 'invisible' : ''}" data-effort-label>{label(pending ? '' : effort)}</span>
        {#if appliedNote && !pending}<span class="size-1.5 rounded-full bg-amber-500" data-effort-applied aria-hidden="true"></span>{/if}
      </button>
    {/snippet}
  </Menu>
{/if}
{#if thinkingOK}
  <button
    type="button"
    class="{btn} w-8 justify-center px-0 {showThinking ? 'bg-accent text-primary' : ''} {pulse}"
    aria-label="생각 표시"
    aria-pressed={pending ? undefined : showThinking}
    data-tooltip={pending ? '생각 표시' : showThinking ? '생각 표시 켜짐\n모델이 생각한 과정의 요약을 보여 줍니다' : '생각 표시 꺼짐\n누르면 생각 과정의 요약을 보여 줍니다'}
    data-thinking-toggle
    disabled={disabled || pending}
    onclick={() => chat.setSettings({ show_thinking: !showThinking })}
  >
    <Brain class="size-4" />
  </button>
{/if}
{#if fastOK}
  <button
    type="button"
    class="{btn} w-8 justify-center px-0 {fast ? 'bg-accent text-primary' : ''} {pulse}"
    aria-label="빠른 모드"
    aria-pressed={pending ? undefined : fast}
    data-tooltip={pending ? '빠른 모드' : fast ? '빠른 모드 켜짐\n더 빠르게 응답합니다 (요금이 더 높습니다)' : '빠른 모드 꺼짐\n누르면 더 빠르게 응답합니다 (요금이 더 높습니다)'}
    data-fast-toggle
    disabled={disabled || pending}
    onclick={() => chat.setSettings({ fast: !fast })}
  >
    <Zap class="size-4" />
  </button>
{/if}
