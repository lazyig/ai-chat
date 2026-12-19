/** Build id injected by vite.config.ts ('dev' in the dev server and tests). */
declare const __BUILD_ID__: string;

/** The link secret /share-init.js captured for the guest bootstrap (state/guest.svelte.ts takeSecret). */
interface Window {
  __aichatShareSecret?: string;
}
