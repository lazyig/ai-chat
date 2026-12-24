# Deployment

English | [한국어](ko/deployment.md)

This guide describes how to run ai-chat in production. The examples use
Kubernetes, but nothing in the app depends on it: any setup that runs one
binary behind an authenticating reverse proxy works.

## What you need

- PostgreSQL 13 or newer, with a database and a role for the app. The app
  never creates them. It only needs to create tables in its own database.
- An authenticating reverse proxy that sets the user's e-mail in a header
  (see [Authentication](../README.md#authentication)).
- Optional: an S3-compatible bucket for attachments (MinIO, RustFS, Garage,
  AWS S3, ...). Create the bucket beforehand.
- Optional: API keys for Anthropic, Google and/or OpenAI, or OpenAI-compatible
  servers.

## Prebuilt image

Every push to `main` that passes CI publishes a linux/amd64 and linux/arm64
image:

- `ghcr.io/lazyig/ai-chat:latest` and `:<short commit>` from `main`
- `ghcr.io/lazyig/ai-chat:<tag>` for `v*` tags

Pin the digest in production.

## Building an image

`.ko.yaml` builds `./cmd/server` with [ko](https://ko.build) on a distroless,
non-root base image. Build the web app first, because it is embedded into the
binary:

```sh
cd web && npm ci && npm run build && cd ..
KO_DOCKER_REPO=registry.example.com/ai-chat \
  ko build ./cmd/server --bare --platform linux/amd64,linux/arm64
```

Any other way of building a static binary works too (`make build`).

## Runtime settings

- **Replicas:** one replica is enough. Rolling updates with `maxSurge: 1` and
  `maxUnavailable: 0` are safe, because streaming leases and additive
  migrations let two versions run side by side.
- **Probes:** `/healthz` for liveness/startup, `/readyz` for readiness.
- **Shutdown:** on SIGTERM readiness fails, running generations get
  `SHUTDOWN_TIMEOUT` (default 60s) to finish, and saving of files created by
  code execution is cancelled 20 seconds before that deadline. Set the
  termination grace period above pre-stop sleep + `SHUTDOWN_TIMEOUT` + about
  10 seconds.
- **Memory:** the default limits fit a container limit of about 320 MiB with
  `GOMEMLIMIT=256MiB`. The byte budgets (`TURN_MAX_BYTES`,
  `BIG_BUFFER_BYTES`) are the real guard against large inputs.
- **Network:** only the proxy should reach the app's port (for example with a
  NetworkPolicy). The app needs outbound access to the model providers, the
  database, the object store and, for connectors, the MCP servers you add.
- **Proxy timeouts:** answers stream over SSE for minutes. Disable response
  buffering for the app and allow long write/idle timeouts (an hour is a safe
  value). The proxy's request body limit must allow your attachment sizes.
- **Secrets:** pass API keys, the database password, S3 credentials and
  `MCP_ENCRYPTION_KEY` through your platform's secret mechanism. If
  `DATABASE_URL` has no password, the standard `PGPASSWORD` variable is used.

## Upgrades and rollbacks

Migrations are additive and run automatically at startup, so upgrading is
just deploying the new version.

Rolling back is safe only as far as the schema allows. In particular:

- Versions older than the share-link migration (`0008`) do not know about
  guest data and may show it to the owner as ordinary conversations.
- Versions older than the credits migration (`0009`) ignore credit limits on
  share links.

Before rolling back past those, disable share links and purge guest data.

## Enabling share links

Share links expose part of the app to the public, so they are off by default
and the server refuses an unsafe configuration. Enable them in this order;
each step can be reverted.

1. Deploy with `SHARE_LINKS=false`.
2. Make every gateway rule in front of the app set the route marker header
   (`ROUTE_HEADER`, default `X-AI-Chat-Route`), overwriting any client value:
   `owner` on the authenticated routes, `public` on the public one.
3. Set `ROUTE_HEADER_REQUIRED=true` and `TRUSTED_PROXIES` (the addresses of
   your reverse proxy) and check that the owner UI still works.
4. Add a public route, without the auth proxy, for `/s/`, `/api/guest/` and
   the static files. It must remove the identity header, set the marker to
   `public`, and should rate-limit.
5. Set `SHARE_LINKS=true`.

To turn sharing off quickly: switch it off in the owner UI (this also stops
running guest generations), then set `SHARE_LINKS=false`, then remove the
public route.

A sketch of the routing with Traefik / Gateway API:

| Path | Auth proxy | Route marker | Identity header |
|---|---|---|---|
| `/s/*`, `/api/guest/*`, static files | no | `public` | removed |
| everything else | yes | `owner` | set by the proxy |

If you publish a public instance, set `PRIVACY_FILE` to an HTML file with your
own privacy policy (served at `/privacy`), for example mounted from a
ConfigMap.

## Enabling app sign-in

App sign-in lets a companion Android app sign in with a Google account. It
requires share links.

1. In Google Cloud, configure an OAuth consent screen (scopes `openid`,
   `email`, `profile`), a **web** client and an **Android** client.
2. Put the web client ID into `APP_GOOGLE_CLIENT_IDS`. It is checked as the
   token's audience.
3. In the owner UI, create a share link for each app user and enter their
   e-mail address.

The server fetches Google's public signing keys from `www.googleapis.com`.
The web app recognises the Android WebView by a user agent ending in
`AIChatApp/<version>` and hands sign-in back to the app through the
`aichat-app://` scheme.
