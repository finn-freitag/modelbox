# modelbox dashboard: API and configuration

The machine-readable contract is [`openapi.yaml`](openapi.yaml) (OpenAPI 3.1; a test fails if a route is missing
from it). This page is the human overview: surfaces, authentication, examples, errors, streaming, MCP and the
dashboard configuration.

## Surfaces

| Prefix | Purpose | Credentials |
|---|---|---|
| `/api/v1/...` | management (web UI, automation) | session cookie + CSRF header, or API key with scope `manage` (owner installer/admin) |
| `/api/v1/models/...` | native per-model inference | API key with scope `inference`, or session cookie + CSRF header (web UI playground) |
| `/v1/...` | OpenAI-compatible inference | API key with scope `inference` |
| `/mcp`, `/mcp/{slug}` | Model Context Protocol (Streamable HTTP) | API key with scope `mcp` |
| `/healthz`, `/api/v1/info` | health, public instance info | none |
| `:7443` (gRPC, mTLS) | node control plane (`Enrollment`, `Control`) | enrollment token / node certificate |

## Authentication

- **Sessions.** `POST /api/v1/auth/login` sets `mbx_session` (HttpOnly, SameSite=Lax, Secure for https public URLs;
  256-bit random, stored as sha256; idle timeout `MODELBOX_SESSION_IDLE`, absolute `MODELBOX_SESSION_MAX_AGE`).
  Every cookie-authenticated POST/PUT/PATCH/DELETE (including login) must send `X-Modelbox-CSRF: 1` and an `Origin`
  (or `Referer`) equal to `MODELBOX_PUBLIC_URL`'s origin, otherwise `403 csrf`. Logins are rate limited per client
  (10 failures / 15 min; IPv6 clients are grouped by /64) and per account (5 / 15 min); `X-Forwarded-For` is
  only honoured from `MODELBOX_TRUSTED_PROXIES`. Passwords: at least 12 characters, argon2id. Request bodies
  must arrive within 30 s (default for every request, also those rejected before routing), 2 min (JSON
  inference, MCP) or 10 min (multipart uploads).
- **Forced password change.** The bootstrap admin (generated password, or one from `MODELBOX_ADMIN_PASSWORD` unless
  `MODELBOX_ADMIN_PASSWORD_MUST_CHANGE=false`) and users whose password an admin reset have
  `must_change_password: true`; until they change it, sessions may only call `auth/me`, `auth/logout` and
  `auth/change-password`.
- **Password changes.** Changing the own password ends the user's other sessions (and their event streams) but
  keeps the current session and the user's API keys. An admin password reset ends all sessions of the user and
  **deletes all of their API keys** (the account may be compromised).
- **API keys** (`mbx_` + 43 base62 chars) are created in the UI (`POST /api/v1/api-keys`, session only, shown once,
  stored as sha256 + 8-char display prefix). Send `Authorization: Bearer mbx_...` or `x-api-key: mbx_...`, never in
  URLs. Scopes: `inference`, `mcp`, `manage` (`manage` needs role installer or admin). Model scope: `all_models` or
  a list of deployment ids. Effective access is evaluated per request: *key model scope ∩ models the owner can use
  right now* (admins: all; others: deployments marked `available_to_all`, granted to them, or created by them).
  Optional expiry and per-key rate limit (requests/minute; default from the `default_rate_limit_per_minute`
  setting, 120 for new installations, which also limits web sessions per user). `model_rate_limits`
  (`{"<deployment id>": requests/minute}`) gives single models their own limit on the same key: it replaces the key's
  general limit for that model (higher or lower) and is counted separately; the other models share the general
  limit. Requests over a limit get HTTP `429 rate_limited` with `Retry-After` (seconds). MCP tool calls report it
  as a tool error (`isError`, HTTP 200) as the MCP specification requires. At most
  `default_concurrency_per_key` (default 4) inference requests per key (web sessions: per user) run at the same
  time, and at most `max_concurrency_per_user` (default 8) across all keys and sessions of a user; more get
  `429 rate_limited`. Non-admins can set a key's rate limits only up to the default and own at most
  `max_api_keys_per_user` keys (default 20, `409` beyond).
  Keys can be **edited** (`PATCH /api/v1/api-keys/{id}`: name, scopes, models, expiry, rate limits; the secret stays)
  and **rotated** (`POST /api/v1/api-keys/{id}/rotate`: new secret shown once, the old one stops working immediately);
  both need an interactive session, own keys or any key for admins.
