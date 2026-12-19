// Shared fetch mock helpers for tests that drive the API layer.
import { vi } from 'vitest';

export type Req = { method: string; url: string; body: Record<string, unknown> | null; headers: Record<string, string> };
export type Handler = (req: Req) => Response | Promise<Response>;

export const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } });

export const apiError = (status: number, code: string, detail?: Record<string, unknown>, headers: Record<string, string> = {}) =>
  json(status, { error: 'server text', code, ...(detail ? { detail } : {}) }, headers);

/** An SSE response. */
export function sse(events: [string, unknown][]) {
  const text = events.map(([n, d]) => `event: ${n}\ndata: ${JSON.stringify(d)}\n\n`).join('');
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      c.enqueue(new TextEncoder().encode(text));
      c.close();
    },
  });
  return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
}

/** Stubs fetch; returns the request log. `handler` may be swapped through the returned setter. */
export function mockFetch(initial: Handler) {
  const requests: Req[] = [];
  let handler = initial;
  vi.stubGlobal('fetch', async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const h: Record<string, string> = {};
    new Headers(init.headers ?? {}).forEach((v, k) => (h[k] = v));
    const req: Req = { method: init.method ?? 'GET', url: String(input), body: typeof init.body === 'string' ? JSON.parse(init.body) : null, headers: h };
    requests.push(req);
    return handler(req);
  });
  return {
    requests,
    set: (h: Handler) => (handler = h),
  };
}

export const until = async (cond: () => boolean, ms = 3000) => {
  const t = Date.now();
  while (!cond()) {
    if (Date.now() - t > ms) throw new Error('timeout');
    await new Promise((r) => setTimeout(r, 5));
  }
};
