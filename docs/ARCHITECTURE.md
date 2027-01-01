# modelbox — Architecture & Implementation Spec (v1)

Self-hosted local AI models for office tools and assistants. A **dashboard** (unified API gateway, MCP
endpoint, web UI, scheduler) manages **nodes** that run models through **AI drivers** (Ollama,
whisper.cpp). modelbox follows a dashboard / node-agent architecture: a central dashboard holds the desired
state, node agents dial out to it and reconcile. Driver/model facts: `docs/research/drivers.md`.

This document is the **contract** between components. If you must deviate, update this file in the same change.

## 0. Repo layout (monorepo, Go module `github.com/finn-freitag/modelbox`)

```
cmd/modelbox-dashboard/   main for dashboard
cmd/modelbox-node/        main for node agent
cmd/catalog-gen/          builds templates/catalog.json from templates/*.yaml, -check mode
internal/proto/           .proto + generated Go code (committed; `make proto` regenerates)
internal/pki/             CA, CSR signing, cert helpers, enrollment token format
internal/catalog/         template schema, loader, validator (shared by dashboard + catalog-gen)
internal/dashboard/...    dashboard packages (api, auth, store, gateway, mcp, nodesrv, scheduler, audit)
internal/node/...         agent packages (agent core, reconciler, proxy, state, config)
internal/drivers/         driver interface + ollama/, whispercpp/, sdcpp/, rembg/ implementations
internal/imageapi/        format of image jobs between dashboard and node
internal/imgproc/         image decoding, scaling, masks, compositing, AI label
internal/fsutil/          small shared helpers (atomic file writes)
web/                      React 19 + Vite + TypeScript UI, embedded via go:embed (web/dist)
templates/                one YAML per model template + generated catalog.json (also embedded)
deploy/                   docker-compose files (dashboard, node, GPU overlays), Caddy example
docs/                     ARCHITECTURE.md, SECURITY.md, API.md (OpenAPI in docs/openapi.yaml), research/
```

Go 1.27 (toolchain installed at /usr/local/go). Prefer stdlib (`net/http` with Go 1.22+ routing patterns,
`log/slog`). Allowed deps (reputable only): `jackc/pgx/v5`, `google.golang.org/grpc`, `google.golang.org/protobuf`,
`golang.org/x/crypto` (bcrypt/argon2), `github.com/modelcontextprotocol/go-sdk` (v1.9.x), `gopkg.in/yaml.v3`,
`github.com/golang-migrate/migrate/v4` OR embedded SQL migrations with own tiny runner (preferred: own runner).
Do not add other deps without strong reason.

## 1. Components & network

```
 clients (apps, AI agents) ──HTTPS──▶ DASHBOARD :8080 (behind TLS reverse proxy, e.g. Caddy)
                                       │  web UI, /api/v1 (mgmt), /v1 (OpenAI compat), /mcp
                                       │  Postgres (internal docker network only)
                                       │
       gRPC control stream (mTLS) ◀────┤:7443   node DIALS dashboard (works behind NAT)
                                       │
       inference HTTP/2 (mTLS) ────────┘──────▶ NODE :7444  (dashboard dials node)
                                                  │ reverse proxy, path allowlist per driver
                                                  ├──▶ ollama:11434     (internal docker net only)
                                                  └──▶ whisper:8080      (internal docker net only)
```

- **Control plane**: dashboard / node-agent model. Node dials `dashboard:7443`, bidi gRPC stream, mTLS. Dashboard holds
  desired state (deployments per node), agent holds actual state. Hello → Welcome(full desired list, revision)
  → incremental Apply/Remove with monotonic revision. Agent reports DeploymentStatus (incl. pull progress)
  and Heartbeat (every 15s: resource usage, loaded models, driver health). Ping 30s, offline after 60s.
  One session per node; reconnect backoff 1s→30s with jitter.
