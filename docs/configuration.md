# Configuration

English | [한국어](ko/configuration.md)

ai-chat is configured with environment variables. At startup it also reads a
dotenv file (`-env-file`, default `.env` in the working directory) if one
exists; variables already set in the environment take precedence. A commented
template is in [`.env.example`](../.env.example).

Sizes accept plain bytes or `KiB`/`MiB`/`GiB` suffixes. Durations use Go
syntax (`45s`, `30m`, `720h`). Invalid values stop the server with an error
that names the variable (secret values are never echoed).

## Core

| Variable | Default | Description |
|---|---|---|
| `DATABASE_URL` | (required) | PostgreSQL URL. When it has no password, the usual libpq variables (`PGPASSWORD`, `PGPASSFILE`) apply. Pool size is 8 unless `pool_max_conns` is in the URL. |
| `LISTEN_ADDR` | `:8080` | HTTP listen address. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. Read from the process environment only, not from `.env`. |
| `SHUTDOWN_TIMEOUT` | `60s` | How long in-flight generations may continue after SIGTERM. |
| `SHUTDOWN_DELAY` | `0s` | Keep serving (with `/readyz` returning 503) this long after SIGTERM before closing the listener. Use `0` if your orchestrator already sleeps in a pre-stop hook. |
| `STREAM_STALE_AFTER` | `45s` | A streaming message without a heartbeat for this long is treated as crashed and marked interrupted. Minimum 3s. |

## Generation limits

| Variable | Default | Description |
|---|---|---|
| `CONVERSATION_MAX_BYTES` | `8MiB` | A turn that would make the conversation larger is refused with 413. 64 KiB to 1 GiB. |
| `MAX_CONCURRENT_STREAMS` | `4` | Concurrent generations per process; more get 429. |
| `MAX_OUTPUT_BYTES` | `2MiB` | One answer is cut (and saved with a note) beyond this. |
| `UPSTREAM_IDLE_TIMEOUT` | `180s` | Abort when the provider sends nothing at all for this long after it started answering. |
| `GENERATION_TIMEOUT` | `30m` | Upper bound for one generation. |
| `TURN_MAX_BYTES` | `4MiB` | Upper bound for the in-memory state of one turn. |
| `BIG_BUFFER_BYTES` | `96MiB` | Process-wide budget for large in-memory buffers (inline attachments, tool results). |

The defaults fit a container with about 320 MiB of memory and
`GOMEMLIMIT=256MiB`.

## Authentication

| Variable | Default | Description |
|---|---|---|
| `AUTH_HEADER` | `X-Auth-Request-Email` | Header that carries the signed-in e-mail, set by your auth proxy. See the README for which header your proxy sets. |
| `ALLOWED_EMAILS` | | Comma-separated allowlist (case-insensitive). Required unless auth is disabled. |
| `AUTH_DISABLED` | `false` | Accept every request without a header. Development only. |

## Providers

| Variable | Default | Description |
|---|---|---|
| `MOCK_PROVIDER` | `false` | Enable the mock provider. |
| `ANTHROPIC_API_KEY` | | Enables `anthropic`. |
| `ANTHROPIC_MAX_TOKENS` | per model | `max_tokens` for Claude. |
| `GEMINI_API_KEY` | | Enables `google-aistudio`. |
| `GOOGLE_MAX_TOKENS` | model default | `maxOutputTokens` for Gemini. Thinking models spend output tokens on reasoning, so don't set this low. |
| `AGENT_PLATFORM_AUTH` | `auto` | `auto`, `apikey` or `adc` for `google-agent-platform`. `auto` prefers the API key. |
| `AGENT_PLATFORM_API_KEY` | | Express mode API key. |
| `AGENT_PLATFORM_PROJECT` | | Google Cloud project for ADC mode. |
| `AGENT_PLATFORM_LOCATION` | `global` | Location for ADC mode. |
| `GOOGLE_APPLICATION_CREDENTIALS` | | Standard ADC service account file (role `roles/aiplatform.user`). `gcloud auth application-default login` and the GCE/GKE metadata server also work. |
| `OPENAI_API_KEY` | | Enables `openai` (official Responses API, owner only). |
| `OPENAI_MAX_TOKENS` | provider default | `max_output_tokens` for OpenAI, including reasoning tokens. |
| `OPENAI_COMPAT_ENDPOINTS` | | JSON array of `{name, base_url, models?, vision_models?, api_key? or api_key_env?}`. Each entry becomes provider `openai-compat-<name>`. `name` is 1 to 40 characters from `[A-Za-z0-9._-]`. `base_url` must not contain credentials, a query or a fragment. `vision_models` entries match exactly or by prefix with a trailing `*`. |
| `DEFAULT_MODEL` | first provider's recommended model | Model for new chats, as `provider:model`. |
| `TITLE_MODEL` | cheapest available cloud model | Model for automatic titles, as `provider:model`, or `off`. |

`VERTEX_PROJECT`, `VERTEX_LOCATION`, `VERTEX_API_KEY` and `VERTEX_AUTH` are
accepted as deprecated aliases of the `AGENT_PLATFORM_*` variables. The SDKs
also honour `ANTHROPIC_BASE_URL`, `GOOGLE_GEMINI_BASE_URL` and
`GOOGLE_VERTEX_BASE_URL`, which are useful for testing against a proxy.

A provider whose credentials fail to load is disabled with a log line; the
server still starts.

## Attachments

Attachments are enabled only when `S3_ENDPOINT`, `S3_BUCKET`,
`S3_ACCESS_KEY_ID` and `S3_SECRET_ACCESS_KEY` are all set. The bucket must
already exist; the server never creates it and re-checks it in the
background. Without storage the UI hides the attachment button.

