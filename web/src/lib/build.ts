// Build id of this bundle (vite define) vs. the server's: an open tab from
// an older deployment does not understand newer SSE events, so it offers a
// reload (design 8).
import { ui } from './state/ui.svelte';

export const BUILD_ID: string = typeof __BUILD_ID__ === 'string' ? __BUILD_ID__ : 'dev';

/** Both ids are known (not the dev server's) and differ. */
export function buildDiffers(local: string, server: string | undefined | null): boolean {
  return !!server && !!local && local !== 'dev' && server !== 'dev' && local !== server;
}

/** Shows the "새 버전이 있습니다" banner when the server runs another build. */
export function checkBuild(server: string | undefined | null) {
  if (buildDiffers(BUILD_ID, server)) ui.updateAvailable = true;
}