- **Data plane (inference)**: dashboard → node `https://<node advertise addr>:7444` with HTTP/2, mTLS.
  The dashboard uses a client cert with CN=`dashboard` issued by the modelbox CA; the node only accepts that
  CN and pins the CA. Node server cert CN=node UUID, SAN = advertised host(s); dashboard verifies against CA
  and expected node UUID. The node advertises its inference address in Hello (`advertise_url` in node.yaml;
  default: detected IP). Rationale: zero-copy streaming, real HTTP semantics, no multiplexing over control stream.
  (Future: tunnel over control stream for NAT'd nodes — out of scope v1, document it.)
- Node proxy path format: `/d/{driver}/{upstream path}`. Only allowlisted upstream paths per driver are
  forwarded (ollama: `/api/chat`, `/api/generate`, `/api/embed` – exactly what the gateway calls; whispercpp:
  `/inference`). Model management endpoints (pull/delete/load)
  are NEVER reachable through the proxy — only the agent itself calls them, on control-plane commands.
  Request body limit configurable (default 64 MiB), per-request timeout, client disconnect cancels upstream.
- Driver containers (ollama, whisper) live on an internal docker network with the agent; no published ports,
  `internal: true` network where possible (ollama needs egress for pulls → separate egress network only for ollama
  model pulls is acceptable; document trade-off). **No Docker socket is mounted anywhere.**

## 2. Enrollment & PKI (internal/pki)

- Dashboard creates CA on first start in `/data/pki` (ECDSA P-256, 10-year validity, key file 0600).
  Fresh gRPC + inference-client certs issued at each start (dashboard server cert SANs from `MODELBOX_PUBLIC_HOSTS`).
- Enrollment token: `mbx1.<base64url sha256(CA cert DER)>.<32-byte random base64url>`; only sha256(secret) stored;
  single use; default expiry 24h; created by admins in UI (shown once).
- Enroll RPC (unauthenticated TLS, server cert verified by pinned CA fingerprint from token): agent generates
  P-256 key locally, sends CSR + token. Dashboard **atomically** consumes token
  (`UPDATE enroll_tokens SET used_at=now() WHERE hash=$1 AND used_at IS NULL AND expires_at>now() RETURNING ...`),
  creates node row, signs cert (CN=node UUID, 90-day validity, ExtKeyUsage client+server, SAN from CSR validated
  against advertised host). Agent stores key/cert/ca in its data dir (0600).
- Automatic renewal over the control stream when <30 days remain (RenewRequest with new CSR). As built the dashboard
  refuses renewals of certificates with more than 31 days left and more than one renewal per hour.
- Revocation: current cert serial stored per node and checked on every connect AND on every inference call
  (dashboard side) — "revoke/re-enroll" disconnects immediately.

Implementation notes (as built in `internal/pki`):
- Identities are CN **and** URI SAN: dashboard gRPC server `CN=modelbox-dashboard` + `urn:modelbox:dashboard` (serverAuth);
  dashboard inference client `CN=dashboard` + `urn:modelbox:dashboard-client` (clientAuth); node `CN=<uuid>` +
  `urn:modelbox:node:<uuid>` (clientAuth+serverAuth). CSRs may only carry DNS/IP SANs, each must be in the allowed host
  list (host of `advertise_url`); the dashboard sets CN and URI. Node keys must be ECDSA P-256.
- Host names are never used for identity: agent→dashboard checks the pinned CA + dashboard identity, dashboard→node checks
  CA + expected node UUID (advertise address changes do not break TLS). TLS 1.3 minimum everywhere.
- Dashboard server/client certs are valid 1 year; the dashboard re-issues them at start and should rotate them via
  `pki.CertStore` (e.g. daily) if it runs longer. CA files `ca.pem`/`ca-key.pem`, node files `node-key.pem`/`node.pem`/`ca.pem`, all 0600.
- Token fingerprint and secret are unpadded base64url; the stored token hash is lowercase hex sha256 of the secret string
  (`pki.TokenHash`, also usable for API keys/sessions). Revocation compares `pki.SerialString(serial)` (lowercase hex).
- gRPC server uses `VerifyClientCertIfGiven`: a presented cert must chain to the CA and be a node identity (handshake fails
  otherwise); every Control RPC calls `pki.NodeIdentityFromState` and rejects `ErrNoClientCert` and revoked serials. The
  serial is checked again right after the session is registered (closes the race with a concurrent revoke) and on every
  ping tick; `RevokeNode` closes the session.
- The node's `advertise_url` is fixed at enrollment (validated: https, host[:port], nothing else). A Hello with a
  different URL is rejected with `FailedPrecondition` (audited once per value); moving a node = re-enrollment with a
  token bound to its `node_id`.

## 3. gRPC protocol (internal/proto/modelbox/v1/node.proto)

Services: `Enrollment.Enroll(EnrollRequest) returns (EnrollResponse)`; `Control.Connect(stream AgentMessage) returns (stream DashboardMessage)`.

AgentMessage oneof: `Hello{agent_version, node_id, advertise_url, hardware{cpu_cores, ram_bytes, gpus[{vendor,name,vram_bytes}], disk_free_bytes}, drivers[{name, version, healthy, capabilities[]}], deployments[actual state], last_revision}`,
`DeploymentStatus{deployment_id, phase(PENDING|PULLING|READY|FAILED|REMOVING), progress_bytes, total_bytes, message}`,
`Heartbeat{ram_used_bytes, vram_used_bytes, loaded_models[{driver, model, size_bytes, vram_bytes, expires_at}], driver health}`,
`RenewRequest{csr}`, `Pong`.

DashboardMessage oneof: `Welcome{revision, limits, deployments[]}`, `Apply{revision, deployment}`, `Remove{revision, deployment_id}`,
`SetLimits{limits}`, `RenewResponse{cert}`, `Ping`.

`Deployment{id, driver, model_ref (driver-specific, e.g. "gemma4:e4b" or whisper file spec {url, sha256, filename}), load_params (map / struct: num_ctx, num_gpu, keep_alive, ...)}`.
`Limits{max_ram_bytes, max_vram_bytes, max_disk_bytes, max_loaded_models, num_parallel, cpu_threads}`.

Dashboard input bounds (as built): agent messages ≤ 1 MiB, ≤ 20 messages/s per stream (burst 200, then the stream is
dropped), ≤ 16 GPUs and non-negative byte counts ≤ 1 PiB stored, strings truncated at UTF-8 boundaries. Control
stream connects are limited per node id (60/min, burst 5) right after the certificate check, before any DB work.
`Hello.last_revision` ahead of the stored revision is applied with one `UPDATE ... SET revision = GREATEST(revision, $2)+1`;
values beyond `MaxInt64` or more than 1,000,000 ahead are ignored (the Welcome is authoritative for the agent).

As built (see comments in `node.proto`): `EnrollRequest{token (full), csr (DER), advertise_url, hostname, agent_version}` →
`EnrollResponse{node_id, certificate, ca_certificate}` (DER). Additions to the list above: `Hello.ceilings` (node.yaml hard
limits) and `Hello.hostname`; `Heartbeat.disk_used_bytes/disk_free_bytes`; `DeploymentPhase` adds `REMOVED` (removal
finished, or Remove for an unknown id — the dashboard deletes the row on it); `DeploymentStatus.revision`;
`Deployment{..., template_id, slug, revision, requirements{ram,vram,disk bytes}}`; `ModelRef` is a oneof
`ollama{name,digest}` / `file{url,sha256,filename}`; `LoadParams` has optional `num_ctx, num_gpu, num_thread, num_batch,
keep_alive, use_mmap, main_gpu` + `map<string,string> extra` (values via `options.FormatValue`/`ParseStrings`);
`Ping/Pong{nonce}`; `RenewResponse{certificate, ca_certificate, error}`. Limits/size fields are int64 bytes, 0 = unset.

## 4. Resources & scheduling

- Node reports detected hardware. node.yaml may set **hard ceilings** (`limits:` ram/vram/disk/cpu with units like `16G`).
- Admins set **effective limits** per node in the dashboard (≤ ceilings; validated). Pushed via SetLimits.
  Agent maps them to driver behaviour: ollama `OLLAMA_MAX_LOADED_MODELS`, `OLLAMA_NUM_PARALLEL`, keep_alive,
  num_thread, and it refuses Apply if disk budget exceeded. (Ollama env vars require container restart; since the
  agent cannot restart containers, those env values come from node compose `.env`; the dashboard limits are
  enforced by scheduler + per-request options (num_ctx caps, num_thread) + agent admission control. Document this.)
- Scheduler (pure, unit-tested, in `internal/dashboard/scheduler`): template declares `requirements{ram_bytes, vram_bytes (optional), disk_bytes, capabilities}`;
  pick healthy node with matching driver + enough free budget (limits − sum of reservations of deployments on node),
  prefer GPU nodes when template `prefers_gpu`, otherwise most free RAM. Explicit node choice allowed for installers.
  Rejections return human-readable reasons.
- **RAM overcommit** (as built): reservations on a node may add up to `ram_overcommit` × its RAM budget (node limit
  `limits.ram_overcommit`, dashboard-only and never pushed to the agent; else setting `default_ram_overcommit`,
  default 1 = none, max 4). Every single deployment must still fit into the RAM budget alone; VRAM and disk are
  never overcommitted. Rationale: drivers unload idle models (keep_alive, `OLLAMA_MAX_LOADED_MODELS`), so the sum of
  all installed models rarely needs to be resident at once; a request for a model that does not fit next to the
  loaded ones moves to another node of the deployment (§7 "Node selection") or waits until the driver unloaded others
  (first-token latency includes the load). The node view reports
  `ram_overcommit` and `schedulable_ram_bytes`. `num_ctx` request ceilings use the real RAM budget.
- **Replicas** (as built): a deployment (one slug, one set of defaults, limits and grants) is installed on one or more
  nodes, table `deployment_replicas(deployment_id, node_id, priority, revision, deleting, status…)`. Priority 1–100,
  1 = preferred, equal values share the load. The scheduler picks a node only if none is given (always one);
  explicitly chosen nodes must all fit. Each replica reserves its resources on its node and has its own desired
  revision and status, so the node protocol is unchanged (the deployment id is unique per node). A removed replica
  keeps its row (and reservation) until the node confirms; deleting a node drops its replicas and only deployments
  without another node. Migration 0004 moved the placement out of `deployments`: older dashboard versions cannot use
  the database afterwards.

## 5. Model templates / catalog (internal/catalog, templates/)

One YAML per template, e.g. `templates/gemma4-e4b.yaml`:
```yaml
id: gemma4-e4b
name: Gemma 4 E4B
vendor: Google
description: ...
license: Apache-2.0
license_url: https://...
capabilities: [chat, vision]          # chat|completion|vision|embeddings|ocr|stt|tools|image-gen|image-edit|image-upscale|image-cutout|image-layers
driver: ollama
model_ref: { name: "gemma4:e4b", digest: "sha256:..." }   # digest optional but preferred (manifest digest)
# whispercpp: model_ref: { url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/<commit>/ggml-base.bin", sha256: "...", filename: ggml-base.bin }  sha256 REQUIRED
# sdcpp: model_ref: { recipe: flux2-klein-4b, files: [{ role: diffusion_model, url: ..., sha256: ..., filename: ..., size: ... }, ...] }
# rembg: like whispercpp; filename is <rembg model>.onnx, e.g. birefnet-general.onnx
requirements: { ram: 6G, disk: 7G, vram: 0, prefers_gpu: true }
defaults: { num_ctx: 8192, temperature: 0.7, keep_alive: 30m }      # driver option names
limits:   { num_ctx: { max: 32768 } }                                 # bounds callers may not exceed
tags: [office, multilingual]
mcp_tools: [chat]                      # which tool set the MCP server exposes; derived from capabilities if absent
system_prompt: ""                      # optional, e.g. for OCR templates (fixed prompt)
```
`catalog-gen` builds `catalog.json` `{schema:1, generated_at, templates:[...]}`; `-check` fails if stale; strict
validation (unknown fields error, sizes parse, whisper sha256 required, URLs https only and host allowlist:
`huggingface.co`, `registry.ollama.ai`). The catalog is **embedded** in the dashboard binary (trusted baseline).
Optional extra sources via `MODELBOX_CATALOG_URLS` (https only; later overrides earlier; last good copy kept;
admin "reload" button). Installers may also deploy a **custom model**: ollama name from `registry.ollama.ai` or
`hf.co/<user>/<repo>[:quant]`, or whisper GGUF/bin URL from huggingface.co with mandatory sha256. Admin setting can
disable custom models. Every deployment row stores a snapshot of its template.

v1 catalog contents (verified facts in drivers.md): gemma4 e2b/e4b/12b/26b/31b, gemma3:270m, qwen3 0.6b/4b/8b,
qwen2.5:0.5b, llama3.2:3b, mistral-small, phi4-mini, granite3.x, smollm2:135m/360m, glm-ocr, deepseek-ocr,
qwen3.5:0.8b (vision), qwen3-embedding:0.6b, bge-m3, nomic-embed-text, all-minilm:22m, granite-embedding:30m,
whisper tiny/base/small/medium/large-v3-turbo (+ .en variants where sensible). Only templates whose facts are verified.

As built (`internal/catalog`, `internal/catalog/options`):
- Sizes use binary units (`512M`, `6G`, `1.5GiB`, plain integers = bytes). In catalog.json/API the requirement fields are
  `ram_bytes`, `vram_bytes`, `disk_bytes` (integers), `prefers_gpu`.
- `limits.<option>` supports `min`, `max` (numeric options; durations in seconds), `fixed: true` (callers may not change
  the default) and – in deployment limits only – `adjustable: true` for deployment-level options (below). whisper filenames must be a single path element ending in `.bin`/`.gguf`. Download URLs: https, exact host
  in the allowlist, no credentials/port/query/fragment. File name of a template must equal `<id>.yaml`.
- Option merge (`options.MergeOptions`): unknown options/types are rejected in every layer; **request** values outside
  effective bounds (schema ∩ deployment limits ∩ node ceilings) are rejected (400), inherited **defaults** are clamped.
  Sentinels meaning "unlimited/auto" (`num_predict` -1/-2, `num_thread` 0, `num_gpu` -1, negative `keep_alive`) are
  rejected/clamped when a limit sets a max; a known backend default violating a bound is injected clamped (e.g. node
  ceiling `num_thread ≤ 4` → `num_thread: 4`). Deployment defaults are validated strictly with `options.ValidateDefaults`.
- **Deployment-level options** (`Spec.DeploymentLevel`: all load-time options – `num_ctx`, `num_batch`, `num_gpu`,
  `main_gpu`, `num_thread`, `use_mmap` – and `keep_alive`) affect every user of a deployment (model reloads, memory). A
  request may only repeat their effective value unless the deployment limits mark them `adjustable` (templates may
  not); then min/max apply plus request-only ceilings (`options.MergeRequest`: `core.RequestCeilings` caps `num_ctx` at
  (node RAM+VRAM budget − model RAM requirement) / 128 KiB, min 2048), and `keep_alive` is never negative. Schemas:
  `options.JSONSchema` (deployment defaults; deployment-level options carry `x-modelbox-deployment-level`) and
  `options.RequestSchema` (per request: non-adjustable deployment-level options are `const`, adjustable ones carry
  `x-modelbox-adjustable`), used by the model schema endpoint and MCP tools. An adjustable duration (`keep_alive`)
  without explicit `max` is capped at 24 h per request.

## 6. Dashboard: users, roles, keys

Roles (enum stored as text with Go-side validation, extensible): `user` < `installer` < `admin`.
- **user**: use models they are granted (grant per user, or model marked "available to all users"); manage own API keys; view own usage.
- **installer**: + browse catalog, deploy/undeploy/edit deployments (params, defaults, limits, grants on deployments they created), custom models.
- **admin**: + users & roles, nodes (enroll tokens, limits, revoke), global settings, audit log, all deployments.

Auth:
- Local accounts, argon2id (as built; bcrypt is not used). First admin created from `MODELBOX_ADMIN_EMAIL` + `MODELBOX_ADMIN_PASSWORD`
  env on first start (or printed one-time random password to log if unset). Password min length 12.
- Web session cookie `mbx_session`: HttpOnly, Secure (configurable for http dev), SameSite=Lax, 256-bit random, only
  sha256 stored, idle+absolute expiry. CSRF: cookie-authenticated unsafe methods require header `X-Modelbox-CSRF: 1`
  AND Origin check against configured public URL.
- Login rate limiting per IP (+ per account), trusted proxy config `MODELBOX_TRUSTED_PROXIES` (CIDRs).
- **API keys**: `mbx_<random 32 bytes base62>`; store sha256 + 8-char prefix for display; shown once. Fields: owner, name,
  scope = list of deployment ids or "all my models", optional expiry, optional rate limit (req/min), last_used_at.
  Effective access = key scope ∩ owner's current grants (re-evaluated per request; role downgrade takes effect immediately).
  Accepted as `Authorization: Bearer mbx_...` (also `x-api-key` header for SDK compat). Never in URLs.
- As built, keys can be edited (`PATCH /api/v1/api-keys/{id}`: name, scopes, models, expiry, rate limit; validated
  against the key owner's role and grants; streams of the key are closed when its access narrowed) and rotated
  (`POST .../rotate`: new secret shown once, the old one stops working at once). Sessions only, own keys or any for admins.
- Audit log table: logins, key create/update/rotate/delete, deploy/undeploy, role changes, node enroll/revoke, settings.
- Usage table: per key + deployment: requests, prompt/completion tokens, errors, latency (aggregated per hour).

## 7. Public inference APIs (all require API key)

Each deployment has a URL-safe unique **slug** (e.g. `gemma4-e4b` or user-chosen `office-assistant`).

1. **OpenAI-compatible** (`/v1`): `GET /v1/models` (only accessible deployments), `POST /v1/chat/completions`,
   `POST /v1/completions`, `POST /v1/embeddings`, `POST /v1/audio/transcriptions`, `POST /v1/audio/translations`.
   `model` = slug. Streaming via SSE (flush per event, `X-Accel-Buffering: no`, keepalive comments, cancel upstream on
   disconnect, `stream_options.include_usage`). Implementation: translate to ollama native `/api/chat` / `/api/generate` /
   `/api/embed` so every ollama option can be passed; NDJSON→SSE conversion. Tool calls / images (vision) / JSON mode /
   `response_format` json_schema supported where ollama supports them.
2. **Native per-model API** (`/api/v1/models/{slug}/...`): `GET .../` (info, capabilities, defaults, limits, parameter schema),
   `POST .../chat`, `POST .../generate`, `POST .../embed`, `POST .../ocr` (image/PDF page upload multipart or base64 → text/markdown
   using the template system prompt), `POST .../transcribe` (multipart audio). **Every** driver option is adjustable per request
   via an `options` object (ollama: num_ctx, num_predict, temperature, top_k, top_p, min_p, typical_p, repeat_last_n,
   repeat_penalty, presence_penalty, frequency_penalty, seed, stop, num_gpu, num_thread, num_batch, mirostat*, keep_alive,
   think, format...; whisper: language, translate, temperature, beam_size, best_of, prompt, response_format, word timestamps...).
   Merge order: template defaults → deployment defaults → request options, then clamp/reject by deployment limits
   (and a server-side denylist e.g. `num_thread` > node limit). Unknown options rejected with 400 listing allowed ones.
   As built, deployment-level options (load-time options, `keep_alive`) are only adjustable per request where the
   deployment allows it (§5 as-built notes).
   `GET .../schema` returns a JSON Schema of allowed options with defaults & bounds (used by UI and docs).
3. **MCP** (go-sdk, Streamable HTTP, stateless where supported): `/mcp/{slug}` exposes tools for that one model
   (chat, complete, embed, similarity, ocr, transcribe — per capability; tool input schemas include the adjustable options).
   `/mcp` (aggregate) exposes the same tools with a `model` argument limited to the key's accessible models + a
   `list_models` tool. Auth via bearer API key (`auth.RequireBearerToken`), Origin validation, request size limits.
   Binary input: base64 field with size cap (default 20 MiB) or `url` only if admin enables fetching (default off, SSRF!).
4. **Request queueing** (as built, `gateway.Queue`): every call to a node waits for one of the deployment's slots on
   that node = effective `num_parallel` of its node (admin limit, else reported ceiling, else 1; whisper.cpp and stable-diffusion.cpp always 1) + 1 (one
   request queued in the backend so it never idles for a network round trip). Waiting happens on the dashboard,
   not in the backend's FIFO: when a slot frees, the waiter whose caller (API key; user for web sessions) runs
   the fewest requests on that model goes next, then the caller served least recently, then arrival order — a batch
   client cannot starve interactive ones. `max_queue_per_model` (default 200) and `queue_timeout_seconds` (default
   300; the inference timeout still applies) bound the queue, both answer `429` with `Retry-After`. The slot is held
   until the response body is closed. In-memory, single dashboard instance. Deployments report
   `load{in_flight, queued}` to installers and admins.
   **Node selection** (as built, same place): among the deployment's ready nodes with a free slot a request takes the
   best state, then the lowest priority number, then the lowest load, then a node that has the model loaded, then the
   one used least recently. States, best first: (1) can start at once; (2) can start after unloading idle other models;
   (3) busy with this model, the request is the next one; (4) memory held by other models that process requests;
   (5) connection lost. Memory is only checked on nodes with an effective RAM overcommit > 1: loaded models (also idle
   ones, until `keep_alive` expires) + this model against the RAM budget (VRAM for models expected on the GPU) and
   `max_loaded_models`. Sizes come from the node's heartbeat (15 s), the dashboard's own requests bridge the gap using
   the template requirements; models used past the dashboard are only seen by heartbeat. It is an estimate: the backend
   has the last word. If a node turns out to be unreachable, not ready or out of memory before it answered, the request
   is repeated on the remaining nodes; after the first response byte there is no retry.
5. Errors: OpenAI-style `{error:{message,type,code}}` on `/v1`; `{error, code}` elsewhere (stable codes, central mapping,
   internal errors hidden + logged with request id). Header `X-Request-Id` on every response.

## 8. Management API (`/api/v1`, session cookie or admin/installer API key with `manage` scope)

auth (login/logout/me/change-password), users (admin), api-keys (own; admin can list/revoke all), catalog (list, get, reload),
deployments (list, create from template or custom, update params/defaults/limits/slug/grants, delete, status+progress via SSE `GET /api/v1/events`),
nodes (list, get, create enroll token, update limits, revoke, delete), settings (admin), audit (admin), usage.
OpenAPI 3.1 in `docs/openapi.yaml` — keep in sync (an integration test must at least check every route is documented).

As built (dashboard: `internal/dashboard/...`, `cmd/modelbox-dashboard`; details in `docs/API.md`, `docs/openapi.yaml`):
- **Passwords**: argon2id (PHC string, m=19 MiB, t=2, p=1), min 12 chars. Bootstrap admin without
  `MODELBOX_ADMIN_PASSWORD` and admin password resets set `must_change_password`; until changed, sessions may only call
  `auth/me`, `auth/logout`, `auth/change-password` (403 with `details.must_change_password`; the UI shows a
  set-new-password screen). Changing the password ends the user's other sessions.
- **API key scopes**: `inference` (`/v1`, `/api/v1/models/...`), `mcp` (`/mcp`), `manage` (management API; owner must be
  installer/admin). A valid key without the needed scope gets 403 (`/mcp`: `insufficient_scope`), unknown/revoked/expired
  keys 401, models outside key scope ∩ owner grants 404.
- **Endpoints beyond §8**: `POST /api/v1/deployments/plan` (dry-run scheduling: candidates with reasons, selected node),
  `GET/POST/DELETE /api/v1/enroll-tokens` (admin; token shown once), `GET /api/v1/catalog/drivers/{driver}/schema`
  (option schema for custom models), `GET /api/v1/info` (public), `GET /healthz`.
- **Re-enrollment**: an enrollment token created with `node_id` re-enrolls that existing (e.g. revoked) node and keeps
  its deployments; tokens without `node_id` create a new node. `MODELBOX_BOOTSTRAP_ENROLL_TOKEN` registers one single-use
  24 h token once (hash remembered, never re-created) for the all-in-one compose.
- **Certificate renewal**: after a renewal the node's previous certificate serial stays valid for 10 minutes (grace for
  in-flight connections), then only the new serial is accepted.
- **whisper file conflicts**: deploying a whisper model whose file name is already used on the target node by another
  deployment with a different sha256 is rejected with 409 `conflict` (the agent would otherwise fail permanently).
  whispercpp reports itself healthy while idle (whisper-server not yet started because no model file exists), otherwise
  the first whisper deployment could never be scheduled.
- **OCR**: images only (PNG/JPEG/WebP via base64 or multipart); no PDF input in v1 — render pages to images first.
- **SSE** (`GET /api/v1/events`): per-subscriber visibility and payload (deployment events carry the subscriber's
  `can_edit`; plain users get the reduced view). The credential is re-validated on every keep-alive (15 s, without
  extending the session) and the fresh principal is used for visibility; core closes streams on logout, password
  change/reset, role change, user disable/delete and key deletion (`events.Broker.Close`). ≤ 8 streams per user.
- **Deployment views for plain users** (REST and SSE): no `node_id`/`node_name`/`replicas`, no creator, `grants` only contains the
  caller's own id.
- **Session-only administration**: API keys (even admin `manage` keys) cannot create users, change roles, set
  passwords, re-enable users, change settings, create keys or change passwords (`403`, `details.session_required`).
- **Password changes**: own change ends other sessions, keeps the current one and API keys; an admin reset ends all
  sessions, deletes the user's API keys and sets `must_change_password`. The bootstrap admin must change the
  password at first login also when it came from `MODELBOX_ADMIN_PASSWORD` (`MODELBOX_ADMIN_PASSWORD_MUST_CHANGE`).
- **Limits**: login limiter per client (IPv6 /64) and account in separate bounded tables (eviction: expired, then
  unlocked, then oldest; never a full reset); request body read deadlines (`httpx.BodyDeadline`: 30 s management/login,
  2 min JSON inference/MCP, 10 min multipart), lifted once the body is read; per-key (sessions: per-user) rate limit
  (setting `default_rate_limit_per_minute`, default 120; `api_keys.model_rate_limits` replaces it for single models,
  each with its own bucket) and concurrency limit (`default_concurrency_per_key`,
  default 4) plus a per-user total (`max_concurrency_per_user`, default 8) on inference and MCP tool calls;
  non-admins may set key rate limits only up to the default and own at most `max_api_keys_per_user` (20) keys.
  A 30 s body read deadline is set for every request before routing (handlers extend it).
- **Enrollment tokens** (incl. re-enrollment) need an interactive admin session. `last_used_at` is recorded for every authenticated key use (batched,
  at most one write per key and minute).
- **Unsupported on `/v1`** (400 unless noted): `n` > 1, `logit_bias`, `tool_choice` objects / `"required"`, remote image
  URLs (send data URLs), token-array or array prompts (`/v1/completions` takes one string, `/v1/embeddings` strings only),
  `/v1/responses`, assistants, files, batches, images, moderations, audio speech (not routed). Unknown request fields
  (e.g. `user`, `echo`, `best_of`) are ignored for SDK compatibility; `options` passes driver options.

## 9. Node agent (cmd/modelbox-node)

- Config `node.yaml` (strict YAML; env overrides `MODELBOX_NODE_*`): `dashboard: host:7443`, `enroll_token` (first run only;
  or `MODELBOX_NODE_ENROLL_TOKEN`), `data_dir`, `listen: :7444`, `advertise_url`, `limits` ceilings,
  `drivers: { ollama: { url: http://ollama:11434 }, whispercpp: { url: http://whisper:8080, models_dir: /models/whisper } }`.
- Driver interface (internal/drivers):
  ```go
  type Driver interface {
      Name() string
      Probe(ctx) (DriverInfo, error)                 // version, healthy, capabilities, gpu info if known
      Ensure(ctx, d Deployment, progress func(done,total int64)) error   // idempotent pull/download+verify
      Remove(ctx, d Deployment) error                // delete model if no other deployment references it
      List(ctx) ([]InstalledModel, error)
      Loaded(ctx) ([]LoadedModel, error)
      ProxyTarget() *url.URL ; AllowedPaths() []string
  }
  ```
  As built: `Deployment` = `*modelboxv1.Deployment`; `progress` is `drivers.ProgressFunc`; factories
  `drivers.Register(name, func(env drivers.Env, cfg *yaml.Node) (drivers.Driver, error))` decode their node.yaml section with
  `drivers.DecodeConfig` (strict); `drivers.ModelKey(d)` gives the shared-model key for reference counting before Remove.
  Registered in init(), enabled by config. Reconciler: desired vs actual, retries with backoff, reports phases.
  Ollama: `/api/pull` streaming progress, verify digest when template gives one (`/api/show` / tags list digest),
  `/api/delete`, `/api/ps`, `/api/version`; warm-up load optional. whisper.cpp: download from allowlisted https URL to
  models_dir via temp file, verify sha256, atomic rename; for inference the agent must ensure the right model is loaded
  (`POST /load` with model path) — serialize model switches with a mutex; one whisper server per node in v1 (document).
- State persisted atomically (`state.json`), graceful shutdown, structured slog logging, `/healthz` on a local-only port.

As built (`internal/node`, `cmd/modelbox-node`, `internal/drivers/{ollama,whispercpp,sdcpp,rembg}`):
- **Inference call contract (dashboard → node)**: `POST https://<advertise_url host:port>/d/{driver}/{upstream path}` over
  HTTP/2 with mTLS (`pki.NodeClientTLS(ca, dashboardClientCert, nodeID, revocationCheck)`, `ForceAttemptHTTP2`). Header
  **`X-Modelbox-Deployment: <deployment id>`** is mandatory on every request (exactly one, `[A-Za-z0-9][A-Za-z0-9_-]{0,127}`);
  the node routes by it, requires the deployment to exist, belong to `{driver}` and be READY, and strips it (plus
  `Authorization`, `Proxy-Authorization`, `Cookie`, `X-Api-Key`, every `X-Modelbox-*`) before forwarding. Only POST; the
  upstream path must match the allowlist exactly; the query string is dropped. ollama: the JSON body (buffered up to the
  body limit, `Content-Encoding` must be identity) must contain a lowercase `"model"` equal to the deployment's model after
  normalization (`qwen3` == `qwen3:latest`; `registry.ollama.ai/` and `library/` prefixes ignored); case variants or
  duplicates of `model`/`name` are rejected, `name` must match too if present. whispercpp: body streamed (multipart), the
  node loads the deployment's model via `POST /load` before forwarding (switches serialized, concurrent requests for the
  loaded model allowed, no starvation). Responses are streamed with a flush after every write; client disconnect cancels
  the upstream request; per-request timeout `request_timeout` (default 30m).
  Errors: JSON `{"error": "...", "code": "..."}` with 405 `method_not_allowed`, 404 `not_found`/`unknown_driver`/
  `path_not_allowed`/`deployment_not_found`, 400 `deployment_header_missing`/`driver_mismatch`/`invalid_request`/
  `upgrade_not_allowed`, 403 `model_not_allowed`, 413 `body_too_large`, 415 `unsupported_encoding`, 503
  `deployment_not_ready`/`model_load_failed` (with `Retry-After: 5`), 502 `upstream_unavailable`, 504 `upstream_timeout`.
