// A failed lazy chunk: a deploy or just the network? (see chunkFailed)
import { BUILD_ID } from './build';
import { ui } from './state/ui.svelte';
import { models } from './state/models.svelte';

const isOffline = () => typeof navigator !== 'undefined' && navigator.onLine === false;

/**
 * A lazily loaded chunk (or its CSS) failed to load. After a deploy the old
 * hashed files are gone, but a phone that went offline fails the same way,
 * so this only shows the "새 버전이 있습니다" banner when it is likely:
 * - offline: never (the caller retries once the browser is back online);
 * - the server answers /models with another build: yes (checkBuild);
 * - it answers with this build: no (a transient failure);
 * - the server is unreachable: no (the network, not a deploy);
 * - the ids are unknown (dev): `retry` runs once, and only a second failure
 *   while online counts (without `retry`: yes, as before).
 * Resolves true when the banner is shown.
 */
export async function chunkFailed(retry?: () => Promise<unknown>): Promise<boolean> {
  if (isOffline()) return false;
  await models.load();
  if (ui.updateAvailable) return true;
  if (models.error) return false;
  if (BUILD_ID !== 'dev' && models.build && models.build !== 'dev') return false;
  if (retry) {
    try {
      await retry();
      return false;
    } catch {
      if (isOffline()) return false;
    }
  }
  ui.updateAvailable = true;
  return true;
}