- **Several nodes per model:** a deployment can be installed on several nodes (`replicas: [{"node_id", "priority"}]` in
  `POST /api/v1/deployments` and `PATCH /api/v1/deployments/{id}`; clients keep using one slug). Priority 1 is used
  first, equal priorities share the load. A request goes to the next priority while the preferred node processes as
  many requests of the model as it can (`num_parallel`), is offline or does not have the model ready yet. On nodes with
  a RAM overcommit ratio above 1 it also does so while other loaded models leave no memory for the model, even if they
  are idle (until `keep_alive` unloads them). If no node has room, the preferred node whose other models are idle
  unloads them. A request that fails because the node is unreachable or out of memory is repeated on the other nodes.
- **Model queue:** each model accepts `num_parallel` + 1 requests at a time on each of its nodes; further requests wait on the
  dashboard and are served round robin between API keys (web sessions: users). At most `max_queue_per_model`
  (default 200) requests wait, each at most `queue_timeout_seconds` (default 300); otherwise `429 rate_limited`
  with `Retry-After`. Raise `OLLAMA_NUM_PARALLEL` on the node for more throughput.
- **Interactive session required** for sensitive account administration: creating users, changing roles,
  setting passwords, re-enabling users, changing settings, creating API keys, creating enrollment tokens and
  changing the own password are
  refused for API keys (`403`, `details.session_required: true`), even for admin keys with scope `manage`.
  A leaked manage key therefore cannot be turned into a persistent interactive account.

Roles: `user` (use granted models, own keys/usage) < `installer` (+ catalog, deployments they create, custom models,
nodes read-only) < `admin` (+ users, nodes, enrollment tokens, settings, audit log, everything).

## Examples

```sh
KEY=mbx_...; BASE=https://modelbox.example.com

# OpenAI-compatible (any OpenAI SDK: base_url=$BASE/v1, api_key=$KEY, model=<deployment slug>)
curl -s $BASE/v1/chat/completions -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "model": "gemma4-e4b", "messages": [{"role": "user", "content": "Summarize: ..."}],
  "temperature": 0.2, "options": {"top_k": 20}, "stream": true, "stream_options": {"include_usage": true}}'

curl -s $BASE/v1/embeddings -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"model": "bge-m3", "input": ["first text", "second text"]}'

curl -s $BASE/v1/audio/transcriptions -H "Authorization: Bearer $KEY" \
  -F model=whisper-base -F file=@meeting.m4a -F language=de -F response_format=srt

# Native API: every driver option via "options" (see GET /api/v1/models/{slug}/schema)
curl -s $BASE/api/v1/models/glm-ocr/ocr -H "Authorization: Bearer $KEY" -F file=@scan.png
curl -s $BASE/api/v1/models/qwen3-4b/chat -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"messages":[{"role":"user","content":"Hi"}],"options":{"think":false,"num_predict":200}}'
```

## Images

```sh
# OpenAI-compatible; the result is base64 in data[0].b64_json
curl -s $BASE/v1/images/generations -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"model": "flux2-klein-4b", "prompt": "a red fox in the snow, photo", "size": "1024x1024"}'
curl -s $BASE/v1/images/edits -H "Authorization: Bearer $KEY" -F model=flux2-klein-4b \
  -F image=@room.png -F prompt='replace the plant with a blue vase'

# Native, in the background: returns a job at once
curl -s $BASE/api/v1/models/flux2-klein-4b/images/edit -H "Authorization: Bearer $KEY" -H 'Prefer: respond-async' \
  -F image=@room.png -F mask=@mask.png -F keep_unmasked=true -F prompt='a blue vase' -F 'options={"seed":7}'
curl -s $BASE/api/v1/jobs/$JOB -H "Authorization: Bearer $KEY"              # status, progress, result
curl -s -X DELETE $BASE/api/v1/jobs/$JOB -H "Authorization: Bearer $KEY"    # cancel, or delete the result

# Enlarge, cut out, split into layers (native API only)
curl -s $BASE/api/v1/models/real-esrgan-x4plus/images/upscale -H "Authorization: Bearer $KEY" -F image=@photo.jpg -F 'options={"scale":2}'
curl -s $BASE/api/v1/models/isnet/images/cutout -H "Authorization: Bearer $KEY" -F image=@photo.jpg
curl -s $BASE/api/v1/models/qwen-image-layered/images/layers -H "Authorization: Bearer $KEY" -H 'Prefer: respond-async' -F image=@poster.png
```

- **Masks.** Native API and MCP: white = redraw, black = keep. `/v1/images/edits`: transparent = redraw, as OpenAI
  defines it. Models also change the kept areas a little; `keep_unmasked` (native API; default in MCP and the web UI)
  copies them from the original, at the original's size.