- Control stream: the agent sends no gRPC keepalive pings (default server enforcement would GOAWAY); it relies on the
  dashboard's 30 s Ping and drops the session after 90 s without any dashboard message. Statuses are coalesced per
  deployment (latest wins; PULLING progress at most 1/s). After Welcome the agent sends updates; Hello carries the full
  state; pending REMOVED replies survive reconnects. The first dashboard message must be Welcome.
- Reconciler: one worker per deployment; transient errors retried with backoff 5 s → 5 min (±20 % jitter); permanent
  driver errors (`Permanent() bool`: digest/sha256 mismatch, invalid ref, HTTP 404 from the registry, unknown driver,
  same file name with different sha256 as another deployment) stay FAILED until a new spec revision; disk-budget
  rejections (effective `max_disk_bytes`, else the node.yaml ceiling; reservations = `requirements.disk_bytes` per
  distinct model) are re-evaluated on SetLimits. Models are reference-counted by driver + normalized name / file name;
  Remove (and a model change in Apply) deletes a model only if no other deployment references it. READY deployments are
  re-checked against the driver model list every 5 min (vanished models are pulled again).
- Ollama digests are compared with what `/api/tags` reports after the pull (bare hex there; for manifest lists this is
  the platform child digest, which templates store). Never pulled as `name@digest`.
