# modelbox — Architecture & Implementation Spec (v1)

Self-hosted local AI models for office tools and assistants. A **dashboard** (unified API gateway, MCP
endpoint, web UI, scheduler) manages **nodes** that run models through **AI drivers** (Ollama,
whisper.cpp). Sibling project of TossBox — reuse its proven patterns (see `docs/research/tossbox.md`),
fix its weaknesses (section 7 there). Driver/model facts: `docs/research/drivers.md`.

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
internal/drivers/         driver interface + ollama/, whispercpp/ implementations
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

- **Control plane**: TossBox model. Node dials `dashboard:7443`, bidi gRPC stream, mTLS. Dashboard holds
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
  forwarded (ollama: `/api/chat`, `/api/generate`, `/api/embed`, `/api/show`, `/v1/chat/completions`,
  `/v1/completions`, `/v1/embeddings`; whispercpp: `/inference`). Model management endpoints (pull/delete/load)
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
- Automatic renewal over the control stream when <30 days remain (RenewRequest with new CSR).
- Revocation: current cert serial stored per node and checked on every connect AND on every inference call
  (dashboard side) — "revoke/re-enroll" disconnects immediately.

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

## 5. Model templates / catalog (internal/catalog, templates/)

One YAML per template, e.g. `templates/gemma4-e4b.yaml`:
```yaml
id: gemma4-e4b
name: Gemma 4 E4B
vendor: Google
description: ...
license: Apache-2.0
license_url: https://...
capabilities: [chat, vision]          # chat|completion|vision|embeddings|ocr|stt|tools
driver: ollama
model_ref: { name: "gemma4:e4b", digest: "sha256:..." }   # digest optional but preferred (manifest digest)
# whispercpp: model_ref: { url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/<commit>/ggml-base.bin", sha256: "...", filename: ggml-base.bin }  sha256 REQUIRED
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

## 6. Dashboard: users, roles, keys

Roles (enum stored as text with Go-side validation, extensible): `user` < `installer` < `admin`.
- **user**: use models they are granted (grant per user, or model marked "available to all users"); manage own API keys; view own usage.
- **installer**: + browse catalog, deploy/undeploy/edit deployments (params, defaults, limits, grants on deployments they created), custom models.
- **admin**: + users & roles, nodes (enroll tokens, limits, revoke), global settings, audit log, all deployments.

Auth:
- Local accounts, bcrypt (cost 12) or argon2id. First admin created from `MODELBOX_ADMIN_EMAIL` + `MODELBOX_ADMIN_PASSWORD`
  env on first start (or printed one-time random password to log if unset). Password min length 12.
- Web session cookie `mbx_session`: HttpOnly, Secure (configurable for http dev), SameSite=Lax, 256-bit random, only
  sha256 stored, idle+absolute expiry. CSRF: cookie-authenticated unsafe methods require header `X-Modelbox-CSRF: 1`
  AND Origin check against configured public URL.
- Login rate limiting per IP (+ per account), trusted proxy config `MODELBOX_TRUSTED_PROXIES` (CIDRs).
- **API keys**: `mbx_<random 32 bytes base62>`; store sha256 + 8-char prefix for display; shown once. Fields: owner, name,
  scope = list of deployment ids or "all my models", optional expiry, optional rate limit (req/min), last_used_at.
  Effective access = key scope ∩ owner's current grants (re-evaluated per request; role downgrade takes effect immediately).
  Accepted as `Authorization: Bearer mbx_...` (also `x-api-key` header for SDK compat). Never in URLs.
- Audit log table: logins, key create/delete, deploy/undeploy, role changes, node enroll/revoke, settings.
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
   `GET .../schema` returns a JSON Schema of allowed options with defaults & bounds (used by UI and docs).
3. **MCP** (go-sdk, Streamable HTTP, stateless where supported): `/mcp/{slug}` exposes tools for that one model
   (chat, complete, embed, similarity, ocr, transcribe — per capability; tool input schemas include the adjustable options).
   `/mcp` (aggregate) exposes the same tools with a `model` argument limited to the key's accessible models + a
   `list_models` tool. Auth via bearer API key (`auth.RequireBearerToken`), Origin validation, request size limits.
   Binary input: base64 field with size cap (default 20 MiB) or `url` only if admin enables fetching (default off, SSRF!).
4. Errors: OpenAI-style `{error:{message,type,code}}` on `/v1`; `{error, code}` elsewhere (stable codes, central mapping,
   internal errors hidden + logged with request id). Header `X-Request-Id` on every response.

## 8. Management API (`/api/v1`, session cookie or admin/installer API key with `manage` scope)

auth (login/logout/me/change-password), users (admin), api-keys (own; admin can list/revoke all), catalog (list, get, reload),
deployments (list, create from template or custom, update params/defaults/limits/slug/grants, delete, status+progress via SSE `GET /api/v1/events`),
nodes (list, get, create enroll token, update limits, revoke, delete), settings (admin), audit (admin), usage.
OpenAPI 3.1 in `docs/openapi.yaml` — keep in sync (an integration test must at least check every route is documented).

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
  Registered in init(), enabled by config. Reconciler: desired vs actual, retries with backoff, reports phases.
  Ollama: `/api/pull` streaming progress, verify digest when template gives one (`/api/show` / tags list digest),
  `/api/delete`, `/api/ps`, `/api/version`; warm-up load optional. whisper.cpp: download from allowlisted https URL to
  models_dir via temp file, verify sha256, atomic rename; for inference the agent must ensure the right model is loaded
  (`POST /load` with model path) — serialize model switches with a mutex; one whisper server per node in v1 (document).
- State persisted atomically (`state.json`), graceful shutdown, structured slog logging, `/healthz` on a local-only port.

## 10. Deployment (docker compose)

- `deploy/dashboard/docker-compose.yml`: `dashboard` (image `ghcr.io/finn-freitag/modelbox-dashboard`), `postgres:17-alpine`
  (internal network, healthcheck, password from `.env`), optional `caddy` profile for automatic HTTPS. Ports: 8080 (or 443 via caddy), 7443.
- `deploy/node/docker-compose.yml`: `node` (image `ghcr.io/finn-freitag/modelbox-node`), `ollama` (pinned `ollama/ollama:<tag>`,
  `OLLAMA_NO_CLOUD=1`, volume for models, `mem_limit`), `whisper` (pinned ghcr.io/ggml-org/whisper.cpp tag by commit). Port 7444 only.
  Overlays: `docker-compose.nvidia.yml` (deploy.resources.reservations.devices nvidia + cuda image tags), `docker-compose.amd.yml`
  (/dev/kfd,/dev/dri + rocm tags), `docker-compose.intel.yml` (/dev/dri, vulkan tags).
- Root `docker-compose.yml` = all-in-one quickstart (dashboard + postgres + one local node + ollama + whisper) for single-host setups.
- Images: multi-stage, non-root user, read-only rootfs where possible, `no-new-privileges`, drop all caps, healthchecks, multi-arch (amd64, arm64).
- GitHub Actions: lint (go vet, staticcheck optional), `go test -race`, web build + typecheck, catalog `-check`, govulncheck,
  build & push images to ghcr on tags/main (latest/semver/sha), CodeQL optional.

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
