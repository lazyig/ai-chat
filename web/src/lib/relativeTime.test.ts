import { describe, expect, it } from 'vitest';
import { relativeTime } from './relativeTime';

describe('relativeTime', () => {
  const now = new Date(2026, 10, 30, 15, 0, 0);
  const ago = (ms: number) => new Date(now.getTime() - ms).toISOString();
  it('uses minutes and hours today, calendar days after', () => {
    expect(relativeTime(ago(20_000), now)).toBe('방금');
    expect(relativeTime(ago(5 * 60_000), now)).toBe('5분 전');
    expect(relativeTime(ago(3 * 3600_000), now)).toBe('3시간 전');
    expect(relativeTime(new Date(2026, 10, 29, 23, 0).toISOString(), now)).toBe('어제');
    expect(relativeTime(new Date(2026, 10, 27, 9, 0).toISOString(), now)).toBe('3일 전');
  });
  it('shows a date after a week, with the year when it differs', () => {
    expect(relativeTime(new Date(2026, 9, 2, 9, 0).toISOString(), now)).toMatch(/10월 2일/);
    expect(relativeTime(new Date(2025, 0, 5).toISOString(), now)).toMatch(/2025/);
    expect(relativeTime('nope', now)).toBe('');
  });
});
