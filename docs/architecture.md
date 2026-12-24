# Architecture

English | [한국어](ko/architecture.md)

ai-chat is a web chat UI for large language models, built for one owner who
runs it on their own infrastructure. This document lists the decisions the
code relies on.

## Users and authentication

- One owner (or a small allowlist of e-mail addresses). There is no user
  table and no login page.
- Authentication is delegated to an OAuth proxy in front of the app (for
  example oauth2-proxy via Traefik ForwardAuth or nginx `auth_request`). The
  app compares the e-mail header the proxy sets (`AUTH_HEADER`, default
  `X-Auth-Request-Email`) with `ALLOWED_EMAILS` and answers 403 otherwise. A
  request with the header present more than once gets 401. The proxy must
  overwrite the header on every request.
- `AUTH_DISABLED=true` turns authentication off for local development.
- Guests reach the app only through share links, on a separate request chain
  that never consults owner authentication (see
  [share-links-design.md](share-links-design.md)).

## Stack

Chosen to keep memory use low and deployment simple.

- **Backend:** Go, standard `net/http` with pattern routing, no framework.
  One static binary.
- **Frontend:** Svelte 5 + Vite single-page app with Tailwind CSS 4. The build
  output is embedded into the binary with `go:embed`. No inline scripts, so a
  strict CSP is possible.
- **Database:** PostgreSQL through `pgx/v5` and `pgxpool`, no ORM. Migrations
  are embedded SQL files applied at startup under a session advisory lock,
  each in its own transaction. Schema changes are additive, so an old and a
  new version can run side by side during a rolling update.
- **Streaming:** Server-Sent Events.
- **Attachments:** any S3-compatible object store (path-style). Metadata lives
  in `attachments` / `message_attachments`; deletions go through a
  `blob_deletions` queue. Without storage configured only the attachment
  feature is disabled.

## Providers

Providers sit behind one interface (`internal/provider`). Only configured ones
are enabled.

- `anthropic`: official `anthropic-sdk-go`.
- `google-aistudio`: `google.golang.org/genai` against the Gemini API.
- `google-agent-platform`: Gemini Enterprise Agent Platform (formerly Vertex
  AI), same SDK with the Vertex backend; API key (express mode) or
  Application Default Credentials.
- `openai`: official OpenAI Responses API. Guest links require exact text
  input counting and disable hosted tools and non-text attachments.
- `openai-compat-<name>`: a hand-written client for OpenAI-compatible servers;
  several can be configured.
- `mock`: fake streaming for development and tests.

## Generation is detached from the client

- A turn's context is detached from the HTTP request. If the client
  disconnects or stops reading, generation continues and is saved; only the
  events for that client are dropped. Clients that come back re-read the
  conversation and poll the streaming message.
- Stopping is explicit: `POST /api/conversations/{id}/stop`.
- The assistant message is saved while it streams (about once a second) with
  status `streaming`, then `complete`, `interrupted` or `error`.
- Concurrency is controlled with a database lease. Starting a turn locks the
  conversation row; if another streaming message has a fresh heartbeat (newer
  than `STREAM_STALE_AFTER`), the request gets 409. Streams refresh their
  heartbeat regularly. Stale streaming rows are turned into `interrupted` by a
  periodic sweep, when the conversation is read, and when a turn starts. This
  makes crashes recoverable and keeps two instances safe during a rollout.
- Regenerate and edit hide the replaced messages instead of deleting them.
  If the new answer fails, the old messages are restored; if it succeeds, the
  hidden ones are deleted in the final write.
- On SIGTERM the server fails readiness, lets running generations finish for
  up to `SHUTDOWN_TIMEOUT`, then stops the rest and saves them as
  interrupted.

## Health and operations

- `/healthz` for liveness and startup; `/readyz` returns 503 only once
  shutdown has started. Database outages are logged every 30 seconds instead
  of failing readiness, so a single instance is not removed from service by a
  short blip.
- Every response carries `X-Request-Id`, and the same id appears in the
  structured (slog) logs. Each turn writes one summary log line.
- Secrets come from the environment (or a local `.env` for development) and
  are never written to logs or API responses.

See [deployment.md](deployment.md) for running it in production.

## Data model

The schema is the set of migrations in
[`internal/db/migrations`](../internal/db/migrations/), applied in order at
startup.
