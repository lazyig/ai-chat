import { describe, expect, it } from 'vitest';
import { formatWait, guestLidOf, guestSendBlock, isAppUserAgent, isGuestPath, mode, rateLimitCause, rateLimitLeft } from './mode.svelte';

describe('guest paths', () => {
  it('parses the link id of /s/{lid}[/c/{id}]', () => {
    expect(guestLidOf('/s/abcdefghijk2')).toBe('abcdefghijk2');
    expect(guestLidOf('/s/abcdefghijk2/')).toBe('abcdefghijk2');
    expect(guestLidOf('/s/abcdefghijk2/c/0d3c6a9e-1234-4abc-9def-0123456789ab')).toBe('abcdefghijk2');
    expect(guestLidOf('/s/abcdefghijk2/x')).toBe('abcdefghijk2'); // normalised to the base by the router
    for (const p of ['/s/ABCDEFGHIJK2', '/s/abc', '/s/abcdefghijk1', '/s/abcdefghijk2x', '/', '/shares']) expect(guestLidOf(p), p).toBe('');
  });
  it('treats every /s/ path as guest mode (never the owner app)', () => {
    expect(isGuestPath('/s/abc')).toBe(true);
    expect(isGuestPath('/s')).toBe(true);
    expect(isGuestPath('/shares')).toBe(false);
    expect(isGuestPath('/')).toBe(false);
  });
});

describe('guestSendBlock', () => {
  const base = { noModel: false, exhausted: '', rateLeft: 0, textLength: 10, maxChars: 100 };
  it('explains why sending is blocked, most fundamental first', () => {
    expect(guestSendBlock(base)).toBe('');
    expect(guestSendBlock({ ...base, noModel: true, exhausted: 'x' })).toBe('지금 사용할 수 있는 모델이 없습니다');
    expect(guestSendBlock({ ...base, exhausted: '한도 소진', rateLeft: 3 })).toBe('한도 소진');
    expect(guestSendBlock({ ...base, rateLeft: 7 })).toContain('7초 후');
    expect(guestSendBlock({ ...base, textLength: 101 })).toBe('메시지는 100자까지 보낼 수 있습니다');
  });
  it('names the cause of the rate limit (detail.scope), from the last 429 by default', () => {
    expect(guestSendBlock({ ...base, rateLeft: 74, rateScope: 'link' })).toBe('지금 이 링크를 쓰는 사람이 많습니다. 1분 14초 후에 보낼 수 있습니다');
    expect(guestSendBlock({ ...base, rateLeft: 5, rateScope: 'session' })).toBe('짧은 시간에 보낼 수 있는 요청 수를 넘었습니다. 5초 후에 보낼 수 있습니다');
    expect(guestSendBlock({ ...base, rateLeft: 5, rateScope: '' })).toBe('요청이 너무 많습니다. 5초 후에 보낼 수 있습니다');
    mode.rateLimitScope = 'ip';
    try {
      expect(guestSendBlock({ ...base, rateLeft: 5 })).toBe('같은 네트워크에서 최근 요청이 많습니다. 5초 후에 보낼 수 있습니다');
    } finally {
      mode.rateLimitScope = '';
    }
    expect(rateLimitCause('nope')).toBe('요청이 너무 많습니다.');
  });
  it('counts down the rate limit', () => {
    expect(rateLimitLeft(10_500, 10_000)).toBe(1);
    expect(rateLimitLeft(15_000, 10_000)).toBe(5);
    expect(rateLimitLeft(9_000, 10_000)).toBe(0);
  });
});

describe('formatWait', () => {
  it('seconds, then minutes and seconds, then about N minutes', () => {
    expect(formatWait(0)).toBe('0초');
    expect(formatWait(45)).toBe('45초');
    expect(formatWait(59.2)).toBe('1분');
    expect(formatWait(60)).toBe('1분');
    expect(formatWait(515)).toBe('8분 35초');
    expect(formatWait(600)).toBe('약 10분');
    expect(formatWait(3540)).toBe('약 59분');
    expect(formatWait(3599)).toBe('약 1시간');
    expect(formatWait(3600)).toBe('약 1시간');
    expect(formatWait(5400)).toBe('약 1시간 30분');
    expect(formatWait(7200)).toBe('약 2시간');
    expect(guestSendBlock({ noModel: false, exhausted: '', rateLeft: 90, textLength: 0, maxChars: null })).toBe('요청이 너무 많습니다. 1분 30초 후에 보낼 수 있습니다');
  });
});

describe('isAppUserAgent', () => {
  it('recognises the Android app WebView only', () => {
    expect(isAppUserAgent('Mozilla/5.0 (Linux; Android 16; Pixel 9; wv) AppleWebKit/537.36 Chrome/142.0 Mobile Safari/537.36 AIChatApp/1.0.0')).toBe(true);
    expect(isAppUserAgent('Mozilla/5.0 (Linux; Android 16; Pixel 9) Chrome/142.0 Mobile Safari/537.36')).toBe(false);
    expect(isAppUserAgent('NotAIChatApp/1.0')).toBe(false);
    expect(isAppUserAgent('AIChatApp/')).toBe(false);
  });
});
