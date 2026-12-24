# ai-chat

English | [한국어](docs/ko/README.md)

> **Written by AI.** All code, tests and documentation in this repository were
> written by AI coding agents; the maintainer directed the work but did not
> write the code by hand. Read and test it with that in mind before you rely
> on it.

A self-hosted, single-user web chat for large language models, in the spirit of
claude.ai. One static Go binary (standard library `net/http`) serves a Svelte 5
single-page app and stores everything in PostgreSQL.

> **Note:** the web UI is currently in Korean only. The server, API, logs and
> documentation are in English.

## Features

- **Several providers in one UI:** Anthropic Claude, Google Gemini (AI Studio
  or Gemini Enterprise Agent Platform / Vertex AI), official OpenAI Responses API, any number of
  OpenAI-compatible servers (Ollama, llama.cpp, LM Studio, vLLM, ...), and a
  mock provider for development.
- **Streaming that survives disconnects:** answers are generated server-side
  and saved as they stream, so closing the tab or losing the network does not
  stop or lose an answer. Stop, regenerate and "edit last message" are
  supported.
- **Attachments:** images, PDFs, text and source files, and Office files
  (xlsx/xls/docx/pptx, for code execution), stored in any S3-compatible
  object store.
- **Thinking and effort:** per-conversation "show thinking" and effort level,
  mapped to each model's own controls.
- **Web search and code execution:** Claude web search / web fetch and code
  execution, Gemini Google Search grounding and code execution. Files created
  by code execution are kept as attachments.
- **MCP connectors:** connect remote MCP servers (Streamable HTTP or SSE, OAuth
  2.1 with PKCE and dynamic client registration). Tools are loaded lazily and
  calls to non-read-only tools ask for approval.
- **Share links (optional):** let guests chat through a secret link under a
  per-link policy with hard limits on models, features, turns, tokens, tool
  uses, storage and "credits".
- **App sign-in (optional):** a companion mobile app can sign users in with a
  Google account; app users are modelled as share links.
- Auto titles, per-conversation system prompt, Markdown/KaTeX/code rendering,
  conversation search, export to Markdown, light/dark theme.

## How it fits together

```
browser ──> reverse proxy + OAuth proxy ──> ai-chat (Go, embeds the SPA) ──> PostgreSQL
            (sets X-Auth-Request-Email)        │                          └─> S3-compatible store (optional)
                                               └─> Anthropic / Google / OpenAI / OpenAI-compatible APIs
```

