import { describe, expect, it } from 'vitest';
import { bytes, compact, exhaustedText, level, maxRatio, metricValue, minRemaining, remaining, timeLeft, usedRatio } from './quota';
import type { Quota } from './types';

const q = (over: Partial<Quota> = {}): Quota => ({
  session: { turns: { used: 30, limit: 40 }, output_tokens: { used: 10_000, limit: 60_000 }, conversations: { used: 1, limit: null } },
  link: { turns: { used: 100, limit: 200 }, output_tokens: { used: 270_000, limit: 300_000 } },
  expires_at: null,
  exhausted: null,
  ...over,
});

describe('quota helpers', () => {
  it('remaining and ratios', () => {
    expect(remaining({ used: 3, limit: 10 })).toBe(7);
    expect(remaining({ used: 12, limit: 10 })).toBe(0);
    expect(remaining({ used: 3, limit: null })).toBeNull();
    expect(usedRatio({ used: 5, limit: 10 })).toBe(0.5);
    expect(usedRatio({ used: 0, limit: 0 })).toBe(1);
    expect(usedRatio(undefined)).toBeNull();
  });
  it('takes the binding scope', () => {
    expect(minRemaining(q(), 'turns')).toBe(10); // session 10 < link 100
    expect(maxRatio(q(), 'output_tokens')).toBeCloseTo(0.9); // link 90% > session 17%
    expect(minRemaining(q(), 'conversations')).toBeNull();
  });
  it('levels: warn over 80%, danger when exhausted', () => {
    expect(level(0.5)).toBe('ok');
    expect(level(0.8)).toBe('ok');
    expect(level(0.81)).toBe('warn');
    expect(level(1)).toBe('danger');
    expect(level(0.1, true)).toBe('danger');
    expect(level(null)).toBe('ok');
  });
  it('exhausted reason text', () => {
    expect(exhaustedText(q())).toBe('');
    expect(exhaustedText(q({ exhausted: { scope: 'link', metric: 'turns' } }))).toBe('이 링크의 대화 턴 한도를 모두 사용했습니다. 더 이상 메시지를 보낼 수 없습니다.');
    expect(exhaustedText(q({ exhausted: { scope: 'session', metric: 'output_tokens' } }))).toContain('내 세션의 출력 토큰');
  });
  it('time left', () => {
    const now = Date.parse('2026-10-26T00:00:00Z');
    expect(timeLeft(null, now)).toBeNull();
    expect(timeLeft('2026-10-25T00:00:00Z', now)).toBe('');
    expect(timeLeft('2026-10-26T00:00:30Z', now)).toBe('1분 미만');
    expect(timeLeft('2026-10-26T00:45:00Z', now)).toBe('45분');
    expect(timeLeft('2026-10-27T05:00:00Z', now)).toBe('29시간');
    expect(timeLeft('2026-11-02T00:00:00Z', now)).toBe('7일');
  });
  it('formats numbers', () => {
    expect(compact(1234)).toBe('1,234');
    expect(compact(12_345)).toBe('12.3k');
    expect(compact(2_500_000)).toBe('2.5M');
    expect(bytes(104_857_600)).toBe('100MB');
    expect(metricValue('attach_bytes', { used: 1 << 20, limit: 100 << 20 })).toBe('1MB / 100MB');
    expect(metricValue('turns', { used: 3, limit: null })).toBe('3 / 제한 없음');
  });
});