- whisper downloads: original URL checked with `catalog.ValidateDownloadURL`; redirects only https, max 5, only to
  `huggingface.co`, `hf.co`, `*.hf.co`, `*.huggingface.co` (HF answers with 302 to `us.aws.cdn.hf.co`); `max_download_size`
  (default 4G); stalled downloads (no data for 2 min) are aborted. whisper-server cannot start without a model and exits
  if `/load` gets an invalid file, so the compose service waits for the first model file and uses `restart: unless-stopped`.
- Files: `<data_dir>/pki/{node-key.pem,node.pem,ca.pem,enroll-token.sha256}` (0600), `<data_dir>/state.json` (0600, atomic).
  A changed `enroll_token` (hash differs) re-enrolls with a new identity. Renewal: checked after Welcome and every 6 h.
- Health: `GET http://127.0.0.1:7445/healthz` (JSON: enrolled, connected, node_id); `modelbox-node -healthcheck` for Docker.
- Dashboard limits vs Ollama env: `OLLAMA_MAX_LOADED_MODELS`/`OLLAMA_NUM_PARALLEL` come from the node `.env` (container
  restart needed); the compose file reports the same values as node ceilings so admins cannot set higher effective limits.

### 9.1 Image models (`internal/drivers/{sdcpp,rembg}`, `gateway/images.go`, `gateway/jobs.go`)