- **Several images** in an edit: the first one is changed, up to three more are references ("the person from image 1
  wearing the jacket from image 2").
- **Size.** Rounded to multiples of 16. An edit keeps the size of its first image unless `width`/`height` (`size`)
  are set. `max_megapixels` of the deployment limits both: larger inputs are scaled down, larger requested sizes
  are an error. It is a deployment-level option, because big images need much more memory.
- **Input** PNG, JPEG or WebP up to 16 megapixels and `max_binary_input_bytes`. Photos that the
  camera stored sideways (EXIF orientation) are turned upright first.
- **Upscaling.** `scale` is the factor; the result must fit into `max_megapixels`. Real-ESRGAN stays close to the
  original; Kandinsky draws new detail, more of it with a higher `creativity`. Transparent images stay transparent (PNG).
- **Cut-outs** are PNGs with transparency in the size of the input. With `mask_only` the result is the mask (white =
  object): pass it as `mask` to an edit to change the object. The model finds the main subject by itself.
- **Layers** come as transparent PNGs of the same size, the background first; stacked they give the whole image.
- **Time.** On a CPU an image takes minutes, and a node works on one image request at a time. A normal request fails
  after `MODELBOX_INFERENCE_TIMEOUT`; a background job may take 30 minutes including the time in the queue. Closing
  the connection or deleting the job stops the work on the node.
- **Jobs** belong to the API key (web session: to the user) that started them, count against its concurrency limit
  until they end, and are kept in memory: results for 10 minutes and at most 128 MB in total, oldest first out. A
  restart of the dashboard loses them.
- **Labelling.** PNG and JPEG results carry XMP metadata (IPTC `DigitalSourceType`) that says they were made or
  changed by AI. The prompt is not stored in the image. WebP results and cut-outs are not labelled: a
  cut-out only removes parts of the image.

## Options

Each deployment accepts the driver's options (ollama: `num_ctx`, `num_predict`, `temperature`, `top_k`, `top_p`,
`min_p`, `repeat_penalty`, `seed`, `stop`, `keep_alive`, `think`, `format`, ...; whisper.cpp: `language`,
`translate`, `temperature`, `beam_size`, `best_of`, `prompt`, `response_format`, ...; stable-diffusion.cpp: `width`, `height`, `n`, `steps`,
`cfg_scale`, `negative_prompt`, `seed`, `strength`, `output_format`, ...). Merge order: template
defaults → deployment defaults → request `options`. Bounds = schema ∩ template limits ∩ deployment limits ∩ node
ceilings (e.g. `num_thread` ≤ the node's `cpu_threads`). Request values outside the bounds, options that do not apply
to the endpoint, unknown options (the error lists the allowed ones) and changes to `fixed` options are rejected with
`400 invalid_option`; inherited defaults are clamped. `GET /api/v1/models/{slug}/schema` returns the JSON Schema with
the effective defaults and bounds of what a caller may send.

**Deployment-level options.** Options that affect every user of a deployment – the load-time options `num_ctx`,
`num_batch`, `num_gpu`, `main_gpu`, `num_thread`, `use_mmap` (changing them reloads the model) and `keep_alive`
(holds memory) – are set by the deployment defaults. A request may only repeat their effective value (shown as
`const` in the schema); any other value is `400 invalid_option`. An installer can let callers change one per
request by setting `"adjustable": true` in the deployment limits, e.g.
`"limits": {"num_ctx": {"max": 16384, "adjustable": true}}` (deploy dialog: *Limits → Per request*). Adjustable
values must stay within min/max; an adjustable `num_ctx` is additionally capped by a node-derived ceiling
((node memory budget − model RAM requirement) / 128 KiB per token, at least 2048), and `keep_alive` can never be
negative ("forever") in a request; without an explicit `max` an adjustable `keep_alive` is capped at 24 h. Catalog templates cannot mark options adjustable. On `/v1` the usual OpenAI fields map to these options (`max_tokens` →
`num_predict`, `response_format` → `format`, `reasoning_effort` → `think`, ...), plus an `options` object.
`reasoning_effort: "none"` turns thinking off; `low`/`medium`/`high` are passed on as levels, but only models with
effort levels (e.g. gpt-oss) honour them. Most thinking models (Gemma 4, Qwen 3, ...) treat any level as full
thinking, which on CPU can take several times longer, so send `none` when you do not need the reasoning.

OCR: the template's fixed prompt (e.g. GLM-OCR `Text Recognition:`) is sent as the **user** message text with the
image (raw-template OCR models ignore system messages); custom prompts are only accepted for models without one.
PDF input is not supported in v1 (render pages to PNG/JPEG first).

## Errors

- `/api/v1` and `/mcp`: `{"error": "<message>", "code": "<code>", "request_id": "...", "details": {...}}`.
- `/v1`: `{"error": {"message", "type", "param", "code"}}` (OpenAI envelope, same `code` values).
- Codes: `unauthorized` 401, `forbidden` 403, `csrf` 403, `not_found` 404, `validation` 400, `invalid_option` 400,
  `conflict` 409, `no_capacity` 409 (`details.reasons` per node), `payload_too_large` 413,
  `unsupported_media_type` 415, `rate_limited` 429 (+ `Retry-After`), `upstream_error` 502, `unavailable` 503
  (+ `Retry-After`; deployment not ready, node offline/revoked/unreachable), `upstream_timeout` 504, `internal` 500
  (details only in the server log, correlate via `X-Request-Id`). Models the key cannot use are `404`; a valid key
  without the surface's scope gets `403` (on `/mcp`: `403 insufficient_scope`).

## Streaming

- `/v1` with `stream: true`: `text/event-stream`, `data: <chunk>` per token batch (flushed immediately), `: ping`
  comments every 15 s, final `data: [DONE]`; with `stream_options.include_usage` a usage chunk with empty `choices`
  precedes it. A failure after the stream started is sent as `data: {"error": {...}}` and the stream ends without
  `[DONE]`. Tool calls arrive as complete `delta.tool_calls` entries.
- Native API with `stream: true`: `application/x-ndjson`, one object per line, final line `done: true` with `usage`
  and `timings`, or `{"error", "code"}`.
- Closing the connection cancels generation on the node. Reverse proxies must not buffer (`X-Accel-Buffering: no` is
  set; Caddy: `flush_interval -1`).
- `GET /api/v1/events` (session or manage key): SSE `deployment` (deployment object as the caller sees it),
  `deployment.deleted`, `node`, `node.deleted`, `catalog`, `hello`; `: ping` every 15 s. The credential is
  re-validated on every ping and the stream closes as soon as access is revoked (logout, password change, role
  change, user disabled/deleted, key deleted/expired). At most 8 concurrent streams per user (`429`).

## MCP

`/mcp/{slug}` exposes one model's tools (`chat`, `complete`, `embed`, `similarity`, `ocr`, `transcribe`,
`generate_image`, `edit_image`, `upscale_image`, `remove_background`, `split_layers` according to its capabilities); `/mcp` exposes the same tools with a `model` argument plus `list_models`. Stateless Streamable
HTTP served by the official Go SDK (protocol 2026-07-28 and older versions). Each tool's `options` property carries
the adjustable options. Binary inputs are base64 (cap: setting `max_binary_input_bytes`, default 10 MiB); `url`
inputs exist only when an admin enables `allow_url_fetch` (https, public addresses only). Foreign `Origin` → 403.

