// Model options: the effort control next to the model selector, and the
// settings a model's caps allow (pure helpers, tested).
import type { ConversationSettings, Effort, Message, ModelCaps } from './types';

export const EFFORT_LABELS: Record<Effort, string> = { '': '기본', low: '낮음', medium: '보통', high: '높음', max: '최대' };

export const effortLabel = (v: string) => EFFORT_LABELS[v as Effort] ?? v;

/** The choices for a model: default plus the levels it supports, lowest first. */
export function effortOptions(supported: readonly string[] | undefined): Effort[] {
  return ['', ...(['low', 'medium', 'high', 'max'] as const).filter((e) => supported?.includes(e))];
}

/**
 * The note when the model applied another effort than chosen (SSE notice
 * tools_effective on the latest answer): '' when there is nothing to say.
 */
export function appliedEffortNote(applied: string | undefined, chosen: Effort): string {
  if (applied === undefined || chosen === '' || applied === chosen) return '';
  return applied === '' ? '이 모델에서는 적용되지 않음' : `이 모델에서는 ${withRo(effortLabel(applied))} 적용`;
}

/** Appends the particle 으로/로 (로 after a vowel or ㄹ final). */
function withRo(word: string): string {
  const c = word.charCodeAt(word.length - 1) - 0xac00;
  if (c < 0 || c > 11171) return word + '(으)로';
  const final = c % 28;
  return word + (final === 0 || final === 8 ? '로' : '으로');
}

/**
 * What the latest answer reported for the current choice: the reported
 * value only if that answer came from the selected provider/model and was
 * asked for the same effort (else undefined: nothing to tell).
 */
export function appliedEffortFor(
  m: Pick<Message, 'provider' | 'model' | 'effective_effort' | 'effective_effort_for'> | undefined,
  provider: string,
  model: string,
  chosen: Effort,
): string | undefined {
  if (!m || m.provider !== provider || m.model !== model || m.effective_effort_for !== chosen) return undefined;
  return m.effective_effort;
}

const EFFORT_ORDER: Effort[] = ['', 'low', 'medium', 'high', 'max'];

/**
 * Guest turns: drop settings the model (whose caps the server already cut
 * by the policy) does not offer, so a turn never asks for more than the
 * policy allows (400 forbidden_by_policy). Effort beyond the offered ones
 * falls back to the highest offered at or below it, else the model default.
 */
export function clampSettings(s: ConversationSettings, caps: ModelCaps | null): ConversationSettings {
  const out: ConversationSettings = { ...s };
  if (!caps?.web_search) delete out.web_search;
  if (!caps?.web_fetch || !out.web_search) delete out.web_fetch;
  if (!caps?.code_execution) delete out.code_execution;
  if (!caps?.thinking_display) delete out.show_thinking;
  if (!caps?.fast) delete out.fast;
  delete out.connectors; // the owner's only
  if (out.effort) {
    const offered = caps?.efforts ?? [];
    if (!offered.includes(out.effort)) {
      const want = EFFORT_ORDER.indexOf(out.effort);
      const below = offered.filter((e) => EFFORT_ORDER.indexOf(e as Effort) >= 0 && EFFORT_ORDER.indexOf(e as Effort) < want);
      const best = below.sort((a, b) => EFFORT_ORDER.indexOf(b as Effort) - EFFORT_ORDER.indexOf(a as Effort))[0];
      if (best) out.effort = best as Effort;
      else delete out.effort;
    }
  }
  return out;
}

/**
 * `s` without an effort or thinking display the model does not offer (an
 * unsupported effort becomes the model's default). Unknown caps (the list
 * is not loaded): unchanged. The tool defaults are not touched.
 */
export function offeredOptions(s: ConversationSettings, caps: ModelCaps | null): ConversationSettings {
  if (!caps) return s;
  const dropEffort = !!s.effort && !caps.efforts?.includes(s.effort);
  const dropThinking = !!s.show_thinking && !caps.thinking_display;
  if (!dropEffort && !dropThinking) return s;
  const out = { ...s };
  if (dropEffort) delete out.effort;
  if (dropThinking) delete out.show_thinking;
  return out;
}