- Backend: `sd-server` of stable-diffusion.cpp. A model is a **recipe** (built into sd-server) and a set of files with
  roles (diffusion model, text encoder, VAE, ...). Files are downloaded like whisper models (`drivers/filestore`:
  sha256, resumable) into `<models_dir>/<directory of the role>/`. Deployments that need the same file share it; it is
  deleted with the last one, and its size is counted once against the disk budget.
- None of sd-server's own API is reachable from outside: some of its endpoints run scripts, read files or download
  models. The dashboard posts an `imageapi.Request` to `/d/sdcpp/v1/images`; the driver (`ServeInference`) builds the
  native job from it, answers with a stream of `imageapi.Event`s (one JSON object per line: queue, progress, result)
  and cancels the job when the connection closes.
- sd-server holds one model and runs one job at a time (`oneModel`), like whisper-server. It loads models per job and
  unloads them after `--weight-residency-ttl`. It refuses unknown `Host` names (DNS rebinding), so its command line names
  the compose service in `--cors-origins`.
- The gateway does everything that does not need the model: it decides on the size, scales input and mask, converts
  OpenAI's alpha masks, picks the seed (to be able to report it), composites for `keep_unmasked` and adds the AI
  label. At most two requests do so at the same time, because decoded images are large.
- `Prefer: respond-async` turns a request into a job in memory (`gateway.Jobs`). It takes over the concurrency slot of
  its request and is bounded by 30 minutes instead of the queue and inference timeouts.