ai-chat has **no login of its own**. It trusts an e-mail header set by an
authenticating reverse proxy (for example oauth2-proxy behind Traefik or
nginx) and only admits addresses listed in `ALLOWED_EMAILS`. See
[Authentication](#authentication) before exposing it.

More detail (Korean versions are in [docs/ko](docs/ko/)):

- [docs/architecture.md](docs/architecture.md): design decisions and invariants
- [docs/configuration.md](docs/configuration.md): every environment variable
- [docs/deployment.md](docs/deployment.md): running it in production
- [docs/multimodal-design.md](docs/multimodal-design.md): attachments, thinking, tools and code execution
- [docs/share-links-design.md](docs/share-links-design.md): share links and their security model

## Requirements

- Go 1.27+
- Node.js 22+ and npm (to build the web app)
- PostgreSQL 13+ (`make devdb` starts a throwaway one for development)

## Quick start (development)

```sh
cp .env.example .env     # edit as needed; never commit .env
make devdb               # terminal 1: embedded PostgreSQL on :54329 (data in .devdb/)
make dev                 # terminal 2: Go API on :8080 (mock provider, auth off) + Vite on :5173
```

Open http://localhost:5173. Vite proxies `/api` to the Go server.

`make devdb` downloads PostgreSQL binaries on first run (cached in
`~/.embedded-postgres-go`). If you already have PostgreSQL, set
`DATABASE_URL` in `.env` instead.

To try a real model, set `ANTHROPIC_API_KEY`, `GEMINI_API_KEY` or
`OPENAI_COMPAT_ENDPOINTS` in `.env`.

The mock provider streams Markdown answers word by word. Put `[error]`,
`[long]`, `[short]`, `[wide]`, `[huge]` or `[think]` in a message to change its
behaviour; with a connector enabled, `[mcp:search query]` and
`[mcp:call connector tool {"json":"input"}]` call real connector tools.

## Build and run

```sh
make build               # builds web/dist, embeds it, writes bin/ai-chat
./bin/ai-chat            # reads .env from the working directory if present
```

The binary is static (`CGO_ENABLED=0`) and has no runtime dependencies besides
PostgreSQL. A minimal production configuration:

```sh
DATABASE_URL=postgres://aichat@db.example.com:5432/aichat
ALLOWED_EMAILS=you@example.com
ANTHROPIC_API_KEY=...            # and/or GEMINI_API_KEY, OPENAI_COMPAT_ENDPOINTS
```

Prebuilt images are published to `ghcr.io/lazyig/ai-chat`
(see [deployment](docs/deployment.md#prebuilt-image)).

A container image can also be built with [ko](https://ko.build) (`.ko.yaml` uses a
distroless base):

```sh
cd web && npm ci && npm run build && cd ..
KO_DOCKER_REPO=registry.example.com/ai-chat ko build ./cmd/server --bare
```

Database migrations are embedded and applied automatically at startup. The
app never creates the database or role itself.

## Configuration

Configuration is read from environment variables (and an optional `.env`
file; real environment variables win). The most important ones:

| Variable | Purpose |
|---|---|
| `DATABASE_URL` | PostgreSQL connection string (required) |
| `LISTEN_ADDR` | Listen address, default `:8080` |
| `AUTH_HEADER` | Header carrying the signed-in e-mail, default `X-Auth-Request-Email` |
| `ALLOWED_EMAILS` | Comma-separated e-mail allowlist |
| `AUTH_DISABLED` | `true` disables auth (local development only) |
| `ANTHROPIC_API_KEY` | Enables Claude |
| `GEMINI_API_KEY` | Enables Gemini via AI Studio |
| `AGENT_PLATFORM_*` | Enables Gemini via Agent Platform (API key or ADC) |
| `OPENAI_API_KEY` | Enables the official OpenAI Responses API |
| `OPENAI_COMPAT_ENDPOINTS` | JSON list of OpenAI-compatible servers |
| `DEFAULT_MODEL`, `TITLE_MODEL` | `provider:model` for new chats / auto titles |
| `S3_*` | Object storage for attachments (optional) |
| `MCP_ENCRYPTION_KEY` | Key that encrypts connector credentials (optional) |
| `SHARE_LINKS` | Enables guest share links (off by default) |

See [docs/configuration.md](docs/configuration.md) for the full list,
defaults and limits, and [.env.example](.env.example) for a commented
template.

### Providers

Only configured providers are enabled. They appear in this order:
`anthropic`, `google-aistudio`, `google-agent-platform`,
`openai`, `openai-compat-<name>` (in configuration order), `mock`.

- **Anthropic:** model list from the Models API (cached, with a static
  fallback). Supports adaptive thinking with summaries, effort, fast mode where
  the model offers it, web search/fetch, code execution and the Files API.
- **Google AI Studio:** `google.golang.org/genai` against the Gemini API.
  Files go through the Gemini Files API. Supports Google Search grounding, code
  execution and thinking.
- **Gemini Enterprise Agent Platform (formerly Vertex AI):** either an API key
  (express mode, `AGENT_PLATFORM_API_KEY`) or Application Default Credentials
  (`AGENT_PLATFORM_PROJECT`, `AGENT_PLATFORM_LOCATION`). The old `VERTEX_*`
  names are accepted as deprecated aliases.
- **OpenAI:** the official Responses API, enabled by `OPENAI_API_KEY`.
  Select an OpenAI model in the model picker (e.g. `DEFAULT_MODEL=openai:gpt-6.3-astra`).
  Model-specific capabilities are declared separately from compatible endpoints.
  OpenAI is owner-only until guest quota enforcement is verified. Existing
  `OPENAI_COMPAT_ENDPOINTS` settings and conversations are unchanged.
- **OpenAI-compatible:** a small hand-written client for `/chat/completions`
  streaming. Example:

  ```sh
  OPENAI_COMPAT_ENDPOINTS='[{"name":"ollama","base_url":"http://localhost:11434/v1","models":["qwen2.5:7b"],"vision_models":["llava*"]},
    {"name":"vllm","base_url":"https://vllm.example.com/v1","api_key_env":"VLLM_API_KEY"}]'
  DEFAULT_MODEL=openai-compat-ollama:qwen2.5:7b
  ```

  Redirects are never followed (a key could leak to another host), and keys
  are masked in errors and logs.

### Connectors (MCP)

Add remote MCP servers in the UI under **Connectors** and enable them per
conversation. Only remote servers are supported (Streamable HTTP, falling back
to HTTP+SSE); stdio servers, resources and prompts are not.

- The model only sees two tools, `mcp_search_tools` and `mcp_call_tool`. Tool
  lists are fetched on demand and cached for an hour, so many connectors do
  not bloat every request.
- Each connector and tool can be set to auto, allow, ask or off. "Auto" runs
  tools that declare themselves read-only and asks for the rest.
- OAuth 2.1 (metadata discovery, PKCE, dynamic client registration, refresh)
  and static headers are supported. For services without dynamic
  registration, register `https://<your host>/connectors/callback` as the
  redirect URI.
- Credentials are sealed with AES-256-GCM using `MCP_ENCRYPTION_KEY`.
- Outbound connections are checked after DNS resolution: only public
  addresses and ranges listed in `MCP_PRIVATE_CIDRS` are allowed.

## Authentication

The server trusts the e-mail header set by the proxy in front of it. **The
proxy must overwrite that header on every request**, and the app's port must
be reachable only by the proxy. A request carrying the header twice is
rejected with 401.

| Front end | Header the app receives | `AUTH_HEADER` |
|---|---|---|
| Traefik ForwardAuth -> oauth2-proxy (`--set-xauthrequest`, `authResponseHeaders: X-Auth-Request-Email`) | `X-Auth-Request-Email` | `X-Auth-Request-Email` (default) |
| nginx `auth_request` / ingress-nginx `auth-url` + oauth2-proxy (`--set-xauthrequest`) | `X-Auth-Request-Email` | `X-Auth-Request-Email` |
| oauth2-proxy as the upstream reverse proxy (`--upstream=...`, `--pass-user-headers`) | `X-Forwarded-Email` | `X-Forwarded-Email` |

In the last setup oauth2-proxy only overwrites `X-Forwarded-Email`; a
client-supplied `X-Auth-Request-Email` passes through. Keeping the default
there would let anyone forge the header, so set
`AUTH_HEADER=X-Forwarded-Email`.

Other protections:

- **CSRF:** mutating `/api` requests must be `Content-Type: application/json`
  (uploads instead require `X-AI-Chat-Upload: 1`), and `Sec-Fetch-Site` must
  be `same-origin` or `none` when present.
- **CSP:** no inline scripts; attachments are served with `nosniff`, a
  sandboxing CSP, and inline only for raster images verified by magic bytes.
- **Model output** is sanitized with DOMPurify; remote images are not loaded
  automatically.

### Things to keep in mind

- Web search, web fetch and connectors let the model act on content it reads.
  A malicious page or tool result can try to make the model leak conversation
  content. Enable them deliberately and keep write tools on "ask".
- **Do not put secrets in system prompts.** Tools and prompt injection can
  extract them; this includes the hidden system prompt of a share link.
- Token limits on share links are not spending limits. Watch your provider
  bills.

## Testing

```sh
make test                # go vet (all build tags) + unit tests with -race
make test-integration    # DB and share-link HTTP tests against embedded PostgreSQL
make check               # svelte-check
make test-web            # vitest
make test-live           # real API smoke tests; providers without keys are skipped
```

Integration tests use embedded PostgreSQL, or `TEST_DATABASE_URL` if set. They
truncate tables, so only point them at a throwaway database. Provider adapters
are unit-tested against `httptest` servers that speak each vendor's SSE
format, so no keys are needed. Live tests read `.env` and cost a few tokens;
see the `test-live` target in the Makefile for the variables they use.

## Project layout

```
cmd/server          the HTTP server
cmd/devdb           throwaway embedded PostgreSQL for development
internal/api        HTTP handlers, streaming, attachments, share links
internal/auth       proxy header authentication
internal/blob       S3-compatible storage and file type checks
internal/config     configuration loading and validation
internal/db         PostgreSQL access and embedded migrations
internal/googleid   Google ID token verification (app sign-in)
internal/mcp        MCP client, OAuth, SSRF guard
internal/provider   provider interface and adapters (anthropic, google, openai, openaicompat, mock)
internal/share      share-link policies, quotas and credits
web                 Svelte 5 + Vite + Tailwind single-page app (embedded via go:embed)
```

## License

[MIT](LICENSE)
