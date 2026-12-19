import { describe, expect, it } from 'vitest';
import { appliedEffortFor, appliedEffortNote, clampSettings, effortLabel, effortOptions } from './modelOptions';
import type { ModelCaps } from './types';

const caps = (over: Partial<ModelCaps> = {}): ModelCaps => ({
  images: true, pdf: true, gif: false, thinking_display: true, efforts: ['low', 'medium', 'high'],
  web_search: true, web_fetch: true, code_execution: true, ...over,
});

describe('effort control', () => {
  it('offers default plus the supported levels in order', () => {
    expect(effortOptions(['high', 'low'])).toEqual(['', 'low', 'high']);
    expect(effortOptions(['low', 'medium', 'high', 'max'])).toEqual(['', 'low', 'medium', 'high', 'max']);
    expect(effortOptions(undefined)).toEqual(['']);
    expect(effortOptions(['_xhigh', 'turbo'])).toEqual(['']);
  });

  it('labels levels', () => {
    expect(effortLabel('')).toBe('기본');
    expect(effortLabel('medium')).toBe('보통');
    expect(effortLabel('weird')).toBe('weird');
  });

  it('tells when the model applied another level or none', () => {
    expect(appliedEffortNote(undefined, 'high')).toBe('');
    expect(appliedEffortNote('high', 'high')).toBe('');
    expect(appliedEffortNote('high', '')).toBe('');
    expect(appliedEffortNote('high', 'max')).toBe('이 모델에서는 높음으로 적용');
    expect(appliedEffortNote('max', 'high')).toBe('이 모델에서는 최대로 적용');
    expect(appliedEffortNote('medium', 'low')).toBe('이 모델에서는 보통으로 적용');
    expect(appliedEffortNote('', 'low')).toBe('이 모델에서는 적용되지 않음');
  });
});

describe('applied effort scope', () => {
  const m = { provider: 'p', model: 'm', effective_effort: 'high', effective_effort_for: 'max' };
  it('only for the same provider/model and requested effort', () => {
    expect(appliedEffortFor(m, 'p', 'm', 'max')).toBe('high');
    expect(appliedEffortFor(m, 'p', 'other', 'max')).toBeUndefined();
    expect(appliedEffortFor(m, 'q', 'm', 'max')).toBeUndefined();
    expect(appliedEffortFor(m, 'p', 'm', 'low')).toBeUndefined();
    expect(appliedEffortFor(undefined, 'p', 'm', 'max')).toBeUndefined();
  });
});

describe('clampSettings', () => {
  it('drops tools the model (policy-cut caps) does not offer', () => {
    expect(clampSettings({ web_search: true, web_fetch: true, code_execution: true, show_thinking: true }, caps({ web_search: false, code_execution: false }))).toEqual({
      show_thinking: true,
    });
    expect(clampSettings({ web_fetch: true }, caps())).toEqual({}); // fetch without search
    expect(clampSettings({ web_search: true, effort: 'high' }, null)).toEqual({});
  });
  it('lowers an effort above the offered ones', () => {
    expect(clampSettings({ effort: 'max' }, caps())).toEqual({ effort: 'high' });
    expect(clampSettings({ effort: 'medium' }, caps({ efforts: ['low'] }))).toEqual({ effort: 'low' });
    expect(clampSettings({ effort: 'low' }, caps({ efforts: [] }))).toEqual({});
    expect(clampSettings({ effort: 'medium' }, caps())).toEqual({ effort: 'medium' });
  });
  it('drops fast mode unless offered (link policy and model)', () => {
    expect(clampSettings({ fast: true }, caps())).toEqual({});
    expect(clampSettings({ fast: true }, caps({ fast: true }))).toEqual({ fast: true });
  });
});