- **Upscaling** only exists in sd-server's script engine. The driver has fixed scripts (`drivers/sdcpp/scripts`) and
  fills in nothing but file paths of the deployment and validated numbers; requests can never contain a script. The recipe
  names `upscale-esrgan` and `upscale-kandinsky-flash` are modelbox's own.
- **Layers**: the recipe `qwen-image-layered` returns the whole picture and then the layers; the driver drops the former.
- **rembg** has its own API as well, which could fetch URLs and run other models than the deployed one. Only the driver
  talks to it. The agent puts the model where rembg looks first (`U2NET_HOME`), so its container needs no internet. Its
  compose entry turns off onnxruntime's memory arena, without which BiRefNet keeps several GB and grows with each picture.
- Capabilities of `sdcpp` models depend on the recipe (`catalog.capsFor`), and option schemas only list what the
  capabilities of a model use (`catalog.TrimSchema`).

## 10. Deployment (docker compose)

- `deploy/dashboard/docker-compose.yml`: `dashboard` (image `ghcr.io/finn-freitag/modelbox-dashboard`), `postgres:17-alpine`
  (internal network, healthcheck, password from `.env`), optional `caddy` profile for automatic HTTPS. Ports: 8080 (or 443 via caddy), 7443.
  As built: 8080 is published on `127.0.0.1` by default (`MODELBOX_HTTP_BIND`); Caddy has the fixed address
  `172.30.81.10` on the `web` network (dynamic addresses come from `172.30.81.128/25`) and `MODELBOX_TRUSTED_PROXIES`
  defaults to exactly that `/32` (the bridge gateway, through which published ports are forwarded, is not trusted).
  The root all-in-one compose also publishes 8080 on `127.0.0.1` only (plain HTTP quickstart). Third-party images are
  pinned by tag and digest.
