# Share links: design and security model

English | [한국어](ko/share-links-design.md)

Share links let the owner invite other people to chat through the owner's
instance and API keys, under limits the owner sets per link. Because they
open part of the app to the public, they are off by default and the design
assumes guests are hostile.

## Goals

- A guest needs only a link: no account.
- Every guest is bound by a policy with **finite hard limits** (turns,
  tokens, tool uses, credits, storage, time) that hold even under concurrency,
  crashes and rolling updates.
- Guest traffic can never reach owner data or owner endpoints, even if the
  gateway is misconfigured in common ways.
- The owner can see and stop everything: sessions, usage, conversations,
  devices.

## Request routing

The root handler splits requests **by path only**, after `path.Clean`
(encoded `/` and `\` are rejected):

- `/s/...`, `/api/guest/...` and static files go to the **public chain**:
  identity headers are stripped and the guest router handles the request. The
  guest code (`internal/api/guest*.go`) does not import the auth package; a
  test enforces that.
- Everything else goes to the **owner chain**: route marker check, then proxy
  authentication, then CSRF checks.

The route marker (`ROUTE_HEADER`, default `X-AI-Chat-Route`) is not
authentication. It is an assertion that every gateway rule overwrites it
(`owner` or `public`), so that a route accidentally left without the auth
proxy cannot be used to reach owner paths. With
`ROUTE_HEADER_REQUIRED=true`, owner paths require exactly `owner`.

Client IPs (for rate limits) come from the rightmost `X-Forwarded-For` value
only when the connection comes from `TRUSTED_PROXIES`.

## Secrets, sessions and cookies

- A link looks like `https://chat.example.com/s/{id}#{secret}`. The 256-bit
  secret is in the URL fragment, so it is never sent in requests or logged by
  proxies. The database stores only its SHA-256.
- A small script (`/share-init.js`) reads the fragment, removes it from the
  address bar and exchanges it for a session.
- The session cookie is per link: `__Host-aichat_g_{id}` with `Secure`,
  `HttpOnly`, `SameSite=Strict`, `Path=/` and no `Domain`. The `__Host-`
  prefix stops sibling subdomains from planting a cookie of the same name
  (session fixation). Two cookies with the same name are rejected.
- Every guest response is `Cache-Control: no-store`.
- Links can be revoked, rotated (optionally ending existing sessions) and
  deleted. Deleted links are purged after `SHARE_RETENTION`. A watcher stops
  running guest generations when their link or session is revoked.

## Policies

A link carries a policy, optionally created from a template:

- allowed models;
- features: attachments by type, web search, web fetch, code execution,
  thinking, an effort cap, fast mode, regenerate/edit/delete;
- limits per link, per session and per turn: turns, input and output tokens,
  searches and other tool uses, credits, number of sessions, concurrent
  generations, storage;
- a fixed system prompt that is never returned to guests (but can still be
  extracted by prompt injection, so it must not contain secrets);
- an expiry time.

Guests never get MCP connectors, and guest conversations never get an
automatic title. Gemini web search and code execution are disabled for
guests because their usage cannot be bounded in advance.

## Metering: reserve, true up, settle

Token limits are enforced before money is spent, not after:

1. Before a provider call, the turn **reserves** budget in a usage ledger,
   under row locks, so concurrent turns cannot overspend. The input size is
   measured with the provider's token counting API where available.
2. Each additional tool step reserves one more step's worth of input
   (`turn.max_input_tokens`). If a step would exceed the reservation (for
   example a fetched page is too large), the request is cut off.
3. When the answer ends, the reservation is **settled** to the real usage.
   If no final usage arrives, the whole reservation is charged.
4. A janitor charges turns that were orphaned by a crash.

Token limits are not spending limits; watch your provider bills.

### Credits

Credits are an optional, owner-editable cost unit that makes different
models comparable. Default weights are derived from public prices per model
family (fast mode counts double). The owner can edit the weights in the UI.

## Rate limits and isolation

- Per-IP token buckets protect the guest endpoints; IPv6 clients are grouped
  by `SHARE_IPV6_PREFIX` (default /64).
- Guests have their own concurrency slots (`SHARE_MAX_CONCURRENT_STREAMS`)
  and storage quota (`SHARE_ATTACH_QUOTA_BYTES`), so guests cannot starve the
  owner.
- Every database query on guest data goes through a scope value that fails
  closed (a zero value is an error), and foreign keys tie guest rows to their
  link and session.

## Owner tools

The owner can list and revoke sessions and app devices, see a usage ledger
per turn, read guest conversations and attachments (read-only), read an audit
log, edit credit weights and templates, and recount counters.

## App sign-in

App users are share links with an e-mail address bound to them. The app
sends a Google ID token to `POST /api/guest/app/session`. The server verifies
the signature, expiry, audience (`APP_GOOGLE_CLIENT_IDS`), issuer and
verified e-mail, binds the Google subject on first sign-in, and issues a
per-device credential (at most 10 devices per link, renewed on use within
`APP_DEVICE_TTL`). Signing out revokes that device's credential.

## Tests

The security properties are covered by integration tests against a real
PostgreSQL: impersonation and path tricks, cross-link and cross-session
access, system prompt confidentiality, cookie handling, no-store, metering
paths, concurrent reservations from two simulated instances, revocation
propagation, purging and lock ordering
(`internal/api/share_*_integration_test.go`,
`internal/db/share_*integration_test.go`).
