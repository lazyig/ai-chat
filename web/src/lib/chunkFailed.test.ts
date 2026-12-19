// A failed lazy chunk shows "새 버전이 있습니다" only when a deploy is likely
// (not offline, server reachable, ids unknown or a retry failed too).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockFetch } from '../test/fetchMock';
import { chunkFailed } from './chunkFailed';
import { ui } from './state/ui.svelte';
import { models } from './state/models.svelte';

const modelsBody = (build: string) => ({ providers: [], default: { provider: '', model: '' }, build });
let online = true;

beforeEach(() => {
  online = true;
  vi.stubGlobal('navigator', { ...navigator, get onLine() { return online; } });
  ui.updateAvailable = false;
  ui.authExpired = false;
});
afterEach(() => {
  vi.unstubAllGlobals();
  ui.updateAvailable = false;
});

describe('chunkFailed', () => {
  it('offline: no banner and no request', async () => {
    const m = mockFetch(() => json(200, modelsBody('dev')));
    online = false;
    expect(await chunkFailed()).toBe(false);
    expect(ui.updateAvailable).toBe(false);
    expect(m.requests).toHaveLength(0);
  });

  it('server unreachable: no banner', async () => {
    mockFetch(() => {
      throw new TypeError('Failed to fetch');
    });
    expect(await chunkFailed()).toBe(false);
    expect(ui.updateAvailable).toBe(false);
    models.error = '';
  });

  it('dev ids: a successful retry is no deploy; a failed retry online is', async () => {
    mockFetch(() => json(200, modelsBody('dev')));
    expect(await chunkFailed(() => Promise.resolve())).toBe(false);
    expect(ui.updateAvailable).toBe(false);
    expect(await chunkFailed(() => Promise.reject(new Error('gone')))).toBe(true);
    expect(ui.updateAvailable).toBe(true);
  });

  it('a retry that fails because the browser went offline is no deploy', async () => {
    mockFetch(() => json(200, modelsBody('dev')));
    const retry = () => {
      online = false;
      return Promise.reject(new Error('net'));
    };
    expect(await chunkFailed(retry)).toBe(false);
    expect(ui.updateAvailable).toBe(false);
  });
});