Client configuration example:

```json
{ "mcpServers": { "modelbox": { "type": "http", "url": "https://modelbox.example.com/mcp",
  "headers": { "Authorization": "Bearer mbx_..." } } } }
```

## Configuration

The dashboard is configured only through environment variables; runtime settings (custom models, URL fetch,
binary size cap, default rate and concurrency limits) are edited by admins in the UI (`/api/v1/settings`,
interactive session only).

| Variable | Default | Description |
|---|---|---|
| `MODELBOX_DATABASE_URL` | – (required) | PostgreSQL URL, e.g. `postgres://modelbox:pw@postgres:5432/modelbox?sslmode=disable`. |
| `MODELBOX_PUBLIC_URL` | `http://localhost:8080` | External URL (Origin/CSRF checks, cookie `Secure`, HSTS, MCP Origin check). |
| `MODELBOX_LISTEN` | `:8080` | HTTP listen address (UI, APIs). Plain HTTP; terminate TLS in a reverse proxy. |
| `MODELBOX_GRPC_LISTEN` | `:7443` | gRPC control plane (TLS 1.3, mTLS for nodes). |
| `MODELBOX_GRPC_ENDPOINT` | `<public host>:<grpc port>` | Endpoint shown to admins for node configuration; its host is added to the gRPC certificate. |
| `MODELBOX_PUBLIC_HOSTS` | – | Extra DNS names / IPs (comma-separated) for the gRPC server certificate (identity is checked by CA + CN/URI, hosts are informational). |
| `MODELBOX_DATA_DIR` | `/data` | Persistent data; the CA lives in `<data>/pki` (`ca.pem`, `ca-key.pem`, 0600). **Back it up**: losing it requires re-enrolling all nodes. |
| `MODELBOX_ADMIN_EMAIL` | `admin@localhost` | First admin (only when no user exists). |
| `MODELBOX_ADMIN_PASSWORD` | – | First admin password (≥ 12 chars), only used on the first start: remove it from the environment afterwards. If empty, a random password is printed once to stderr. Either way it must be changed at first login (see next row). |
| `MODELBOX_ADMIN_PASSWORD_MUST_CHANGE` | `true` | `false` lets a password from `MODELBOX_ADMIN_PASSWORD` be used without a forced change (automation). Generated passwords must always be changed. |
| `MODELBOX_TRUSTED_PROXIES` | – | IPs (or CIDRs) whose `X-Forwarded-For` is trusted (client IP for rate limiting and audit). Trust only your reverse proxy's own address (`/32`); a wider range also trusts every other host in it, e.g. the Docker bridge gateway through which published ports are forwarded (the dashboard logs a warning). |
| `MODELBOX_CATALOG_URLS` | – | Extra catalog.json sources (https, comma-separated, later override earlier; validated like the embedded catalog; last good copy kept). |
| `MODELBOX_COOKIE_SECURE` | `auto` | `auto` (Secure if the public URL is https), `true`, `false`. With an `http://` public URL cookies and API keys travel unencrypted: only acceptable on localhost (the dashboard logs a warning). |
| `MODELBOX_SESSION_IDLE` | `24h` | Session idle timeout. |
| `MODELBOX_SESSION_MAX_AGE` | `336h` | Absolute session lifetime. |
| `MODELBOX_MAX_BODY_BYTES` | `1M` | Management request body limit. |
| `MODELBOX_MAX_INFERENCE_BODY_BYTES` | `16M` | JSON inference body limit (base64 images); also the MCP request limit. Requests are decoded in memory (≈ 3× the body size transiently): keep `mem_limit` of the dashboard ≥ concurrent large requests × 3 × this value. |
| `MODELBOX_MAX_UPLOAD_BYTES` | `100M` | Multipart upload limit (audio). |
| `MODELBOX_INFERENCE_TIMEOUT` | `10m` | Maximum duration of one inference request. |
| `MODELBOX_BOOTSTRAP_ENROLL_TOKEN` | – | Pre-shared secret (32 random bytes, unpadded base64url, 43 chars) registered once as a single-use, 24 h enrollment token for a co-located node (all-in-one compose). |
| `MODELBOX_BOOTSTRAP_ENROLL_TOKEN_FILE` | – | Where the full bootstrap token (`mbx1.<fingerprint>.<secret>`) is written (0600) for the local node. |
| `MODELBOX_DB_CONNECT_TIMEOUT` | `60s` | How long to wait for PostgreSQL at start. |
| `MODELBOX_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. |
| `MODELBOX_LOG_FORMAT` | `text` | `text` or `json`. |

Sizes accept `K`/`M`/`G` (binary) suffixes, durations Go syntax (`90s`, `12h`).

## Operational notes

- Single instance: login/key rate and concurrency limits, node sessions and the SSE broker are in memory.
- The HTTP server has no global read/write timeout (responses stream for minutes); headers must arrive within
  10 s and bodies within the per-route deadlines above. Limit concurrent connections per client at the reverse
  proxy if you expect hostile clients.
- The dashboard re-issues its gRPC server and inference client certificates at start and daily (1-year validity);
  node certificates (90 days) renew automatically over the control stream; the previous node certificate stays
  valid for 10 minutes after a renewal.
- Revocation (`POST /api/v1/nodes/{id}/revoke`) disconnects the node immediately, is re-checked on every control
  stream ping (30 s) and enforced on every inference request (certificate serial of the serving connection vs.
  database). Re-enroll a revoked node with an enrollment token created with its `node_id` (keeps its deployments).
- A node's `advertise_url` is fixed at enrollment: a Hello with a different URL is rejected (`FailedPrecondition`,
  audit `node.advertise_url_rejected`). To move a node, re-enroll it with a token bound to its `node_id`.
- Node certificates are renewed only within 30 days (+1 day slack) of expiry and at most once per hour.
- Usage is aggregated in memory and flushed every 30 s (and at shutdown) to hourly rows.
- `modelbox-dashboard healthcheck` probes `/healthz` (database ping) for container health checks;
  `modelbox-dashboard version` prints the version.
