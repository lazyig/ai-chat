# Attachments, thinking, tools and code execution

English | [한국어](ko/multimodal-design.md)

This document describes how ai-chat handles everything beyond plain text:
attachments, thinking and effort, web search and fetch, code execution and
the files it creates. Code comments refer to it as the multimodal design.

## Attachments

### Types and limits

| Kind | Formats | Default limit | Notes |
|---|---|---|---|
| Image | PNG, JPEG, WebP, GIF | 10 MiB | Resized in the browser to 2000 px on the long side before upload (GIF becomes a PNG of the first frame). The server reads only image headers and enforces 8000 px per side and 25 megapixels; it never decodes pixels. |
| PDF | PDF | 32 MiB | |
| Text | CSV, TSV, TXT, MD, JSON(L), XML, YAML, LOG, HTML and source code | 2 MiB | Accepted as UTF-8, UTF-8 with BOM or UTF-16 with BOM, normalised to UTF-8. NUL bytes and other encodings are rejected. Always served as `text/plain`. |
| Office | XLSX, XLS, DOCX, PPTX | 32 MiB | Usable only with code execution. OOXML files are checked by reading the central directory and `[Content_Types].xml`. |

A message carries at most 10 attachments and 64 MiB in total. The whole store
has a quota (`ATTACH_QUOTA_BYTES`). All limits are configurable; see
[configuration.md](configuration.md#attachments).

### Upload and storage

- `POST /api/attachments?name=...` with the raw file as the body, a
  `Content-Length`, the declared `Content-Type` and the header
  `X-AI-Chat-Upload: 1` (which forces a CORS preflight that the server never
  answers, so cross-site uploads are impossible).
- The content is checked against the declared type with magic bytes. A
  mismatch, an empty file, a bad encoding or oversize input is rejected with
  a machine-readable `detail.reason`.
- Uploads must finish within a deadline proportional to their size.
- Objects go to an S3-compatible bucket with single PUTs (no multipart), so
  memory use does not grow with file size.
- Uploads that are never sent in a message are collected after
  `ATTACH_UNBOUND_TTL`. Deletions go through a queue and are retried. A weekly
  reconcile compares the bucket with the database.
- `GET /api/attachments/{id}` supports Range requests and is served with
  `nosniff`, `Content-Security-Policy: default-src 'none'; sandbox` and
  `Cross-Origin-Resource-Policy: same-origin`. Only verified raster images are
  served inline; everything else is a download. If the object has disappeared
  from the store, the answer is 410.

### Sending attachments to models

Each model advertises what it accepts (`caps` in `GET /api/models`). The
history builder sends what the model supports and replaces the rest with a
short text placeholder that names the file and the reason.

- **Claude:** Anthropic Files API (cached per attachment and key, re-uploaded
  shortly before expiry). Text files are sent as document blocks. With code
  execution on, files are also uploaded into the code execution container;
  text files above `ATTACH_TEXT_CONTEXT_MAX_BYTES` and Office files go only
  into the container.
- **Gemini (AI Studio):** Gemini Files API, waiting until the file is active.
  Text files are sent as text parts, which also become input files in the code
  execution sandbox.
- **Gemini (Agent Platform):** inline data, bounded per request.
- **OpenAI-compatible:** images as data URLs for models listed in
  `vision_models`; text files as `<file name="...">` text parts; PDFs are
  not sent.

Per-request budgets limit the number and size of media and text sent, so an
old conversation with many files cannot exceed provider limits. Files of the
current message are never dropped silently: if they cannot be sent the turn
fails or a `notice` event says so.

## Thinking and effort

Both are per-conversation settings.

- **Show thinking:** Claude uses adaptive thinking with summarised display;
  Gemini returns thought summaries. Thinking parts are shown collapsed after
  the answer starts. Without the setting, Claude gets no thinking parameter
  and Gemini thoughts are hidden.
- **Effort:** the app levels `low`, `medium`, `high` and `max` map to
  Claude's `output_config.effort`, Gemini 3's `thinkingLevel` or Gemini 2.5's
  `thinkingBudget`. When a model applies a different level, a
  `notice{tools_effective}` event tells the UI.
- If a model rejects these parameters, the request is retried once without
  them and the result is remembered for an hour.

## Web search and fetch

- **Claude:** server-side `web_search` and `web_fetch` tools, limited per
  answer by `WEB_SEARCH_MAX_USES` and `WEB_FETCH_MAX_USES`. Server tool loops
  that pause more than `PAUSE_TURN_MAX` times end the answer with a notice.
- **Gemini:** Google Search grounding with citations. Google's "Search
  Suggestions" HTML is served from
  `GET /api/messages/{id}/search-suggestion` with its own strict CSP (no
  scripts, no same-origin) and shown in a sandboxed iframe.
- The UI shows the queries and a list of sources. The server never fetches
  source URLs itself, so there is no SSRF path, and source links are limited
  to `http`/`https`.
- Fetching pages lets the model act on untrusted content. Web fetch is
  therefore a separate opt-in.

## Code execution

- **Claude:** the code execution tool (bash and file editing). The container
  is reused across turns of a conversation and recreated when it expires.
- **Gemini:** the `code_execution` tool (Python).
- Each step is shown as a code card with stdout, stderr and the exit code.
- Files created by code execution (downloaded from the Anthropic Files API,
  or inline images from Gemini) are stored as `generated` attachments.
  Images can be reused as attachments in the next message.
- Saving those files happens after the model finishes, within
  `FINALIZE_TIMEOUT`; the stream lease is kept alive meanwhile. Files that
  could not be saved are reported on the card.

## Connectors and client tools

Remote MCP tools are exposed to every provider through two functions,
`mcp_search_tools` and `mcp_call_tool`. See the
[README](../README.md#connectors-mcp). Calls in "ask" mode wait for the
owner's approval for up to 10 minutes. A turn may make at most 25 tool round
trips. Guests never get connectors.

## Native audio and video inputs

The OpenAI Responses adapter can accept native recordings on GPT-6.3 Astra
only. Supported audio containers are WAV, MP3, M4A, audio WebM, and Ogg;
video uploads use MP4. Raw PCM needs sample-rate metadata and is not
accepted. The media limit is `ATTACH_FILE_MAX_BYTES` (default 32 MiB), capped
at 32 MiB, and the existing per-message and storage limits also apply.
The browser rejects audio longer than 20 minutes when its duration metadata
is readily available, without decoding or transcoding the recording. Uploads
check container signatures but do not decode recordings on the app server.
The OpenAI adapter caps each attachment at 32 MiB, matching the default app
file limit. OpenAI validates codecs and duration (including recordings
whose duration the browser could not read), and the aggregate decoded audio budget (64 MiB, including audio
read from video). A short compressed upload can still exceed the decoded
budget; split it into shorter clips or start a new conversation. See the
[OpenAI audio](https://developers.openai.com/api/docs/guides/audio-understanding)
and [video](https://developers.openai.com/api/docs/guides/tools-video-understanding)
guides. Audio and video are only served as authenticated downloads and are
not available to guests.

## Streaming protocol

A turn request (`send`, `regenerate`, `edit`) answers with SSE events:

- `message`: the conversation, user and assistant message metadata;
- `delta`: text appended to the answer;
- `part_start`, `part_delta`, `part_end`: structured parts (thinking, tool
  calls, code, code results, sources);
- `file`: a generated file was saved;
- `notice`: `attachments_omitted`, `tools_effective`, `pause_limit`,
  `files_failed`;
- `usage`, then `done` or `error`.

`done` is sent only after the final state is in the database. Errors carry a
`kind` (`context_too_long`, `auth`, `rate_limit`, `overloaded`, `timeout`,
`output_too_large`, `output_limit`, `thinking_only`, `empty`, ...) that the UI
uses to choose a message, and the same kind is stored with the message.

## Memory bounds

Large data is never held without a budget: one turn's accumulated parts are
limited by `TURN_MAX_BYTES`, and large buffers across the process (inline
attachments, tool results, provider frames) draw from `BIG_BUFFER_BYTES`.
Upstream SSE events have size limits too. Requests that would exceed a
budget fail cleanly instead of growing memory.
