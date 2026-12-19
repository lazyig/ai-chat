// Unsent composer and editor text, persisted to localStorage (debounced) so
// it survives navigation, cache eviction and reloads.
import { load, remove, save } from '../storage';

const DELAY_MS = 400;
const pending = new Map<string, { value: string; timer: ReturnType<typeof setTimeout> }>();

export const draftKey = (conversationId: string) => 'draft:' + (conversationId || 'home');
export const editKey = (conversationId: string) => 'edit:' + conversationId;
/** The system prompt dialog's unsaved text. */
export const syspromptKey = (conversationId: string) => 'sysprompt:' + (conversationId || 'home');

function write(key: string, value: string) {
  if (value) save(key, value);
  else remove(key);
}

/** Schedules saving `value` under `key` (empty removes it). */
export function saveDraft(key: string, value: string) {
  const p = pending.get(key);
  if (p) clearTimeout(p.timer);
  pending.set(key, {
    value,
    timer: setTimeout(() => {
      pending.delete(key);
      write(key, value);
    }, DELAY_MS),
  });
}

/** Saves immediately, cancelling a scheduled save of the same key. */
export function saveDraftNow(key: string, value: string) {
  const p = pending.get(key);
  if (p) clearTimeout(p.timer);
  pending.delete(key);
  write(key, value);
}

export function loadDraft(key: string): string {
  const p = pending.get(key);
  return p ? p.value : (load(key) ?? '');
}

/** Writes every scheduled save now (page is being hidden or unloaded). */
export function flushDrafts() {
  for (const [key, p] of pending) {
    clearTimeout(p.timer);
    write(key, p.value);
  }
  pending.clear();
}

if (typeof window !== 'undefined') {
  window.addEventListener('pagehide', flushDrafts);
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) flushDrafts();
  });
}
