// Minimal client-side router.
//   owner: "/", "/c/:id", "/shares" (share links), "/shares/:id" (one link),
//          "/connectors" (MCP connectors)
//   guest: the same chat routes under the link's base "/s/{lid}" (design 8.1)
// Paths given to navigate() and returned by parse() are relative to the base.
import { mode } from './mode.svelte';

export type Route =
  | { name: 'home' }
  | { name: 'conversation'; id: string }
  | { name: 'shares'; tab?: 'links' | 'templates' | 'audit' | 'weights' }
  | { name: 'share'; id: string }
  | { name: 'connectors' };

const UUID = '[0-9a-fA-F-]{36}';

/** Parses a path relative to the base. Share routes exist only in the owner app (`owner`). */
export function parse(pathname: string, owner = true): Route {
  let m = new RegExp(`^/c/(${UUID})/?$`).exec(pathname);
  if (m) return { name: 'conversation', id: m[1].toLowerCase() };
  if (owner) {
    if (/^\/connectors\/?$/.test(pathname)) return { name: 'connectors' };
    if (/^\/shares\/?$/.test(pathname)) return { name: 'shares' };
    m = /^\/shares\/(templates|audit|weights)\/?$/.exec(pathname);
    if (m) return { name: 'shares', tab: m[1] as 'templates' | 'audit' | 'weights' };
    m = new RegExp(`^/shares/(${UUID})/?$`).exec(pathname);
    if (m) return { name: 'share', id: m[1].toLowerCase() };
  }
  return { name: 'home' };
}

/** The base path of the current mode ('' for the owner app). */
export function routeBase(): string {
  return mode.guest && mode.lid ? `/s/${mode.lid}` : '';
}

/** A full path from one relative to `base`. */
export function withBase(path: string, base = routeBase()): string {
  if (!base) return path;
  return path === '/' || path === '' ? base : base + path;
}

/** The path relative to `base` (null when it lies outside the base). */
export function stripBase(pathname: string, base = routeBase()): string | null {
  if (!base) return pathname;
  if (pathname === base || pathname === base + '/') return '/';
  return pathname.startsWith(base + '/') ? pathname.slice(base.length) : null;
}

function current(): Route {
  const rel = stripBase(location.pathname);
  return rel === null ? { name: 'home' } : parse(rel, !mode.guest);
}

class Router {
  route = $state<Route>(current());

  constructor() {
    window.addEventListener('popstate', () => {
      this.route = current();
    });
    // Normalise unknown paths to the home of the mode. An invalid share path
    // (guest mode without a link id) is left alone: it must never become an
    // owner path; the guest app shows "link not found" there.
    const invalidGuest = mode.guest && !mode.lid;
    if (!invalidGuest && this.route.name === 'home' && location.pathname !== withBase('/')) history.replaceState(null, '', withBase('/') + location.search);
  }

  /** Navigates to `path` (relative to the base). */
  navigate(path: string, opts: { replace?: boolean } = {}) {
    const full = withBase(path);
    if (full === location.pathname) return;
    if (opts.replace) history.replaceState(null, '', full);
    else history.pushState(null, '', full);
    this.route = parse(path, !mode.guest);
  }

  /** href for a link to `path` (relative to the base). */
  href(path: string): string {
    return withBase(path);
  }
}

export const router = new Router();

/** Click handler for <a> elements that keeps navigation client-side. */
export function link(e: MouseEvent) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  const a = e.currentTarget as HTMLAnchorElement;
  const rel = stripBase(a.pathname);
  if (rel === null) return;
  e.preventDefault();
  router.navigate(rel);
}
