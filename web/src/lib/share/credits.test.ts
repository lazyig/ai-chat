// Credits helpers (design 2.6): glob matching like the server, first match
// wins, the conservative fallback, local weight checks, display.
import { describe, expect, it } from 'vitest';
import { fallbackWeights, formatCredits, glob, koWeightMessage, matchIndex, sixDecimals, validateWeights } from './credits';
import { metricValue } from './quota';
import { koMessage, validatePolicy, defaultPolicy } from './policy';
import type { ModelWeight, WeightTable } from './types';

const w = (pattern: string, i = 1, o = 5, approximate = false): ModelWeight => ({ pattern, label: '', input_per_mtok: i, output_per_mtok: o, approximate });

describe('glob and matching', () => {
  it('matches like the server', () => {
    expect(glob('anthropic:claude-opus-*', 'anthropic:claude-opus-5-5')).toBe(true);
    expect(glob('anthropic:claude-opus-*', 'anthropic:claude-sonnet-5')).toBe(false);
    expect(glob('Google-*:gemini-*flash*', 'google-aistudio:gemini-3.8-flash')).toBe(true);
    expect(glob('a?c', 'abc')).toBe(true);
    expect(glob('a?c', 'ac')).toBe(false);
    expect(glob('a*b*c', 'axxbyy')).toBe(false);
    expect(glob('openai-compat-*:*', 'openai-compat-local:qwen/qwen3')).toBe(true);
  });

  it('takes the first match; order matters', () => {
    const ms = [w('anthropic:claude-opus-5-5*', 4, 20), w('anthropic:claude-opus-*', 5, 25)];
    expect(matchIndex(ms, { provider: 'anthropic', model: 'claude-opus-5-5' })).toBe(0);
    expect(matchIndex(ms, { provider: 'anthropic', model: 'claude-opus-4-7' })).toBe(1);
    expect(matchIndex([...ms].reverse(), { provider: 'anthropic', model: 'claude-opus-5-5' })).toBe(0);
    expect(matchIndex(ms, { provider: 'mock', model: 'x' })).toBe(-1);
  });

  it('falls back to the largest weights', () => {
    expect(fallbackWeights([w('a:*', 1, 50), w('b:*', 10, 5)])).toEqual({ input_per_mtok: 10, output_per_mtok: 50 });
  });
});

describe('validateWeights', () => {
  const table = (models: ModelWeight[], tools = { web_search: 0.01, web_fetch: 0, code_exec_turn: 0.05 }): WeightTable => ({ models, tools });
  it('accepts a good table', () => {
    expect(validateWeights(table([w('anthropic:claude-haiku-5*', 0.1, 0.5)]))).toEqual([]);
  });
  it('reports each problem at its path', () => {
    const is = validateWeights(table([w('nocolon'), w('a:b'), w('A:B'), w('x:y', -1, NaN), w('x:z c')], { web_search: 0.0000001, web_fetch: 0, code_exec_turn: 5000 }));
    const at = (p: string) => is.filter((i) => i.path === p).map((i) => i.message);
    expect(at('models.0.pattern')[0]).toContain('provider:model');
    expect(at('models.2.pattern')[0]).toContain('2번 항목과 같은 패턴');
    expect(at('models.3.input_per_mtok')[0]).toContain('사이여야');
    expect(at('models.3.output_per_mtok')[0]).toBe('숫자를 입력하세요');
    expect(at('models.4.pattern')[0]).toContain('만 쓸 수 있습니다');
    expect(at('tools.web_search')[0]).toContain('6자리');
    expect(at('tools.code_exec_turn')[0]).toContain('사이여야');
    expect(validateWeights(table([]))[0].path).toBe('models');
  });
  it('translates server messages', () => {
    expect(koWeightMessage('duplicate of models[0]')).toBe('1번 항목과 같은 패턴입니다');
    expect(koWeightMessage('model mock/m2 matches no credit weight; the highest weight is used (10 / 50 credits per 1M input/output tokens)')).toContain('가장 큰 가중치');
  });
});

describe('six-decimal precision', () => {
  it('is decided from the decimal representation', () => {
    for (const v of [16701.678101, 0.000001, 1e-6, 999999.999999, 0.1, 12, 1e21, 0.05]) expect(sixDecimals(v), String(v)).toBe(true);
    for (const v of [0.0000001, 1e-7, 1.2345678, NaN, Infinity]) expect(sixDecimals(v), String(v)).toBe(false);
    const p = defaultPolicy({ provider: 'anthropic', model: 'haiku' });
    p.limits.link.credits = 16701.678101;
    expect(validatePolicy(p).errors).toEqual([]);
    expect(validateWeights({ models: [w('a:b', 1670.678101, 1)], tools: { web_search: 0, web_fetch: 0, code_exec_turn: 0 } })).toEqual([]);
  });
});

describe('credits display', () => {
  it('formats decimal credits', () => {
    expect(formatCredits(0)).toBe('0');
    expect(formatCredits(0.05)).toBe('0.05');
    expect(formatCredits(0.012345)).toBe('0.0123');
    expect(formatCredits(12.345)).toBe('12.35');
    expect(formatCredits(0.00001)).toBe('<0.0001');
    expect(formatCredits(1234)).toBe('1,234');
    expect(metricValue('credits', { used: 0.0123, limit: 0.05 })).toBe('0.0123 / 0.05');
    expect(metricValue('credits', { used: 0.5, limit: null })).toBe('0.5 / 제한 없음');
  });
  it('policy credits fields: decimals allowed, nullable, range-checked', () => {
    const p = defaultPolicy({ provider: 'anthropic', model: 'haiku' });
    p.limits.link.credits = 0.05;
    p.limits.session.credits = 0.0125;
    p.limits.turn.max_credits = 0.01;
    expect(validatePolicy(p).errors).toEqual([]);
    p.limits.link.credits = 0.0000001;
    p.limits.turn.max_credits = 20000;
    const paths = validatePolicy(p).errors.map((e) => e.path);
    expect(paths).toContain('limits.link.credits');
    expect(paths).toContain('limits.turn.max_credits');
    p.limits.link.credits = 1;
    p.limits.turn.max_credits = null;
    p.limits.session.credits = 2;
    expect(validatePolicy(p).warnings.some((x) => x.includes('세션 크레딧 한도'))).toBe(true);
  });
  it('translates the credit warnings of /policy/validate', () => {
    expect(koMessage('model mock/m2 matches no credit weight; the highest weight is used (10 / 50 credits per 1M input/output tokens)')).toBe(
      'm2: 크레딧 가중치 표에 맞는 항목이 없어 가장 큰 가중치(입력 10 / 출력 50 크레딧, 100만 토큰당)로 계산합니다',
    );
    expect(koMessage('limits.session.credits (3) is above the link limit (2.5); the link limit applies')).toBe('세션 크레딧 한도(3)가 링크 한도(2.5)보다 큽니다');
    expect(koMessage('must be between 0.000001 and 1000000')).toBe('0.000001–1,000,000 사이여야 합니다');
    expect(koMessage('model openai-compat-x/llama cannot count input exactly; with a credit limit and a positive input weight guests cannot use it')).toContain('llama: 입력을 정확히 셀 수 없어');
  });
});