- `deploy/node/docker-compose.yml`: `node` (image `ghcr.io/finn-freitag/modelbox-node`), `ollama` (pinned `ollama/ollama:<tag>`,
  `OLLAMA_NO_CLOUD=1`, volume for models, `mem_limit`), `whisper` (pinned ghcr.io/ggml-org/whisper.cpp tag by commit),
  and with the profile `images` `sdcpp` (stable-diffusion.cpp, Vulkan build, also used on CPUs; amd64 only), with the profile
  `cutout` `rembg` (CPU, amd64 only). Port 7444 only.
  Overlays: `docker-compose.nvidia.yml` (deploy.resources.reservations.devices nvidia + cuda image tags), `docker-compose.amd.yml`
  (/dev/kfd,/dev/dri + rocm tags), `docker-compose.intel.yml` (/dev/dri, vulkan tags).
- Root `docker-compose.yml` = all-in-one quickstart (dashboard + postgres + one local node + ollama + whisper) for single-host setups.
- Images: multi-stage, non-root user, read-only rootfs where possible, `no-new-privileges`, drop all caps, healthchecks, multi-arch (amd64, arm64).
- GitHub Actions: lint (go vet, staticcheck optional), `go test -race`, web build + typecheck, catalog `-check`, govulncheck,
  build & push images to ghcr on tags/main (latest/semver/sha), CodeQL optional.
  As built: `.github/workflows/ci.yml` (make lint, vet with integration tag, `go test -race`, integration tests against a
  postgres service, govulncheck, web lint/typecheck/test/build on Node 22, docker build + smoke run of both images),
  `release.yml` (buildx linux/amd64+arm64 → `ghcr.io/finn-freitag/modelbox-{dashboard,node}`, tags `latest` and `edge`
  on main, `X.Y.Z`/`X.Y` on `v*` tags (never `latest`), `sha-<short>` always;
  provenance + SBOM; `packages: write` only in that job), `e2e.yml` (manual + nightly `scripts/e2e.sh`; random admin
  password, secrets masked and scrubbed from the uploaded log), Dependabot for gomod, npm, docker, docker-compose, github-actions. All actions
  pinned to commit SHAs.

