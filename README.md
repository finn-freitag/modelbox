# modelbox

**Self-hosted local AI models for office tools and AI assistants.** modelbox turns a few machines with
CPUs or GPUs into one private model service: a **dashboard** with a web UI and a single API endpoint
(OpenAI-compatible, a native per-model API and MCP) manages **nodes** that run models through
[Ollama](https://ollama.com), [whisper.cpp](https://github.com/ggml-org/whisper.cpp) and
[stable-diffusion.cpp](https://github.com/leejet/stable-diffusion.cpp).
Pick a model from the catalog, deploy it with one click, hand out an API key — your data never leaves
your network.

- **One endpoint for every model**: `/v1` works with any OpenAI SDK (chat, completions, embeddings,
  speech-to-text, image generation and editing, streaming), `/api/v1/models/{slug}` exposes the driver options (`seed`, `top_k`,
  `think`, whisper `beam_size`, …), `/mcp` plugs the models into Claude Code, Claude Desktop, Cursor and
  other MCP clients as tools (chat, embed, similarity, OCR, transcribe, create and edit images).
- **Curated catalog**: 48 verified templates — Gemma 4, Qwen 3, Llama 3.2, Mistral Small, Phi-4, Granite,
  GLM-OCR / DeepSeek-OCR, BGE-M3 / Qwen3 / nomic embeddings, Whisper tiny → large-v3-turbo, FLUX.2 klein / Z-Image / Qwen-Image, upscaling and background removal — with pinned
  digests / SHA-256, licenses and resource requirements. Custom Ollama or Hugging Face models optional.
- **Scheduler with resource limits**: nodes report their hardware; admins set RAM / VRAM / disk / CPU
  budgets; deployments go to a node that fits (GPU preferred where it helps) or are rejected with a reason.
  Optional RAM overcommit installs more models than fit into memory at once.
- **One model on several nodes**: with priorities, load sharing and failover behind a single model name.
- **Multi-user**: roles (user / installer / admin), per-user model grants, scoped API keys with expiry and
  rate limits, usage statistics and an audit log.
- **Secure by default**: mTLS between dashboard and nodes with a private CA and single-use enrollment
  tokens, nodes dial out (work behind NAT), no Docker socket anywhere, driver containers on internal
  networks only, hashed secrets, strict option validation, read-only containers.

> Status: v1, under active development. Linux + Docker Compose; amd64 and arm64 images.

## Architecture

```mermaid
flowchart LR
    subgraph clients[Clients]
        sdk[Apps / OpenAI SDKs]
        mcpc[Claude Code / MCP clients]
        browser[Web UI]
    end

    subgraph dash[Dashboard host]
        proxy[TLS reverse proxy<br/>Caddy, optional]
        dashboard[modelbox-dashboard<br/>UI · /v1 · /api/v1 · /mcp<br/>scheduler · private CA]
        pg[(PostgreSQL)]
    end

    subgraph node1[Node A - GPU]
        agent1[modelbox-node<br/>agent + inference proxy]
        ollama1[Ollama]
        whisper1[whisper.cpp]
        sd1[stable-diffusion.cpp]
    end

    subgraph node2[Node B - CPU]
        agent2[modelbox-node]
        ollama2[Ollama]
    end

    sdk -- "HTTPS + API key" --> proxy
    mcpc -- "HTTPS + API key" --> proxy
    browser -- "HTTPS + session" --> proxy
    proxy --> dashboard
    dashboard --- pg
    agent1 -- "gRPC control stream, mTLS :7443<br/>(node dials out)" --> dashboard
    agent2 -- "gRPC :7443" --> dashboard
    dashboard -- "inference HTTP/2, mTLS :7444" --> agent1
    dashboard -- ":7444" --> agent2
    agent1 --> ollama1
    agent1 --> whisper1
    agent1 --> sd1
    agent2 --> ollama2
```

- **Control plane**: each node keeps one outbound gRPC stream to the dashboard (mTLS). The dashboard
  pushes the desired deployments; the agent pulls / downloads and verifies models, reports progress,
  hardware, loaded models and driver health.
- **Data plane**: inference requests go from the dashboard straight to the node's proxy over HTTP/2 with
  mutual TLS (only the dashboard's certificate is accepted). Tokens are streamed through without
  buffering; closing the client connection cancels generation on the node.
- **Drivers** (Ollama, whisper.cpp, stable-diffusion.cpp) never publish ports. Model management endpoints (pull, delete) are
  reachable only by the agent; the proxy forwards an allowlist of inference paths.

Details: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) · API: [docs/API.md](docs/API.md),
[docs/openapi.yaml](docs/openapi.yaml) · Security: [docs/SECURITY.md](docs/SECURITY.md)

## Quickstart (all-in-one, single host)

Dashboard, PostgreSQL and one local node (Ollama + whisper.cpp) on one machine. Needs Docker with the
Compose plugin and ~4 GB of free RAM for the small models.

```sh
git clone https://github.com/finn-freitag/modelbox && cd modelbox
cat > .env <<ENV
POSTGRES_PASSWORD=$(openssl rand -hex 24)
MODELBOX_BOOTSTRAP_ENROLL_TOKEN=$(head -c32 /dev/urandom | basenc --base64url | tr -d =)
MODELBOX_PUBLIC_URL=http://localhost:8080
MODELBOX_ADMIN_EMAIL=admin@example.com
ENV
chmod 600 .env
docker compose up -d
docker compose logs dashboard | grep -A3 "first admin"     # one-time admin password
```

Open <http://localhost:8080> on the same machine, log in and set a new password. The local node enrolls itself
automatically (single-use bootstrap token) and shows up under **Nodes**. Then:

1. **Catalog** → *SmolLM2 135M* (or *Gemma 4 E4B* if you have the RAM) → **Deploy**.
2. **API keys** → **Create key** (scope `inference`, all models) → copy the `mbx_…` secret.
3. Call it:

```sh
curl http://localhost:8080/v1/chat/completions -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"smollm2-135m","messages":[{"role":"user","content":"Hello!"}]}'
```

The quickstart speaks plain HTTP and publishes port 8080 on `127.0.0.1` only. For access from other
machines run the dashboard behind TLS ([deploy/dashboard](deploy/dashboard) with the Caddy profile, or your
own reverse proxy) with `MODELBOX_PUBLIC_URL=https://…` – never expose plain HTTP: session cookies would not be
`Secure` and passwords and API keys would travel in clear text.

## Production setup

### 1. Set up the dashboard

On a small always-on host (1 CPU, 1 GB RAM is plenty; it runs no models):

```sh
mkdir modelbox && cd modelbox
curl -fsSLO https://raw.githubusercontent.com/finn-freitag/modelbox/main/deploy/dashboard/docker-compose.yml
curl -fsSLO https://raw.githubusercontent.com/finn-freitag/modelbox/main/deploy/dashboard/Caddyfile
curl -fsSL -o .env https://raw.githubusercontent.com/finn-freitag/modelbox/main/deploy/dashboard/.env.example
$EDITOR .env          # POSTGRES_PASSWORD, MODELBOX_PUBLIC_URL, MODELBOX_DOMAIN, admin e-mail
chmod 600 .env
docker compose --profile caddy up -d   # automatic HTTPS via Caddy (ports 80/443 + 7443)
```

Without the Caddy profile the dashboard listens on `127.0.0.1:8080` only; put your own TLS proxy on the same host
and set `MODELBOX_TRUSTED_PROXIES` to its address as seen by the dashboard (see the comments in
[deploy/dashboard/docker-compose.yml](deploy/dashboard/docker-compose.yml)). If you set
`MODELBOX_ADMIN_PASSWORD`, remove it from `.env` after the first start (it must be changed at first login anyway).

Port **7443** (gRPC, mTLS) must be reachable from the nodes; the web/API port only from clients.
Back up the `dashboard-data` volume (private CA) and PostgreSQL.

### 2. Set up nodes

In the UI: **Nodes → Add node** creates a single-use enrollment token (24 h) and shows the exact
commands. On each model machine:

```sh
mkdir ~/modelbox-node && cd ~/modelbox-node
curl -fsSLO https://raw.githubusercontent.com/finn-freitag/modelbox/main/deploy/node/docker-compose.yml
cat > .env <<'ENV'
MODELBOX_NODE_DASHBOARD=modelbox.example.com:7443
MODELBOX_NODE_ENROLL_TOKEN=mbx1....
MODELBOX_NODE_ADVERTISE_URL=https://10.0.0.5:7444
ENV
chmod 600 .env
docker compose up -d                                                    # CPU only
# GPU overlays (fetch the matching file too):
docker compose -f docker-compose.yml -f docker-compose.nvidia.yml up -d  # NVIDIA (Container Toolkit)
docker compose -f docker-compose.yml -f docker-compose.amd.yml up -d     # AMD ROCm (/dev/kfd, /dev/dri)
docker compose -f docker-compose.yml -f docker-compose.intel.yml up -d   # Intel / Vulkan (/dev/dri)
```

The node dials the dashboard (works behind NAT); the dashboard must reach the node's port **7444**
(only the dashboard's client certificate is accepted). See [deploy/node/README.md](deploy/node/README.md)
for all options, hard resource ceilings and GPU group ids.

**Image models** run in two extra containers that are off by default: `images` creates, edits and enlarges images (8 GB
of RAM or more, or a GPU), `cutout` removes backgrounds (CPU, 2 to 9 GB of RAM depending on the model). To enable both,
add these lines to the node's `.env` (also for the quickstart) and run `docker compose up -d` again:

```sh
COMPOSE_PROFILES=images,cutout
MODELBOX_NODE_DRIVERS=ollama,whispercpp,sdcpp,rembg
```

### 3. Set resource limits

**Nodes → (node) → Limits**: RAM, VRAM, disk, CPU threads, max loaded models and parallel requests.
Effective limits can only be lower than the node's ceilings (detected hardware or `MODELBOX_NODE_LIMITS_*`).
The scheduler reserves each deployment's requirements against these budgets, the agent refuses
downloads over its disk budget, and request options are bounded (e.g. `num_thread`).

### 4. Browse the catalog and deploy

**Catalog** lists every template with capabilities, license and requirements. **Deploy** shows which
nodes fit (and why others do not), lets you choose a slug, nodes, default options and bounds, and whether
the model is available to all users or only to granted users. Options that affect everyone using the
deployment – context size (`num_ctx`), GPU/CPU/batch settings and `keep_alive` – are set by the deployment
defaults; callers can only change them per request if you enable **Limits → Per request** for that option
(e.g. `num_ctx` up to 16384).
Progress (download, verification, warm-up) is live in **Deployments**.

**Several nodes:** select **Choose nodes** (or later **Deployments → Edit → Nodes**) to install the same model on more
than one node and give each a priority. Requests use priority 1 first; the next priority takes over while that node is
busy or offline, and nodes with the same priority share the load. With a **RAM overcommit ratio** above 1
(**Settings**, or per node under **Limits**; default 1 = off) more models can be installed on a node than fit into its
RAM at once. If other models occupy the memory of the preferred node, the request also goes to the next priority; only
if no node has room are idle models unloaded.

### 5. Create an API key and use the models

**API keys → Create key**: scopes `inference` (`/v1`, native API), `mcp` (`/mcp`), `manage`
(management API, installers/admins), all models or a selection, optional expiry and rate limit, also per model
(default 120 requests/min and 4 concurrent requests per key, see **Settings**). Creating keys, users, roles,
passwords and settings always needs a logged-in session – API keys cannot do it.
The secret is shown once; keys can be edited later (name, scopes, models, expiry, rate limits) or rotated
(new secret, same settings). Each model page has copy-paste snippets.

**OpenAI SDK** (Python; any OpenAI-compatible client works the same way):

```python
from openai import OpenAI

client = OpenAI(base_url="https://modelbox.example.com/v1", api_key="mbx_...")
r = client.chat.completions.create(
    model="gemma4-e4b",                                  # deployment slug
    messages=[{"role": "user", "content": "Summarize this e-mail: ..."}],
    extra_body={"options": {"top_k": 20, "seed": 42}},   # driver options (see the model's schema)
)
print(r.choices[0].message.content)

emb = client.embeddings.create(model="bge-m3", input=["first text", "second text"])
text = client.audio.transcriptions.create(model="whisper-base", file=open("meeting.m4a", "rb"))
img = client.images.generate(model="flux2-klein-4b", prompt="a red fox in the snow, photo")   # base64 PNG
```

**Claude Code (MCP)**:

```sh
claude mcp add --transport http modelbox https://modelbox.example.com/mcp \
  --header "Authorization: Bearer mbx_..."
```

`/mcp` exposes `list_models` plus `chat`, `complete`, `embed`, `similarity`, `ocr`, `transcribe`,
`generate_image`, `edit_image`, `upscale_image`, `remove_background` and `split_layers` with a `model` argument; `/mcp/{slug}` exposes only one model's tools. For other clients
(Claude Desktop, Cursor, …):

```json
{ "mcpServers": { "modelbox": { "type": "http", "url": "https://modelbox.example.com/mcp",
  "headers": { "Authorization": "Bearer mbx_..." } } } }
```

**Native API** with every option, e.g. deterministic output:

```sh
curl https://modelbox.example.com/api/v1/models/qwen3-4b/chat -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  -d '{"messages":[{"role":"user","content":"Hi"}],"options":{"seed":42,"temperature":0.2,"think":false}}'
```

## Roles

| | user | installer | admin |
|---|:-:|:-:|:-:|
| Use granted / "available to all" models (UI playground, API keys) | ✓ | ✓ | ✓ |
| Own API keys, own usage | ✓ | ✓ | ✓ |
| Browse catalog, deploy, edit / undeploy own deployments, grant own deployments | | ✓ | ✓ |
| Custom models (if enabled), `manage` API keys | | ✓ | ✓ |
| View nodes | | ✓ (read-only) | ✓ |
| Enroll / revoke nodes, set limits | | | ✓ |
| Users & roles, all deployments, all API keys, settings, audit log, all usage | | | ✓ |

Effective API key access is *key scope ∩ what the owner may use right now*, re-evaluated on every
request (a role change or revoked grant takes effect immediately).

## Security model (summary)

- **No unauthenticated inference**; API keys only in headers (`Authorization: Bearer` / `x-api-key`),
  stored as SHA-256; sessions are HttpOnly cookies with CSRF header + Origin checks; passwords argon2id;
  login rate limiting; revocation (logout, disabled users, deleted keys, role changes) also ends live event
  streams; per-key rate and concurrency limits; deployment-level options cannot be changed by callers unless
  the deployment allows it.
- **Private CA** in the dashboard; nodes enroll with a single-use, expiring token that also pins the CA
  fingerprint; node certificates (90 days) renew automatically; revocation is enforced on every
  connection and every inference request.
- **Isolation**: Ollama, whisper and stable-diffusion.cpp live on internal Docker networks; the node proxy forwards only allowlisted
  inference paths after checking that the request targets the deployment's own model; no Docker socket;
  read-only, capability-less, non-root containers.
- **Supply chain**: catalog templates pin Ollama digests and the SHA-256 of whisper and image model files; downloads only via https from
  `registry.ollama.ai` / `huggingface.co`; no server-side URL fetching unless an admin enables it.

Threat model and reporting: [docs/SECURITY.md](docs/SECURITY.md).

## Drivers and models

| Driver | Backend | Capabilities | Accelerators |
|---|---|---|---|
| `ollama` | Ollama (pinned image) | chat, completion, vision, tools, embeddings, OCR | CPU, NVIDIA (CUDA), AMD (ROCm), Intel/AMD (Vulkan) |
| `whispercpp` | whisper.cpp `whisper-server` | speech-to-text (transcription, translation to English) | CPU, NVIDIA (CUDA), Vulkan |
| `sdcpp` | stable-diffusion.cpp `sd-server` | image generation, image editing (with mask and reference images), upscaling, splitting into layers | NVIDIA (CUDA), AMD/Intel (Vulkan), CPU (slow); amd64 only |
| `rembg` | rembg | background removal | CPU; amd64 only |

| Template | Model | Driver | Capabilities | RAM | License |
|---|---|---|---|---|---|
| `gemma4-e2b` / `e4b` / `12b` / `26b` / `31b` | Gemma 4 | ollama | chat, vision, tools | 6–24 G | Apache-2.0 |
| `gemma3-270m` | Gemma 3 270M | ollama | chat | 1 G | Gemma |
| `qwen3-0.6b` / `4b` / `8b` | Qwen3 | ollama | chat, tools | 1.5–7 G | Apache-2.0 |
| `qwen3.5-0.8b` / `2b` / `4b` / `9b` | Qwen3.5 | ollama | chat, vision, tools | 2.5–8 G | Apache-2.0 |
| `qwen3-vl-2b` / `4b` / `8b` | Qwen3-VL (Thinking) | ollama | chat, vision, tools | 3.5–8.5 G | Apache-2.0 |
| `minicpm-v4.6` | MiniCPM-V 4.6 | ollama | chat, vision | 2.5 G | Apache-2.0 |
| `qwen2.5-0.5b` | Qwen2.5 0.5B Instruct | ollama | chat, tools | 1 G | Apache-2.0 |
| `llama3.2-3b` | Llama 3.2 3B Instruct | ollama | chat, tools | 4 G | Llama 3.2 Community |
| `mistral-small3.2-24b` | Mistral Small 3.2 24B | ollama | chat, vision, tools | 19 G | Apache-2.0 |
| `ministral-3-3b` / `8b` / `14b` | Ministral 3 | ollama | chat, vision, tools | 5–12 G | Apache-2.0 |
| `phi4-mini` | Phi-4-mini 3.8B | ollama | chat, tools | 4 G | MIT |
| `granite3.3-2b` / `8b` | Granite 3.3 Instruct | ollama | chat, tools | 3–7 G | Apache-2.0 |
| `granite3.2-vision-2b` | Granite 3.2 Vision 2B | ollama | chat, vision | 4.5 G | Apache-2.0 |
| `smollm2-135m` / `360m` | SmolLM2 | ollama | chat (135m: + completion) | 0.5–1 G | Apache-2.0 |
| `glm-ocr` | GLM-OCR | ollama | OCR, vision | 5 G | MIT |
| `deepseek-ocr` | DeepSeek-OCR 3B | ollama | OCR, vision | 9 G | MIT |
| `bge-m3` | BGE-M3 | ollama | embeddings | 2 G | MIT |
| `qwen3-embedding-0.6b` | Qwen3 Embedding 0.6B | ollama | embeddings | 1.5 G | Apache-2.0 |
| `nomic-embed-text` | nomic-embed-text v1.5 | ollama | embeddings | 1 G | Apache-2.0 |
| `granite-embedding-30m` | Granite Embedding 30M | ollama | embeddings | 256 M | Apache-2.0 |
| `all-minilm-22m` | all-MiniLM-L6-v2 | ollama | embeddings | 256 M | Apache-2.0 |
| `whisper-tiny(-en)` / `base(-en)` / `small(-en)` / `medium` / `large-v3-turbo` | Whisper (GGML, quantized) | whispercpp | speech-to-text | 0.4–2 G | MIT |
| `flux2-klein-4b` | FLUX.2 klein 4B | sdcpp | image generation and editing | 8 G | Apache-2.0 |
| `z-image-turbo` | Z-Image-Turbo | sdcpp | image generation | 8 G | Apache-2.0 |
| `qwen-image-2512` | Qwen-Image-2512 | sdcpp | image generation | 20 G | Apache-2.0 |
| `qwen-image-edit-2511` | Qwen-Image-Edit-2511 | sdcpp | image editing | 20 G | Apache-2.0 |
| `qwen-image-layered` | Qwen-Image-Layered | sdcpp | splitting an image into layers | 20 G | Apache-2.0 |
| `real-esrgan-x4plus` | Real-ESRGAN x4plus | sdcpp | upscaling | 2 G | BSD-3-Clause |
| `kandinsky-imagesr-flash` | Kandinsky ImageSR 2.0 Flash | sdcpp | upscaling | 8 G | MIT |
| `isnet` / `birefnet-lite` / `birefnet` | IS-Net, BiRefNet | rembg | background removal | 2 / 8 / 9 G | Apache-2.0 / MIT |

The catalog is generated from [templates/](templates) (`make catalog`); see
[templates/README.md](templates/README.md) for adding models. Extra catalogs: `MODELBOX_CATALOG_URLS`.

## Configuration

- Dashboard: environment variables, documented in [docs/API.md → Configuration](docs/API.md#configuration)
  and [deploy/dashboard/.env.example](deploy/dashboard/.env.example). Runtime settings (custom models,
  URL fetching for MCP, binary input cap, default rate and concurrency limits, RAM overcommit ratio, model queue
  length and wait) are in the UI under **Settings**; per-node limits (incl. an own RAM overcommit) under **Nodes**.
- Node: environment variables or `node.yaml`, see [deploy/node/README.md](deploy/node/README.md),
  [deploy/node/.env.example](deploy/node/.env.example) and
  [deploy/node/node.yaml.example](deploy/node/node.yaml.example).

## Development

Requirements: Go 1.27, Node.js ≥ 22.22, Docker (integration and E2E tests).

```sh
make lint                 # go vet, gofmt, catalog freshness (catalog-gen -check)
make test                 # go test -race ./...
MODELBOX_TEST_DOCKER="docker" go test -tags integration ./internal/dashboard/integration/
                          # real PostgreSQL in a throwaway container (or MODELBOX_TEST_DATABASE_URL)
make catalog              # rebuild templates/catalog.json after editing templates/*.yaml
make proto                # regenerate gRPC code (protoc + plugins)

cd web && npm ci
npm run dev:mock          # UI against an in-memory mock backend
npm run dev               # UI against a dashboard on localhost:8080
npm run lint && npm run typecheck && npm test && npm run build

scripts/e2e.sh            # full stack with real CPU models (smollm2, all-minilm, whisper tiny.en):
                          # builds images, deploys, exercises /v1, native API, MCP, roles, measures overhead
KEEP=1 scripts/e2e.sh     # ... and leave it running
IMAGES=1 scripts/e2e.sh   # ... and test image models too (5.4 GB download)
```

Layout: `cmd/` (binaries), `internal/dashboard/` (API, auth, gateway, MCP, scheduler, store),
`internal/node/` (agent, reconciler, proxy), `internal/drivers/` (Ollama, whisper.cpp, stable-diffusion.cpp), `internal/pki/`,
`internal/catalog/`, `web/` (React UI, embedded into the dashboard binary), `templates/`, `deploy/`.
CI: [.github/workflows](.github/workflows) (tests, govulncheck, image builds; nightly E2E; multi-arch
release images on `ghcr.io/finn-freitag/modelbox-dashboard` and `ghcr.io/finn-freitag/modelbox-node`).

Image tags: `latest` = the current main branch (the compose files default to it via `MODELBOX_VERSION`, so updating
is just `docker compose pull && docker compose up -d`), `edge` = alias of `latest`, `sha-<short>` for every build,
`X.Y.Z`/`X.Y` for optional `v*` release tags. Set `MODELBOX_VERSION` to a `sha-<short>` or release tag to pin a build.

## License

[MIT](LICENSE) © Finn Freitag. Models have their own licenses (shown in the catalog).
