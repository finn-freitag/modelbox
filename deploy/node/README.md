# modelbox node (docker compose)

Runs the modelbox node agent together with Ollama (chat, vision, embeddings, OCR),
whisper.cpp (speech-to-text) and, if enabled, stable-diffusion.cpp (image generation and editing) and rembg (background removal). The node dials the dashboard; the dashboard calls the
node's inference endpoint on port 7444 (mTLS, only the dashboard's certificate is accepted).

## Quick start

The dashboard's **Nodes → Add node** dialog generates these commands with the token filled in:

```sh
mkdir -p ~/modelbox-node && cd ~/modelbox-node
curl -fsSLO https://raw.githubusercontent.com/finn-freitag/modelbox/main/deploy/node/docker-compose.yml
# GPU (optional): also fetch docker-compose.nvidia.yml | docker-compose.amd.yml | docker-compose.intel.yml

cat > .env <<'ENV'
MODELBOX_NODE_DASHBOARD=dashboard.example.com:7443
MODELBOX_NODE_ENROLL_TOKEN=mbx1....
MODELBOX_NODE_ADVERTISE_URL=https://<this-node-ip>:7444
ENV
chmod 600 .env

docker compose up -d                       # CPU
docker compose -f docker-compose.yml -f docker-compose.nvidia.yml up -d   # NVIDIA, etc.
docker compose logs -f node                # wait for "connected to dashboard"
```

Only these three variables are required (they are passed into the `node` container
unchanged); everything else has defaults. See `.env.example` for all options (resource
ceilings `MODELBOX_NODE_LIMITS_*`, Ollama settings, memory limits, GPU group ids).

| Variable | Meaning |
|---|---|
| `MODELBOX_NODE_DASHBOARD` | Dashboard control endpoint `host:port` (port defaults to 7443). |
| `MODELBOX_NODE_ENROLL_TOKEN` | Enrollment token, used on the first start only. Credentials are kept in the `node-data` volume afterwards. Putting a **different** token here re-enrolls the node with a new identity. |
| `MODELBOX_NODE_ADVERTISE_URL` | URL the dashboard uses to reach this node, `https://<LAN IP or DNS name>:7444`. Must match `MODELBOX_NODE_PORT` (default 7444). Fixed at enrollment: to change it later, create an enrollment token bound to this node (**Nodes → Re-enroll**, keeps its deployments), set the new URL and token, and restart the node; the dashboard rejects a changed URL otherwise. Prefer a stable DNS name or static IP. |

## Files

- `docker-compose.yml`: `node`, `ollama` (`ollama/ollama:0.40.21`, `OLLAMA_NO_CLOUD=1`),
  `whisper` (`ghcr.io/ggml-org/whisper.cpp:main-<v1.9.6 commit>`) and, in the profile `images`, `sdcpp`
  (`ghcr.io/leejet/stable-diffusion.cpp`), in the profile `cutout`, `rembg` (`danielgatis/rembg`).
- `docker-compose.nvidia.yml`: GPU reservation for Ollama and the CUDA whisper image (needs the NVIDIA Container Toolkit).
- `docker-compose.amd.yml`: `ollama:0.40.21-rocm` with `/dev/kfd` and `/dev/dri`, whisper on Vulkan. Set `VIDEO_GID`/`RENDER_GID`.
- `docker-compose.intel.yml`: Vulkan for Ollama and whisper via `/dev/dri`. Set `RENDER_GID`; iGPUs need `OLLAMA_IGPU_ENABLE=1`.
- `node.yaml.example`: an optional config file (mount it at `/etc/modelbox/node.yaml`; env vars override it).

## Image models

They are off by default, because they need much memory. Add to `.env` and run `docker compose up -d` again:

```sh
COMPOSE_PROFILES=images,cutout
MODELBOX_NODE_DRIVERS=ollama,whispercpp,sdcpp,rembg
# SDCPP_MEM_LIMIT=8g    # FLUX.2 klein and Z-Image; the Qwen-Image models need 20g
# REMBG_MEM_LIMIT=9g    # BiRefNet; 2g is enough for IS-Net
```

`images` with the driver `sdcpp` creates, edits and enlarges images; `cutout` with `rembg` removes backgrounds. Each
works without the other.

- Both images exist for amd64 only.
- rembg always runs on the CPU. Measured on a small CPU server with a 1024×1024 picture: IS-Net 1 second and 1 GB,
  BiRefNet lite 10 seconds and 7 GB, BiRefNet 18 seconds and 8 GB. The memory is only used while it works.
- With a GPU overlay sd-server decides by the free VRAM which parts of a model go to the GPU. Without one it runs on the
  CPU and reads the parts from disk when it needs them, which keeps the memory low. Measured with FLUX.2 klein 4B on a
  small CPU server: about one minute for 512×512, six minutes for 1024×1024.
- Image models compete with Ollama for VRAM, and neither knows of the other. On a GPU with little VRAM give them
  different nodes, or set a short `OLLAMA_KEEP_ALIVE`. A model is unloaded 10 minutes after its last use.
- The containers of Ollama, whisper, sdcpp and rembg only get the memory of their `*_MEM_LIMIT`. Keep the sum below the RAM.

## Security layout

- Only port 7444 is published. Ollama, whisper, sdcpp and rembg publish nothing and sit on the internal `drivers` network.
- Ollama additionally has an egress network so it can pull models. Only the agent can trigger pulls, because
  management endpoints are never proxied.
- The node container is read-only, has no capabilities, sets `no-new-privileges` and runs as uid 10001. whisper,
  sdcpp and rembg run as uid 10001 with a read-only rootfs and read-only access to the models. No Docker socket is mounted.
- whisper-server cannot start without a model. Its container waits until the agent has downloaded the first model
  into the shared `whisper-models` volume. The agent then loads the right model per request.

## Notes

- `OLLAMA_MAX_LOADED_MODELS` / `OLLAMA_NUM_PARALLEL` need a container restart to change. The compose file reports
  them as node ceilings, so dashboard limits cannot exceed them.
- `OLLAMA_NUM_PARALLEL` (default 2) is how many requests one loaded model processes at once; the dashboard sends at
  most that many + 1 per model and queues the rest fairly between API keys. Higher values raise throughput under
  load (also on CPU, where batching helps) at the cost of a KV cache per slot: RAM grows by roughly
  `num_parallel × num_ctx × per-token cache` (≈ 50–130 KiB per token with `OLLAMA_KV_CACHE_TYPE=q8_0`, model-dependent).
  2–4 is a good range for office use; keep 1 on very small machines.
- Health: `docker compose ps` shows the node healthcheck (`modelbox-node -healthcheck`, which queries
  `127.0.0.1:7445/healthz` inside the container).
- Re-enroll: set a new `MODELBOX_NODE_ENROLL_TOKEN` and run `docker compose up -d`. Alternatively remove the
  `node-data` volume.