## 11. Security requirements (non-negotiable)

- No unauthenticated inference. No API key in URLs/logs. Hash all secrets at rest (tokens, keys, sessions).
- Constant-time compares where comparing secrets. Strict CSP + security headers on UI. Request body limits everywhere.
- Drivers never exposed outside internal networks; node proxy allowlist; model management only via control plane.
- No SSRF: no user-supplied URLs fetched server-side except allowlisted download hosts (https, huggingface.co / registry) and
  opt-in features. Validate slugs/model names with strict regexes (no path traversal in whisper filenames).
- SQL only via parameterized queries. Authorization checks centralized and tested (table-driven tests per role).
- Dependencies pinned; images pinned by tag (digest where practical); govulncheck clean.

## 12. Testing

- Unit: scheduler, option merge/clamp, catalog validation, pki/enrollment (incl. concurrent token use), authz matrix, NDJSON→SSE.
- Integration (Go, build tag `integration`): Postgres (docker) + dashboard + agent with fake driver over real mTLS; and an
  E2E script with real ollama + `smollm2:135m` + `all-minilm:22m` + whisper `ggml-tiny.en-q5_1` (CPU, fits a 5 GB VM).
  As built: `go test -tags integration ./internal/dashboard/integration/` (throwaway `postgres:17-alpine` via
  `MODELBOX_TEST_DOCKER`, or `MODELBOX_TEST_DATABASE_URL`); `scripts/e2e.sh` runs the root all-in-one compose and checks
  bootstrap/forced password change, auto-enrollment, deploy/plan, `/v1` (chat incl. SSE + usage chunk, completions,
  embeddings, transcriptions), native API options/bounds/determinism, key scopes/revocation, roles, MCP and undeploy,
  and measures gateway overhead and time-to-first-token against Ollama directly.
