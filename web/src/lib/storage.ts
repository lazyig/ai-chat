// localStorage wrappers that never throw (private mode, blocked storage...).
// In guest mode keys are namespaced per link, so a guest page never reads or
// overwrites the owner's drafts and settings in the same browser (the theme
// is shared: theme-init.js reads it before first paint).
import { mode } from './mode.svelte';

const SHARED = new Set(['theme']);

export function storageKey(key: string): string {
  return mode.guest && !SHARED.has(key) ? `g:${mode.lid}:${key}` : key;
}

export function load(key: string): string | null {
  try {
    return localStorage.getItem(storageKey(key));
  } catch {
    return null;
  }
}

export function save(key: string, value: string) {
  try {
    localStorage.setItem(storageKey(key), value);
  } catch {
    /* ignore */
  }
}

export function remove(key: string) {
  try {
    localStorage.removeItem(storageKey(key));
  } catch {
    /* ignore */
  }
}