| Variable | Default | Description |
|---|---|---|
| `S3_ENDPOINT` | | `http(s)://host[:port]`. Path-style addressing is used. |
| `S3_BUCKET` | | Bucket name. |
| `S3_REGION` | `us-east-1` | Region. |
| `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY` | | Credentials. Needed permissions: ListBucket, GetBucketLocation, GetObject, PutObject, DeleteObject. |
| `ATTACH_IMAGE_MAX_BYTES` | `10MiB` | Per image (PNG, JPEG, WebP, GIF). |
| `ATTACH_PDF_MAX_BYTES` | `32MiB` | Per PDF. |
| `ATTACH_TEXT_MAX_BYTES` | `2MiB` | Per text or source file. |
| `ATTACH_FILE_MAX_BYTES` | `32MiB` | Per Office file (xlsx, xls, docx, pptx; used only with code execution) or audio/video file (also capped at 32 MiB). |
| `ATTACH_TEXT_REQUEST_MAX_BYTES` | `3MiB` | Text documents per request. |
| `ATTACH_TEXT_CONTEXT_MAX_BYTES` | `256KiB` | With Claude code execution, larger text files go only into the container. |
| `ATTACH_MAX_PER_MESSAGE` | `10` | Attachments per message (1 to 100). |
| `ATTACH_MESSAGE_MAX_BYTES` | `64MiB` | Total attachment size per message. |
| `ATTACH_QUOTA_BYTES` | `5GiB` | Total storage quota. |
| `ATTACH_UNBOUND_TTL` | `24h` | Uploads never sent in a message are deleted after this. |
| `ATTACH_GC_INTERVAL` | `10m` | How often unbound uploads are collected. |
| `ATTACH_DELETE_INTERVAL` | `1m` | How often pending object deletions run. |

## Tools

| Variable | Default | Description |
|---|---|---|
| `WEB_SEARCH_MAX_USES` | `5` | Claude web searches per answer (1 to 50). |
| `WEB_FETCH_MAX_USES` | `3` | Claude web fetches per answer (1 to 50). |
| `PAUSE_TURN_MAX` | `5` | How often a server-side tool loop may pause and continue (1 to 50). |
| `FINALIZE_TIMEOUT` | `60s` | How long to wait for files created by code execution after the model finished. |
| `GENERATED_FILE_MAX_BYTES` | `32MiB` | Per generated file. |
| `GENERATED_TURN_MAX_BYTES` | `64MiB` | Generated files per turn. |

## Connectors (MCP)

| Variable | Default | Description |
|---|---|---|
| `MCP_ENCRYPTION_KEY` | | 32 bytes, hex or base64 (`openssl rand -base64 32`). Encrypts connector OAuth tokens and headers. Without it only servers that need no credentials can be added. |
| `MCP_PRIVATE_CIDRS` | | Private or loopback ranges connectors may reach, comma separated. By default only public addresses are allowed; link-local and metadata addresses are always blocked. |

## Share links

Share links are off by default. See
[share-links-design.md](share-links-design.md) and
[deployment.md](deployment.md#enabling-share-links) before turning them on.

| Variable | Default | Description |
|---|---|---|
| `SHARE_LINKS` | `false` | Enable guest share links. |
| `SHARE_DEV` | `false` | Local development without a gateway. Requires `AUTH_DISABLED=true`. |
| `ROUTE_HEADER` | `X-AI-Chat-Route` | Route marker header every gateway rule sets (`owner` or `public`). |
| `ROUTE_HEADER_REQUIRED` | `false` | Owner paths require the marker to be exactly `owner`. |
| `PRIVACY_FILE` | | HTML file served at `/privacy` instead of the built-in placeholder. Read once at startup; the server refuses to start if it is missing or empty. |
| `TRUSTED_PROXIES` | | CIDRs or addresses of the reverse proxy. Only from these is the rightmost `X-Forwarded-For` value used as the client IP. No wider than /16 (IPv4) or /32 (IPv6). |
| `SHARE_MAX_CONCURRENT_STREAMS` | `2` | Guest generations at once; must be below `MAX_CONCURRENT_STREAMS`. |
| `SHARE_ATTACH_QUOTA_BYTES` | `1GiB` | Storage for all guests; at most `ATTACH_QUOTA_BYTES`. |
| `SHARE_CONVERSATION_MAX_BYTES` | `1MiB` | Size limit of a guest conversation. |
| `SHARE_IPV6_PREFIX` | `64` | IPv6 prefix length counted as one client for rate limits (32 to 128). |
| `SHARE_SESSION_TTL` | `720h` | Guest session lifetime. |
| `SHARE_RETENTION` | `720h` | How long data of deleted links is kept before it is purged. Minimum 1h. |

With `SHARE_LINKS=true` and `SHARE_DEV=false` the server refuses to start
unless `AUTH_DISABLED=false`, `ROUTE_HEADER_REQUIRED=true` and
`TRUSTED_PROXIES` is set.

## App sign-in

| Variable | Default | Description |
|---|---|---|
| `APP_GOOGLE_CLIENT_IDS` | | OAuth web client IDs (`....apps.googleusercontent.com`, comma separated) whose Google ID tokens are accepted. Empty disables app sign-in. Requires `SHARE_LINKS=true`. |
| `APP_DEVICE_TTL` | `4320h` | Device credential lifetime (180 days), renewed on use. Minimum 48h. |

## Command-line flags

- `cmd/server`: `-env-file` (default `.env`).
- `cmd/devdb`: `-port` (default `54329`), `-dir` (default `.devdb`).
