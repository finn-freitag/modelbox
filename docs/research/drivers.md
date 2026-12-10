# modelbox – AI driver research

Status: research snapshot, **2026-12-10**. Every version, tag, star count and date below was checked on that day
against the GitHub API, Docker Hub / GHCR registry APIs, the Ollama registry and the Hugging Face API, unless
marked otherwise. Re-check pinned tags before each release (see "Re-verification" at the end).

Scope: self-hosted office assistants. That means small and medium LLMs, vision, OCR / document parsing,
speech-to-text, embeddings and optional TTS, all running locally on nodes that are managed by a dashboard.
Huge-LLM serving is out of scope for v1.

---

## 0. TL;DR

| Capability | v1 driver | Why | Later / optional |
|---|---|---|---|
| chat, completion, vision, embeddings, VLM-OCR | **Ollama** `ollama/ollama:0.40.21` (+ `-rocm`) | MIT, 190k stars, full model-management API (pull with progress, list, delete, ps, unload), OpenAI- and Anthropic-compatible API, CUDA + ROCm + Vulkan (AMD/Intel) in one image family | – |
| speech-to-text | **whisper.cpp server** `ghcr.io/ggml-org/whisper.cpp:main-cuda-96ec4d98…` (v1.9.6) | MIT, ggml-org (same org as llama.cpp), 56k stars, CPU/CUDA/Vulkan/Intel images, `/health`, `/load` for swapping models, tiny CPU models | speaches (OpenAI-compatible, but a single maintainer, little activity since 2026-04) |
| OCR (simple) | Ollama + `glm-ocr` / `deepseek-ocr` | no extra container | – |
| document parsing (layout, tables, formulas) | **PaddleOCR-VL official serving** (optional driver, NVIDIA GPU) | Apache-2.0, Baidu/PaddlePaddle, 94k stars, official compose with vLLM backend, OmniDocBench SOTA class | docling-serve (MIT, LF AI & Data, CPU images) |
| embeddings at scale, reranking | (Ollama for v1) | Ollama has no rerank endpoint | HF TEI `1.10.1`, llama.cpp server `--rerank` |
| advanced GGUF / HF-GGUF / rerank / Intel | – | – | llama.cpp server `server-*-v1.1.1` |
| high-throughput multi-user GPU | – | – | vLLM `v0.35.0` |

The gateway is written in Go. MCP via `github.com/modelcontextprotocol/go-sdk` **v1.9.1**, spec **2026-07-28**
(stateless Streamable HTTP). Protect it with bearer tokens.

---

## 1. Candidate drivers

### 1.1 Overview (reputation and maintenance)

Data from `gh api repos/<repo>` and `…/releases/latest` (2026-12-10):

| Project | Repo | License | Stars | Latest release | Last push | Maintainer | Verdict |
|---|---|---|---|---|---|---|---|
| Ollama | [ollama/ollama](https://github.com/ollama/ollama) | MIT | 189.8k | v0.40.21 (2026-12-04) | daily | Ollama Inc. | **v1 primary** |
| llama.cpp | [ggml-org/llama.cpp](https://github.com/ggml-org/llama.cpp) | MIT | 138.6k | v1.1.1 (2026-12-04); build tags `b13151` | daily | ggml-org (ggml.ai / HF) | v1.1 secondary LLM |
| vLLM | [vllm-project/vllm](https://github.com/vllm-project/vllm) | Apache-2.0 | 98.6k | v0.35.0 (2026-12-08) | daily | vLLM project (PyTorch Foundation) | v2 (GPU throughput) |
| HF Text Embeddings Inference | [huggingface/text-embeddings-inference](https://github.com/huggingface/text-embeddings-inference) | Apache-2.0 | 5.2k | v1.10.1 (2026-12-02) | weekly | Hugging Face | optional |
| whisper.cpp | [ggml-org/whisper.cpp](https://github.com/ggml-org/whisper.cpp) | MIT | 56.1k | v1.9.6 (2026-11-23) | weekly | ggml-org | **v1 STT** |
| faster-whisper (lib) | [SYSTRAN/faster-whisper](https://github.com/SYSTRAN/faster-whisper) | MIT | 27.4k | v1.2.1 (2025-10-31) | 2026-11 | SYSTRAN | library only, no server |
| speaches | [speaches-ai/speaches](https://github.com/speaches-ai/speaches) | MIT | 3.8k | v0.9.0-rc.3 (2025-12-27) | renovate-bot only since 2026-04-18 | 1 main dev (fedirz) | optional, maintenance risk |
| whisper-asr-webservice | [ahmetoner/whisper-asr-webservice](https://github.com/ahmetoner/whisper-asr-webservice) | MIT | 3.4k | v2.0.1 (2026-11-29) | active | 1 main dev | not OpenAI-compatible, skip |
| PaddleOCR | [PaddlePaddle/PaddleOCR](https://github.com/PaddlePaddle/PaddleOCR) | Apache-2.0 | 94.2k | v3.8.0 (2026-12-03) | weekly | Baidu PaddlePaddle | **optional OCR/doc driver** |
| Docling | [docling-project/docling](https://github.com/docling-project/docling) | MIT | 71.8k | v2.157.0 (2026-12-08) | daily | IBM Research, LF AI & Data | alternative doc driver |
| docling-serve | [docling-project/docling-serve](https://github.com/docling-project/docling-serve) | MIT | 2.0k | v1.41.0 (2026-12-01) | daily | same | (server for docling) |
| olmOCR | [allenai/olmocr](https://github.com/allenai/olmocr) | Apache-2.0 | 19.9k | v0.4.27 (2026-03-12) | 2026-03 | AllenAI | batch pipeline, not a server, skip |
| GLM-OCR | [zai-org/GLM-OCR](https://github.com/zai-org/GLM-OCR) | Apache-2.0 (code), MIT (weights) | 7.6k | v0.1.5 (2026-04) | 2026-10 | Zhipu / Z.ai | use the **model** via Ollama |
| Kokoro-FastAPI | [remsky/Kokoro-FastAPI](https://github.com/remsky/Kokoro-FastAPI) | Apache-2.0 | 5.8k | v0.10.0 (2026-11-08) | active | community | optional TTS later |
| LocalAI | [mudler/LocalAI](https://github.com/mudler/LocalAI) | MIT | 50.8k | v5.2.0 (2026-12-05) | daily | mudler + community | overlaps with modelbox itself; not a driver |
| TGI | huggingface/text-generation-inference | Apache-2.0 | 10.9k | v3.3.7 | **archived** | HF | do not use |
| Piper (old) | rhasspy/piper | MIT | – | – | **archived**; successor `OHF-Voice/piper1-gpl` is **GPL-3.0** | – | avoid (license) |

### 1.2 Docker GPU enablement (applies to all drivers)

**NVIDIA (CUDA).** The host needs the NVIDIA driver and the
[NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html)
(`nvidia-ctk runtime configure --runtime=docker`).

```yaml
services:
  ollama:
    image: ollama/ollama:0.40.21
    deploy:
      resources:
        reservations:
          devices:
            - driver: nvidia
              count: all            # or device_ids: ["0"] / ["GPU-<uuid>"]
              capabilities: [gpu]
```

The CDI alternative is `driver: cdi` with `device_ids: ["nvidia.com/gpu=all"]`. Inside a container you can pick
GPUs with `CUDA_VISIBLE_DEVICES` (use UUIDs; [Ollama GPU docs](https://docs.ollama.com/gpu)).

**AMD (ROCm).** The host needs the amdgpu/ROCm kernel driver (Ollama requires ROCm v7 on Linux).

```yaml
    image: ollama/ollama:0.40.21-rocm
    devices: ["/dev/kfd", "/dev/dri"]
    group_add: ["video", "render"]     # GIDs may differ per distro – resolve numerically at node install
    # unsupported gfx targets: environment: HSA_OVERRIDE_GFX_VERSION=10.3.0
```

vLLM-ROCm additionally wants `--ipc=host --cap-add=SYS_PTRACE --security-opt seccomp=unconfined`
([vLLM docker docs](https://docs.vllm.ai/en/latest/deployment/docker.html)).

**Intel (Arc / iGPU / Xe).** Mount `/dev/dri` and add `group_add: [render]`. Ollama supports Intel through the
**Vulkan** backend bundled in the standard image (`OLLAMA_VULKAN=0` disables it,
`GGML_VK_VISIBLE_DEVICES` selects devices; integrated GPUs need `OLLAMA_IGPU_ENABLE`). llama.cpp and whisper.cpp
publish `-intel` (SYCL) and `-vulkan` images. vLLM has `vllm/vllm-openai-xpu`, and TEI has `xpu-ipex-*`.

**Vulkan as the "any GPU" fallback:** `/dev/dri` plus the standard Ollama image, `llama.cpp:server-vulkan`, or
`whisper.cpp:main-vulkan`.

**Apple:** Metal is not available in Docker. A macOS node would have to run the native binaries outside Docker
(out of scope for v1, but keep the driver interface process-agnostic).

**Memory limiting (generic):** use `deploy.resources.limits.memory` (or `mem_limit`) and `cpus` for host RAM/CPU.
None of the engines lets you set a hard VRAM cap per container (CUDA has no cgroup for VRAM). VRAM is controlled
through engine parameters (context size, GPU layers, `--gpu-memory-utilization`, `OLLAMA_GPU_OVERHEAD`, parallel
slots, KV cache quantisation). PyTorch-based engines (vLLM, PaddleOCR, docling) need `ipc: host` or
`shm_size: 8g`.

**Auth:** Ollama, whisper.cpp and the PaddleOCR pipeline have **no auth**. llama.cpp (`--api-key`), vLLM
(`--api-key`), TEI (`--api-key`), speaches (`API_KEY`) and docling-serve (`DOCLING_SERVE_API_KEY`, header
`X-Api-Key`) offer an optional static key. **Design rule:** driver containers never publish ports to the host or
LAN. They join an internal docker network (`internal: true`) together with the modelbox node agent, and only the
agent talks to the dashboard over mTLS or a token. Set a random API key anyway wherever the engine supports one.

---

### 1.3 Ollama (primary)

- **License / maintainer:** MIT, Ollama Inc. 189.8k stars. Releases come roughly weekly. Latest stable is
  **v0.40.21** (2026-12-04); 0.40.22-rc1 was out on 2026-12-08.
  [Releases](https://github.com/ollama/ollama/releases)
- **Images** ([Docker Hub](https://hub.docker.com/r/ollama/ollama)):
  - `ollama/ollama:0.40.21` covers CPU + CUDA + Vulkan. amd64 is 3.47 GB compressed; arm64 is also published.
  - `ollama/ollama:0.40.21-rocm` covers AMD ROCm (1.49 GB, amd64).
  - Floating tags `latest` / `rocm` exist, but pin the version.
- **Run:** `-v ollama:/root/.ollama -p 11434:11434` with `OLLAMA_HOST=0.0.0.0:11434` (the image default).
  ([docs/docker](https://docs.ollama.com/docker))
- **API shape:**
  - Native: `/api/*`, NDJSON streaming.
  - OpenAI-compatible ([docs](https://docs.ollama.com/api/openai-compatibility)):
    - `POST /v1/chat/completions`: messages including base64 images, `tools`, `response_format`, `seed`, `stop`,
      `temperature`, `top_p`, `max_tokens`, `frequency_penalty`, `presence_penalty`, `stream_options.include_usage`,
      `reasoning_effort`. Not supported: `tool_choice`, `logit_bias`, `n`, image URLs, logprobs.
    - `POST /v1/completions`
    - `POST /v1/embeddings`: `input` as a string or array, `encoding_format`, `dimensions`.
    - `GET /v1/models` and `/v1/models/{model}`
    - `POST /v1/responses`
    - `POST /v1/audio/speech` (since 0.40.8, wav/pcm only)
    - `POST /v1/audio/transcriptions` and `/v1/audio/translations` (since 0.40.12). These only work with
      **audio-capable LLMs** such as Liquid's `lfm3-audio` (LFM Open License v1.0, **not** OSI-permissive). There
      is no Whisper support in the Ollama library, so a dedicated STT driver is still needed.
  - Also `/v1/messages` (Anthropic, since v0.14.0) and `/v1/systemone` (decision models, since 0.35.0).
- **Model management API** ([openapi.yaml](https://github.com/ollama/ollama/blob/main/docs/openapi.yaml)):
  - `POST /api/pull {model, insecure, stream}` streams NDJSON status events
    `{status, digest, total, completed}`. Use these for the progress bar.
  - `GET /api/tags`: installed models, with size, digest, family, parameter_size and quantization_level.
  - `GET /api/ps`: loaded models, size and `size_vram` (CPU/GPU split), expires_at.
  - `POST /api/show`: modelfile, parameters, template, `capabilities` (completion / vision / embedding / tools /
    thinking / audio), model_info such as context_length.
  - `DELETE /api/delete {model}`, `POST /api/copy`, `POST /api/create` (derive a model with baked-in parameters or
    import GGUF/safetensors), `POST/HEAD /api/blobs/{digest}`, `POST /api/push`.
  - **Unload:** send `/api/generate` or `/api/chat` with `keep_alive: 0` and no prompt. **Preload:** the same with
    `keep_alive: -1` or a duration.
  - `GET /api/version`. Health: `GET /` returns `200 "Ollama is running"` (`HEAD /` also works).
  - Ollama can also pull GGUF directly from Hugging Face: `hf.co/<user>/<repo>:<quant>`.
- **Per-request parameters** (`options` object in `/api/generate`, `/api/chat` and `/api/embed`; source:
  [`api/types.go`](https://github.com/ollama/ollama/blob/main/api/types.go) `Options`, plus the
  [Modelfile reference](https://docs.ollama.com/modelfile)):

  | param | default | note |
  |---|---|---|
  | `temperature` | 0.8 | |
  | `top_k` | 40 | |
  | `top_p` | 0.9 | |
  | `min_p` | 0.0 | |
  | `typical_p` | – | deprecated, accepted per request with a warning |
  | `repeat_penalty` | 1.0 (= off) | |
  | `repeat_last_n` | 64 | 0 = off, -1 = num_ctx |
  | `presence_penalty`, `frequency_penalty` | 0 | |
  | `seed` | 0 | fixed seed gives reproducible output |
  | `num_predict` | -1 | max output tokens |
  | `num_keep` | – | tokens kept on context shift |
  | `stop` | – | array |

  Top-level request fields: `format` ("json" or a JSON schema), `think` (bool or "low"/"medium"/"high"), `raw`,
  `system`, `images`, `keep_alive`, `logprobs`, `top_logprobs`, `tools`, and for embed: `truncate` and
  `dimensions`.
- **Load-time ("runner") parameters.** Changing any of these reloads the model (`Runner` struct):
  - `num_ctx`: context length. Server default from `OLLAMA_CONTEXT_LENGTH`; without it the default is
    4k/32k/256k depending on VRAM.
  - `num_batch`
  - `num_gpu`: number of layers offloaded; 0 means CPU only.
  - `main_gpu`, `use_mmap`, `num_thread`
  - `draft_num_predict`: speculative decoding. Gemma 4 and Qwen 3.5 ship a "draft" layer.
- **Server env vars** ([FAQ](https://docs.ollama.com/faq),
  [envconfig](https://github.com/ollama/ollama/blob/main/envconfig/config.go)):
  - `OLLAMA_HOST`
  - `OLLAMA_KEEP_ALIVE` (default 5m)
  - `OLLAMA_MAX_LOADED_MODELS` (default 3 per GPU, or 3 on CPU)
  - `OLLAMA_NUM_PARALLEL` (backend default 1)
  - `OLLAMA_MAX_QUEUE` (512, then 503)
  - `OLLAMA_FLASH_ATTENTION`
  - `OLLAMA_KV_CACHE_TYPE` (`f16` / `q8_0` / `q4_0`)
  - `OLLAMA_CONTEXT_LENGTH`
  - `OLLAMA_GPU_OVERHEAD` (bytes of VRAM reserved per GPU)
  - `OLLAMA_SCHED_SPREAD`
  - `OLLAMA_LOAD_TIMEOUT` (5m)
  - `OLLAMA_MODELS`
  - `OLLAMA_ORIGINS`
  - `OLLAMA_NO_CLOUD=1`: **set this**. It disables cloud models and web search, which matters for privacy.
  - `OLLAMA_REMOTES`
  - `OLLAMA_NOPRUNE`
  - `OLLAMA_DEBUG`
- **Memory behaviour:** Ollama checks free VRAM before loading. A model loads on one GPU if it fits, otherwise
  it is split across GPUs and the rest goes to CPU. Idle models are evicted (keep-alive / LRU) and requests queue
  meanwhile. There is no per-model hard cap. modelbox should enforce its budget by choosing `num_ctx`, `num_gpu`
  and `OLLAMA_MAX_LOADED_MODELS`, and can read the actual placement from `/api/ps` (`size_vram`).
- **GPU:**
  - NVIDIA compute capability ≥ 5.0, driver ≥ 550 (5.0–6.2 needs ≥ 570).
  - AMD via ROCm v7 (RDNA2–RDNA4, Ryzen AI, Instinct).
  - Others via Vulkan, including Intel Arc/iGPU and older AMD.
  - [docs/gpu](https://docs.ollama.com/gpu)
- **Auth:** none locally. Private network only.

### 1.4 llama.cpp server (`llama-server`)

- **License / maintainer:** MIT, ggml-org. 138.6k stars. Releases are now semver (v1.1.1, 2026-12-04) alongside
  rolling build tags (`b13151`).
- **Images** ([GHCR](https://github.com/ggml-org/llama.cpp/pkgs/container/llama.cpp)), verified to exist:
  - `ghcr.io/ggml-org/llama.cpp:server-v1.1.1` (CPU)
  - `server-cuda-v1.1.1` (also `server-cuda12-v1.1.1` and `server-cuda13-v1.1.1`)
  - `server-rocm-v1.1.1`
  - `server-vulkan-v1.1.1`
  - `server-intel-v1.1.1` (SYCL)
  - `server-openvino-v1.1.1`
  - `server-musa-v1.1.1`
  - The same variants exist with `-b13151`.
- **Run:**

  ```sh
  docker run --gpus all -v models:/models ghcr.io/ggml-org/llama.cpp:server-cuda-v1.1.1 \
    -m /models/x.gguf --host 0.0.0.0 --port 8080 -ngl all
  ```

  The README now lists the default port as 9931; always pass `--port`.
  ([server README](https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md))
- **API:**
  - OpenAI-compatible: `/v1/models`, `/v1/completions`, `/v1/chat/completions` (multimodal via `--mmproj`),
    `/v1/embeddings`, `/v1/responses`, `/v1/audio/speech`, WebSocket `/v1/realtime` for live ASR with LFM3 /
    Voxtral, `/v1/rerank`.
  - Anthropic-compatible: `/v1/messages`.
  - Native: `/completion`, `/embedding`, `/reranking`, `/tokenize`, `/detokenize`, `/apply-template`, `/infill`,
    `/props`, `/slots`, `/metrics` (with `--metrics`), `/lora-adapters`.
- **Model management (router mode).** Start `llama-server` **without** `-m` and it acts as a router:
  - `GET /models` lists models, including measured memory min/max/effective per device.
  - `POST /models/load` and `POST /models/unload`.
  - `POST /models {"model":"ggml-org/gemma-3-4b-it-GGUF:Q4_K_M","sidecars":["mmproj"]}` downloads from HF in the
    background.
  - `GET /models/sse` streams `download_progress` and `model_status` events.
  - `DELETE /models?model=…`
  - Options: `--models-max N` (default 4), `--models-memory-margin MiB` (LRU unload until the new model fits),
    `--models-dir`, `--models-preset file.ini`, `--sleep-idle-seconds`.
  - Router mode makes it a full alternative to Ollama for GGUF.
- **Load-time params:**
  - `-c/--ctx-size` (0 = from the model)
  - `-ngl/--n-gpu-layers` (`auto` / `all` / N)
  - `-fa on|off|auto`
  - `-ctk` / `-ctv` (KV cache type f16 / q8_0 / q4_0 / …)
  - `-np/--parallel` (slots)
  - `-t/--threads`, `-b/-ub` batch sizes
  - `--mlock`, `--no-mmap`, `-cmoe/--cpu-moe`
  - `--mmproj`, `--embedding`, `--rerank`, `--jinja`
  - `--cache-ram`
  - `--api-key` / `--api-key-file`
  - Nearly all can be set via `LLAMA_ARG_*` env vars.
- **Per-request params** (`/completion`; most also work on `/v1/chat/completions`):
  - `temperature` (0.8), `top_k` (40), `top_p` (0.95), `min_p` (0.05), `typical_p`
  - `repeat_penalty`, `repeat_last_n`, `presence_penalty`, `frequency_penalty`
  - `dry_*`, `xtc_*`, `top_n_sigma`, `mirostat`, `mirostat_tau`, `mirostat_eta`, `dynatemp_*`
  - `seed`, `n_predict`, `n_keep`, `stop`, `logit_bias`, `n_probs`
  - `grammar`, `json_schema`, `cache_prompt`, `samplers`, `id_slot`
- **Health:** `GET /health` (also `/v1/health`) is public and returns 503 "Loading model" until ready, then
  `{"status":"ok"}`.
- **Auth:** optional `--api-key`. `/health` stays public.
- **Why not the v1 primary:** Ollama wraps the same ggml engine but has a curated library with tested chat
  templates, and its pull API is simpler to integrate. llama.cpp becomes valuable for rerankers, arbitrary
  HF-GGUF repos (e.g. `PaddlePaddle/PaddleOCR-VL-1.8-GGUF`), fine-grained samplers and Intel SYCL/OpenVINO.
  Plan it as the second LLM driver.

### 1.5 vLLM

- **License / maintainer:** Apache-2.0, vLLM project (PyTorch Foundation). 98.6k stars. **v0.35.0**
  (2026-12-08).
- **Images** ([Docker Hub](https://hub.docker.com/u/vllm)):
  - `vllm/vllm-openai:v0.35.0` (CUDA, amd64 + arm64)
  - `vllm/vllm-openai-rocm:v0.35.0`
  - `vllm/vllm-openai-xpu:v0.35.0` (Intel)
  - `vllm/vllm-openai-cpu:v0.35.0`
  - AMD also publishes `rocm/vllm:rocm10.2.0_ubuntu24.04_py3.14-pytorch_2.14.0_vllm-0.32.0`.
- **Run:**

  ```sh
  docker run --gpus all --ipc=host -v hf:/root/.cache/huggingface -e HF_TOKEN \
    vllm/vllm-openai:v0.35.0 --model Qwen/Qwen3-0.6B
  ```

  ([docker docs](https://docs.vllm.ai/en/latest/deployment/docker.html))
- **API** ([online serving](https://docs.vllm.ai/en/latest/serving/online_serving/)):
  - `/v1/completions`, `/v1/chat/completions`, `/v1/responses`, `/v1/embeddings`
  - `/v1/audio/transcriptions` and `/v1/audio/translations` (Whisper and other ASR models)
  - `/v1/realtime`, `/v1/messages`, `/v1/rerank`, `/score`, `/pooling`, `/classify`, `/tokenize`
  - `/v1/models`, `/health` (liveness), `/health_generate` (readiness), `/metrics`, `/version`
- **Model management:** **one model per process**, downloaded from HF at startup. There is no pull or delete
  API, so the driver must manage container lifecycle per model. Sleep mode (`/sleep`, `/wake_up`) is only
  available in dev mode. LoRA hot-load exists.
- **Load-time params:**
  - `--max-model-len`
  - `--gpu-memory-utilization` (default 0.9; **it pre-allocates that fraction of VRAM**)
  - `--tensor-parallel-size`, `--dtype`, `--quantization`, `--kv-cache-dtype`
  - `--max-num-seqs`, `--enable-prefix-caching`, `--served-model-name`
  - `--api-key`, `--enforce-eager`, `--cpu-offload-gb`
- **Per-request:** OpenAI fields plus the extras `top_k`, `min_p`, `repetition_penalty`, `seed`,
  `guided_json` / structured outputs, `stop_token_ids`, `ignore_eos`.
- **Verdict:** the best throughput for many concurrent users on ≥ 16 GB NVIDIA/AMD GPUs, and the backend
  PaddleOCR-VL officially uses. It is heavyweight (images over 10 GB, slow start, VRAM pre-allocation) and unsuited
  to CPU or small iGPUs. Plan it for v2.

### 1.6 Hugging Face Text Embeddings Inference (TEI)

- **License:** Apache-2.0, Hugging Face. 5.2k stars. **v1.10.1** (2026-12-02).
- **Images** (`ghcr.io/huggingface/text-embeddings-inference:<tag>`, verified). Pick the tag per GPU
  architecture:

  | GPU / platform | tag |
  |---|---|
  | CPU | `cpu-1.10.1` (also `cpu-arm64-1.10.1`, `cpu-ipex-1.10.1`) |
  | Turing (T4, RTX 20xx) | `turing-1.10.1` |
  | Ampere 80 (A100) | `1.10.1` |
  | Ampere 86 | `86-1.10.1` |
  | Ada | `89-1.10.1` |
  | Hopper | `hopper-1.10.1` |
  | Blackwell | `100-1.10.1`, `120-1.10.1`, `121-1.10.1` |
  | AMD Instinct only | `rocm-1.10.1` |
  | Intel GPU | `xpu-ipex-1.10.1` |

  Each tag also has a `-grpc` variant.
- **API:**
  - Native: `/embed`, `/embed_sparse`, `/rerank`, `/predict`, `/tokenize`, `/info`, `/health`, `/metrics`.
  - OpenAI-compatible: `/v1/embeddings`.
- **Params:** `--model-id`, `--revision`, `--dtype`, `--pooling`, `--max-batch-tokens`,
  `--max-concurrent-requests`, `--max-client-batch-size`, `--auto-truncate`, `--default-prompt(-name)`,
  `--served-model-name`, `--api-key`, `--payload-limit`.
  ([README](https://github.com/huggingface/text-embeddings-inference))
- **Model management:** one model per container, downloaded at start.
- **Verdict:** not needed for v1, because Ollama serves nomic-embed, bge-m3, qwen3-embedding, embeddinggemma and
  all-minilm. Add TEI when you need **rerankers** (bge-reranker, Qwen3-Reranker) or high-volume batch embedding.

### 1.7 whisper.cpp server (STT, v1)

- **License:** MIT, ggml-org. 56.1k stars. **v1.9.6** (2026-11-23).
- **Images** ([README Docker section](https://github.com/ggml-org/whisper.cpp#docker)):
  - `ghcr.io/ggml-org/whisper.cpp:main`, `main-cuda`, `main-vulkan`, `main-intel`, `main-musa`, `main-arm64`.
  - **There are no version tags, only commit SHAs.** The v1.9.6 tag commit is
    `96ec4d9823e9d0211944172da35f9f29134af990`, so the verified pinned tags are:
    - `ghcr.io/ggml-org/whisper.cpp:main-96ec4d9823e9d0211944172da35f9f29134af990`
    - `ghcr.io/ggml-org/whisper.cpp:main-cuda-96ec4d9823e9d0211944172da35f9f29134af990`
    - `ghcr.io/ggml-org/whisper.cpp:main-vulkan-96ec4d9823e9d0211944172da35f9f29134af990`
    - `ghcr.io/ggml-org/whisper.cpp:main-intel-96ec4d9823e9d0211944172da35f9f29134af990`
  - A ROCm Dockerfile exists, but no ROCm image is published. Use Vulkan on AMD.
  - The image entrypoint is `bash -c`, so pass the command
    `"whisper-server -m /models/ggml-large-v3-turbo-q5_0.bin --host 0.0.0.0 --port 8080 --convert"`. ffmpeg is
    included in the image.
- **API** ([server README](https://github.com/ggml-org/whisper.cpp/tree/master/examples/server)):
  - `POST /inference` (multipart): `file`, `temperature`, `temperature_inc`, `prompt`, `carry_initial_prompt`,
    `language`, `translate`, `response_format` = `json` | `text` | `srt` | `vtt` | `verbose_json`.
  - `POST /load` with `model=<path>` swaps the model.
  - `GET /health`
  - This is **not** OpenAI paths, but the field names are almost identical, so the gateway maps
    `/v1/audio/transcriptions` to `/inference` trivially. `--inference-path /v1/audio/transcriptions` even makes
    the path match.
- **Params (CLI, at load):**
  - `-t` threads, `-p` processors, `-ng/--no-gpu`, `-fa`
  - `-l` language (default `en`; set `auto`)
  - `-bo` best-of, `-bs` beam size, `-ac` audio context, `-mc` max context
  - `-sow`, `-ml`, `-nth` no-speech threshold, `-sns`
  - `--vad -vm <silero model>` with VAD thresholds
  - `-tdrz` (tinydiarize), `-dtw`
- **Model management:** none built in. The node agent downloads `ggml-*.bin` from
  [`ggerganov/whisper.cpp` on HF](https://huggingface.co/ggerganov/whisper.cpp) (sizes in §3.5) into a volume,
  then restarts the server or calls `/load`.
- **Auth:** none. The README warns to run it sandboxed because it handles uploads and ffmpeg, so use an internal
  network and a non-root user.
- **Concurrency:** requests are processed sequentially per process. Scale by running N containers.

### 1.8 faster-whisper based servers (alternatives for STT)

- **speaches** (formerly faster-whisper-server). MIT, 3.8k stars.
  - Images: `ghcr.io/speaches-ai/speaches:0.9.0-rc.3-cuda` (also `-cuda-12.6.3`, `-cpu`, `latest-cuda`,
    `latest-cpu`).
  - **Best API shape** ([openapi.json](https://github.com/speaches-ai/speaches/blob/master/docs/openapi.json)):
    `/v1/audio/transcriptions` (SSE streaming), `/v1/audio/translations`, `/v1/audio/speech` (Kokoro, Piper),
    `/v1/models`, `POST/DELETE /v1/models/{id}` (download from HF / delete), `/v1/registry`, `/api/ps` (loaded
    models), `POST/DELETE /api/ps/{id}` (load/unload), `/v1/realtime`, `/health`.
  - Env vars: `STT_MODEL_TTL` (300 s), `WHISPER__INFERENCE_DEVICE`, `WHISPER__COMPUTE_TYPE`,
    `WHISPER__CPU_THREADS`, `API_KEY`, `PRELOAD_MODELS`.
  - **Drawbacks:** CUDA-only GPU (CTranslate2 has no ROCm/Intel), the last release is an RC from 2025-12, there
    have been no human commits since 2026-04-18, and there is one main maintainer. It bundles Piper TTS, whose
    upstream is now GPL-3.0.
  - **Verdict:** offer it as an optional "community" driver. Do not make it the default.
- **whisper-asr-webservice** (`onerahmet/openai-whisper-asr-webservice:v2.0.1-gpu`, MIT). Its API is `/asr` and
  `/detect-language`, with a single model set via env `ASR_MODEL`. It is not OpenAI-compatible. Skip it.
- **vLLM** also serves `openai/whisper-large-v3(-turbo)` on `/v1/audio/transcriptions`. That is a GPU option for
  v2.

### 1.9 PaddleOCR / PaddleOCR-VL (OCR and document parsing)

- **License:** Apache-2.0 for code and weights. Baidu PaddlePaddle. 94.2k stars. **PaddleOCR v3.8.0**
  (2026-12-03). The default VL model is now **PaddleOCR-VL-1.8** (0.9B) with PP-DocLayoutV4. The `v1`, `v1.5`,
  `v1.6` and `v1.8` pipelines can all be selected.
  ([PaddleOCR-VL docs](https://www.paddleocr.ai/latest/en/version3.x/pipeline_usage/PaddleOCR-VL.html))
- **Official serving is a two-container compose** (`compose.yaml` + `.env` from the PaddleOCR repo):
  - `paddleocr-vl-api` (pipeline, FastAPI/uvicorn on **:8080**):
    `ccr-2vdh3abv-pub.cnc.bj.baidubce.com/paddlepaddle/paddleocr-vl:paddleocr3.8-nvidia-gpu` (`-offline` variant
    has the models baked in).
  - `paddleocr-vlm-server` (VLM inference, OpenAI-style `/v1` on :8118):
    `ccr-2vdh3abv-pub.cnc.bj.baidubce.com/paddlepaddle/paddleocr-genai-vllm-server:paddleocr3.8-nvidia-gpu-vllm0.19.0`
    (or `paddleocr-genai-fastdeploy-server:latest-nvidia-gpu`).
  - `.env` settings: `API_IMAGE_TAG_SUFFIX`, `VLM_BACKEND=vllm|fastdeploy`, `VLM_IMAGE_TAG_SUFFIX`.
  - **The images live on Baidu Cloud's registry (Beijing), not Docker Hub.** Mirror them into your own registry,
    or build them yourself.
  - Classic PP-OCRv5 / PaddleX high-performance serving (Triton):
    `ccr-2vdh3abv-pub.cnc.bj.baidubce.com/paddlex/hps:paddlex3.8-cpu` and `…:paddlex3.8-gpu`.
- **Pipeline API:**
  - `POST /layout-parsing` takes JSON `{file: <url|base64>, fileType: 0 (pdf) | 1 (image), …}`. Options:
    `useDocOrientationClassify`, `useDocUnwarping`, `useLayoutDetection`, `useChartRecognition`,
    `useSealRecognition`, `layoutThreshold`, `temperature`, `topP`, `maxPixels`, `maxNewTokens`,
    `prettifyMarkdown`, `mergeTables`, `relevelTitles`, `restructurePages`, `outputFormats`, `visualize`.
  - The response is `{logId, errorCode, errorMsg, result: {layoutParsingResults[]: {prunedResult,
    markdown{text, images}, outputImages, …}, dataInfo}}`.
  - `POST /restructure-pages`
  - The classic OCR pipeline (`paddlex --serve --pipeline OCR`) exposes `POST /ocr`.
  - No documented health route. Use a TCP check or a tiny `/layout-parsing` probe.
- **Hardware:**
  - The Docker images need **NVIDIA** with compute capability ≥ 7.0 and a CUDA 12.6+ driver (vLLM backend; SGLang
    and FastDeploy need CC 8.0–<12).
  - AMD and Intel Arc are supported only with PaddlePaddle + vLLM on a manual install, which has separate
    tutorials.
  - CPU works through the manual install with PaddlePaddle or Transformers, or through llama.cpp. **No CPU Docker
    image is published for the VL pipeline.**
- **Interesting combo:** Paddle publishes `PaddlePaddle/PaddleOCR-VL-1.8-GGUF` (plus 1.5 and 1.6). The pipeline
  can use a **llama.cpp server** as its VL backend (`--vl_rec_backend llama-cpp-server --vl_rec_server_url
  http://…:8118/v1`). This allows a CPU/Vulkan/ROCm path: the modelbox llama.cpp driver hosts the VLM and a slim
  PaddleOCR pipeline container does layout. The GGUF alone only does **element-level** OCR (prompts `OCR:`,
  `Table Recognition:`, `Formula Recognition:`, `Chart Recognition:`, `Seal Recognition:`, `Spotting:`). Page-level
  parsing needs PP-DocLayoutV4.
  ([GGUF card](https://huggingface.co/PaddlePaddle/PaddleOCR-VL-1.8-GGUF))
- **Verdict:** ship it as an optional "document parsing" driver for NVIDIA nodes, using the official compose with
  pinned tags mirrored to ghcr. For the simple case, v1 OCR goes through Ollama VLMs (`glm-ocr`).

### 1.10 Docling / docling-serve (document conversion alternative)

- **License:** MIT. IBM Research, hosted by LF AI & Data. docling has 71.8k stars; docling-serve is at
  **v1.41.0**.
- **Images** ([README](https://github.com/docling-project/docling-serve)):
  - `ghcr.io/docling-project/docling-serve-cpu:v1.41.0` (4.4 GB) and `ghcr.io/docling-project/docling-serve:v1.41.0`
    (8.7 GB amd64), also on `quay.io/docling-project/…`.
  - CUDA: `docling-serve-cu13` / `-cu132` (version tags only; the README references v1.42.0, which was not yet
    released on GH at check time). `-cu128:v1.41.0` still exists but is retired.
  - ROCm images are not published.
- **API:** `POST /v1/convert/source`, `POST /v1/convert/file`, async task endpoints, `/health`, UI at `/ui`, port
  5001. Auth: `DOCLING_SERVE_API_KEY` (header `X-Api-Key`).
- **Pipelines:** a standard layout + table model pipeline (CPU-friendly), OCR engines (EasyOCR, Tesseract,
  RapidOCR), and a VLM pipeline (granite-docling-258M local, or a remote OpenAI-compatible VLM such as Ollama
  with `DOCLING_SERVE_ENABLE_REMOTE_SERVICES=true`).
- **Verdict:** a reputable, CPU-capable alternative for "PDF/DOCX to Markdown/JSON" office workflows. It is a
  good second document driver, and better than PaddleOCR on nodes without NVIDIA GPUs.

### 1.11 Rejected or deferred

- **olmOCR:** batch CLI pipeline on vLLM, not a service. Its model `allenai/olmOCR-2-7B-1025` (Apache-2.0) can be
  served via vLLM later.
- **GLM-OCR SDK:** use the model via Ollama (`glm-ocr`) instead.
- **LocalAI:** functionally competes with modelbox. Using it as a driver would nest two orchestrators.
- **TGI:** archived.
- **Piper:** GPL-3.0 successor.
- **xOllama / community Whisper builds on ollama.com:** not upstream.

---

## 2. Recommendation for v1

1. **Ollama** is the primary driver for chat, completion, vision, embeddings and VLM-OCR.
   - It is the only engine with a complete, stable model-management API: pull with progress, list, show with
     capabilities, delete, ps with VRAM placement, and keep-alive load/unload. It has a curated library with
     correct templates, OpenAI/Anthropic-compatible endpoints, and one image family for CPU, CUDA, ROCm and
     Vulkan (Intel/AMD).
   - The catalog maps model templates to Ollama tags. Per-model defaults go into `options` on each proxied
     request, or into a derived model via `/api/create` with `PARAMETER` lines.
   - Set `OLLAMA_NO_CLOUD=1`, `OLLAMA_KEEP_ALIVE`, `OLLAMA_MAX_LOADED_MODELS`, `OLLAMA_NUM_PARALLEL`,
     `OLLAMA_FLASH_ATTENTION=1` and `OLLAMA_KV_CACHE_TYPE=q8_0` from node settings.
2. **whisper.cpp server** handles speech-to-text.
   - Ollama cannot run Whisper. Its transcription endpoint only serves audio-LLMs under non-permissive licenses.
   - whisper.cpp is the most reputable permissive STT server (ggml-org, MIT), runs well on CPU (tiny/base/small
     quantised models) and has CUDA/Vulkan/Intel images.
   - The driver must implement model download (HF `ggerganov/whisper.cpp`), one container per active model or
     `/load` swapping, and OpenAI field mapping.
3. **OCR in v1** runs through Ollama VLMs: `glm-ocr` (MIT, 2.7 GB), `deepseek-ocr` (MIT, 6.7 GB), plus general
   VLMs (gemma4, qwen3.5, qwen3-vl). The gateway's `ocr` tool is a chat call with a fixed prompt (for GLM-OCR,
   `Text Recognition:`, `Table Recognition:`, `Formula Recognition:`) and returns Markdown.
4. **Embeddings in v1** go through Ollama (`/api/embed` and `/v1/embeddings`, with batching, `dimensions` and
   `truncate`).
5. **Planned next (v1.x):**
   - **PaddleOCR-VL** official serving on NVIDIA nodes for high-quality layout-aware document parsing.
   - **docling-serve** for CPU document conversion.
   - **llama.cpp server** as a second LLM driver (rerank, HF-GGUF, Intel SYCL, PaddleOCR-VL GGUF backend).
   - **TEI** for rerank and bulk embeddings.
   - **vLLM** for multi-user GPU nodes (v2).
   - TTS: Ollama `/v1/audio/speech` (Linux support since 0.40.13), or Kokoro-FastAPI (Apache-2.0) for Kokoro-82M.

**Driver abstraction implied by this research.** Each driver implements the following:

- `capabilities()`
- `listModels()`, `pull(id) → progress stream`, `delete(id)`
- `load(id, loadParams)` / `unload(id)`, `loaded() → [{id, vram, ram, expires}]`
- `health()`
- `proxy(request)`: OpenAI-shaped in, native out

There are two lifecycle styles:

- **(a) Multi-model daemon:** Ollama, llama.cpp router mode, speaches.
- **(b) One-model-per-container:** whisper.cpp, vLLM, TEI, PaddleOCR. The node agent starts and stops
  containers per model, and the driver's `pull` downloads files into a shared volume.

---

## 3. Model catalog candidates

Sizes are the **download size** (sum of layers from `registry.ollama.ai/v2/library/<name>/manifests/<tag>`,
which is exact). RAM is roughly download size plus KV cache plus about 0.5–1 GB of runtime overhead at a 4–8k
context. Gemma's official numbers come from [gemma.ai](https://gemma.ai/models/gemma-4/) and cover weights only
(+20%) at Q4_0. License tags are from the Hugging Face API.

### 3.1 Gemma 4 (verified to exist; Apache-2.0)

Google moved Gemma 4 to **Apache-2.0** (HF `license:apache-2.0` on all `google/gemma-4-*` repos). Gemma 3 and
EmbeddingGemma remain under the "Gemma terms".

| Variant | Ollama tag | Download | Official mem Q4_0 | Context | Input | HF id |
|---|---|---|---|---|---|---|
| E2B | `gemma4:e2b` (q4_K_M; also `e2b-it-qat` 4.3 GB, `e2b-it-q8_0` 6.0 GB) | 4.59 GB | 2.9 GB | 128K | text, image (audio on HF/MLX) | `google/gemma-4-E2B-it` |
| E4B | `gemma4:e4b` (= `gemma4:latest`) | 6.58 GB | 4.5 GB | 128K | text, image (audio on HF/MLX) | `google/gemma-4-E4B-it` |
| 12B | `gemma4:12b` (also `12b-it-qat` 7.2 GB) | 8.02 GB | 6.7 GB | 256K | text, image (audio on HF/MLX) | `google/gemma-4-12B-it` |
| 26B A4B MoE | `gemma4:26b` (= `26b-a4b`) | 18.73 GB | 14.4 GB | 256K | text, image | `google/gemma-4-26B-A4B-it` |
| 31B dense | `gemma4:31b` | 20.39 GB | 17.5 GB | 256K | text, image | `google/gemma-4-31B-it` |

Notes:

- The Ollama gemma4 manifests include `projector` (vision) and `draft` (MTP speculative decoding) layers. That is
  why the E2B download is larger than Google's weights-only figure.
- Ollama lists only Text and Image input on Linux. Gemma 4 audio is supported on Ollama's MLX engine (Apple),
  per the v0.33.3 release notes.
- Google also publishes `*-qat-q4_0-gguf` repos (e.g. `google/gemma-4-12B-it-qat-q4_0-gguf`) for llama.cpp.
- Recommended office default: **`gemma4:e4b`** for 8–12 GB machines, and **`gemma4:12b`** for a 12–16 GB GPU.

### 3.2 Other chat / vision LLMs (Ollama)

| Model | Ollama tag | Download | License | Tags |
|---|---|---|---|---|
| Qwen3 0.6B / 1.7B / 4B / 8B | `qwen3:0.6b` / `1.7b` / `4b` / `8b` | 0.52 / 1.36 / 2.5 / 5.23 GB | Apache-2.0 | chat, tools, thinking |
| Qwen3.5 0.8B / 2B / 4B / 9B | `qwen3.5:0.8b` / `2b` / `4b` / `9b` | 1.32 / 2.68 / 3.32 / 6.55 GB | Apache-2.0 | chat, **vision**, tools |
| Qwen3-VL 2B / 4B / 8B | `qwen3-vl:2b` / `4b` / `8b` | 1.89 / 3.34 / 6.19 GB | Apache-2.0 | vision, ocr-capable |
| Qwen2.5 0.5B | `qwen2.5:0.5b` | 0.40 GB | Apache-2.0 | chat (CI) |
| Llama 3.2 1B / 3B | `llama3.2:1b` / `3b` | 1.32 / 2.02 GB | Llama 3.2 Community (not OSI) | chat |
| Llama 3.1 8B | `llama3.1:8b` | 4.92 GB | Llama 3.1 Community | chat, tools |
| Mistral 7B | `mistral:7b` | 4.37 GB | Apache-2.0 | chat |
| Ministral 3 3B / 8B | `ministral-3:3b` / `8b` | 2.95 / 6.02 GB | Apache-2.0 | chat, vision, tools |
| Mistral Small 3.2 24B | `mistral-small3.2:24b` | 15.18 GB | Apache-2.0 | chat, vision |
| Phi-4-mini 3.8B | `phi4-mini:3.8b` | 2.49 GB | MIT | chat |
| Phi-4 14B | `phi4:14b` | 9.05 GB | MIT | chat |
| Granite 4 350M / micro (3B) | `granite4:350m` / `granite4:micro` | 0.71 / 2.1 GB | Apache-2.0 | chat, tools |
| SmolLM2 135M / 360M | `smollm2:135m` / `360m` | 0.27 / 0.73 GB | Apache-2.0 | chat (CI) |
| Gemma 3 270M / 1B / 4B | `gemma3:270m` / `1b` / `4b` | 0.29 / 0.81 / 3.35 GB | Gemma terms | chat (4B: vision) |
| gpt-oss 20B | `gpt-oss:20b` | 13.79 GB | Apache-2.0 | chat, tools, thinking |
| OLMo 3 7B | `olmo-3:7b` | 4.47 GB | Apache-2.0 | chat (fully open) |

### 3.3 Embedding models (Ollama; all verified)

| Model | Ollama tag | Download | Dims | License | Notes |
|---|---|---|---|---|---|
| all-MiniLM-L6-v2 | `all-minilm:22m` (`:33m` = L12) | 0.05 GB | 384 | Apache-2.0 | **CI** |
| granite-embedding 30M | `granite-embedding:30m` | 0.06 GB | 384 | Apache-2.0 | CI, English |
| nomic-embed-text v1.5 | `nomic-embed-text` | 0.27 GB | 768 (Matryoshka) | Apache-2.0 | needs `search_query:` / `search_document:` prefixes |
| nomic-embed-text v2 MoE | `nomic-embed-text-v2-moe` | 0.96 GB | 768 | Apache-2.0 | multilingual |
| EmbeddingGemma 300M | `embeddinggemma:300m` | 0.62 GB | 768 (MRL) | Gemma terms | multilingual |
| Qwen3-Embedding 0.6B / 4B | `qwen3-embedding:0.6b` / `4b` | 0.64 / 2.5 GB | 1024 / 2560 | Apache-2.0 | strong multilingual, **recommended default** |
| BGE-M3 | `bge-m3` | 1.16 GB | 1024 | MIT | multilingual, 8k context |
| mxbai-embed-large | `mxbai-embed-large` | 0.67 GB | 1024 | Apache-2.0 | English |
| snowflake-arctic-embed2 | `snowflake-arctic-embed2` | 1.16 GB | 1024 | Apache-2.0 | multilingual |

### 3.4 OCR / document models

| Model | Driver / id | Size | License | Notes |
|---|---|---|---|---|
| GLM-OCR (0.9B) | Ollama `glm-ocr` / HF `zai-org/GLM-OCR` | 2.66 GB | MIT | **v1 default OCR**. Prompts `Text Recognition:`, `Table Recognition:`, `Figure Recognition:`. Reported OmniDocBench v1.5 score ≈ 94.6 (third-party write-ups) |
| DeepSeek-OCR (3B) | Ollama `deepseek-ocr` / HF `deepseek-ai/DeepSeek-OCR` | 6.69 GB | MIT | heavier alternative |
| PaddleOCR-VL-1.8 (0.9B) | PaddleOCR serving (vLLM) / HF `PaddlePaddle/PaddleOCR-VL-1.8`; GGUF `PaddlePaddle/PaddleOCR-VL-1.8-GGUF` for llama.cpp | ≈ 2 GB weights; GPU stack ≥ 8 GB VRAM recommended | Apache-2.0 | needs the layout pipeline for full pages. Earlier versions: `PaddleOCR-VL` (1.0), `-1.5`, `-1.6` |
| PP-OCRv5 (classic det + rec) | PaddleX serving `/ocr` | ~100 MB (server) / ~20 MB (mobile) | Apache-2.0 | CPU-friendly classic OCR with boxes |
| granite-docling-258M | docling-serve VLM pipeline / HF `ibm-granite/granite-docling-258M` | ~0.5 GB | Apache-2.0 | doc to DocTags/Markdown |
| olmOCR-2-7B-1025 | vLLM / HF `allenai/olmOCR-2-7B-1025` | ~16 GB bf16 | Apache-2.0 | GPU only, v2 |
| Qwen3-VL / Qwen3.5 / Gemma 4 | Ollama | see §3.2 | Apache-2.0 | general VLMs do decent OCR plus understanding |

### 3.5 Whisper (whisper.cpp ggml files, HF `ggerganov/whisper.cpp`; MIT weights from OpenAI)

| Model | File (full / q8_0 / q5) | Disk | RAM (approx.) | Notes |
|---|---|---|---|---|
| tiny / tiny.en | `ggml-tiny.bin` / `-q8_0` / `-q5_1` | 78 / 44 / 32 MB | ~0.3 GB | **CI** |
| base / base.en | `ggml-base.bin` / … | 148 / 82 / 60 MB | ~0.4 GB | CI / weak CPU |
| small / small.en | `ggml-small.bin` / … | 488 / 264 / 190 MB | ~0.9 GB | good CPU default |
| medium / medium.en | `ggml-medium.bin` / … q5_0 | 1534 / 823 / 539 MB | ~2.1 GB | |
| large-v3-turbo | `ggml-large-v3-turbo.bin` / `-q8_0` / `-q5_0` | 1625 / 874 / 574 MB | ~1.5–2.5 GB | **recommended default** (multilingual, fast) |
| large-v3 | `ggml-large-v3.bin` / `-q5_0` | 3095 / 1081 MB | ~3.9 GB | best quality |

For faster-whisper / speaches the CTranslate2 conversions are `Systran/faster-whisper-large-v3`,
`deepdml/faster-whisper-large-v3-turbo-ct2` and `Systran/faster-distil-whisper-large-v3` (all MIT).
NVIDIA `parakeet-tdt-0.6b-v3` is CC-BY-4.0, which is permissive with attribution, but there is no reputable
permissive server image for it. Skip.

### 3.6 TTS (later)

- Kokoro-82M (`hexgrad/Kokoro-82M`, Apache-2.0) via Kokoro-FastAPI or speaches.
- Ollama `/v1/audio/speech` with `lfm3-audio`: LFM Open License, which is not permissive. Flag it as
  "non-commercial threshold".
- Avoid Piper voices via piper1-gpl (GPL-3.0).

### 3.7 Tiny models for CI (CPU-only VM, 5 GB RAM)

All of these fit comfortably. Run at most two models at a time with `num_ctx` ≤ 2048.

| Capability | Model | Size |
|---|---|---|
| chat | `smollm2:135m` | 0.27 GB |
| chat (Gemma terms) | `gemma3:270m` | 0.29 GB |
| chat | `qwen2.5:0.5b` | 0.40 GB |
| chat, thinking | `qwen3:0.6b` | 0.52 GB |
| chat, tools | `granite4:350m` | 0.71 GB |
| embeddings | `all-minilm:22m` | 46 MB |
| embeddings | `granite-embedding:30m` | 62 MB |
| embeddings | `nomic-embed-text` | 0.27 GB |
| vision | `qwen3.5:0.8b` | 1.32 GB (smallest vision-capable library model found) |
| stt | `ggml-tiny.en-q5_1.bin` / `ggml-tiny-q5_1.bin` | 32 MB (whisper.cpp CPU image) |
| ocr | `glm-ocr` (2.66 GB) or `qwen3.5:0.8b` | slow on CPU; mark the OCR e2e test as optional/nightly |

Suggested e2e default set: `smollm2:135m` + `all-minilm:22m` + `ggml-tiny.en-q5_1`, about 350 MB total. The
`ollama/ollama` image itself is 3.5 GB compressed, so cache it in CI.

---

## 4. MCP

- **Current spec: `2026-07-28`** (released 2026-07-28, the latest tag in
  [modelcontextprotocol/modelcontextprotocol](https://github.com/modelcontextprotocol/modelcontextprotocol)).
  Previous: `2025-11-25`. [Changelog](https://modelcontextprotocol.io/specification/2026-07-28/changelog)
- **Major changes in 2026-07-28, relevant for the gateway:**
  - **Stateless protocol.**
    - No `initialize` handshake and no `Mcp-Session-Id`.
    - Every request carries `_meta.io.modelcontextprotocol/protocolVersion` and `clientCapabilities`.
    - New mandatory `server/discover` RPC.
    - Cross-call state uses explicit server-minted handles passed as tool arguments.
  - **Streamable HTTP** ([transport spec](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http)):
    - A single POST endpoint (e.g. `/mcp/<model>`).
    - The client sends `Accept: application/json, text/event-stream`.
    - The server answers with a JSON response or a **per-request** SSE stream that carries
      `notifications/progress` before the final result.
    - The GET stream is removed. GET and DELETE get `405`.
    - No `Last-Event-ID` resumability.
    - **Closing the SSE stream means cancellation.**
    - Required headers: `MCP-Protocol-Version`, `Mcp-Method`, and `Mcp-Name` (for `tools/call`). The server must
      validate that they match the body (otherwise `400`, `-32020 HeaderMismatch`).
    - Send `X-Accel-Buffering: no` on SSE.
    - Servers **MUST** validate `Origin` (respond `403`) and **SHOULD** authenticate all connections.
  - Long-lived change notifications go through `subscriptions/listen`.
  - Server-to-client requests are replaced by MRTR (`InputRequiredResult`).
  - Every result carries `resultType`. List results carry `ttlMs` and `cacheScope`.
  - Roots, Sampling and Logging are **deprecated**. Dynamic Client Registration is deprecated in favour of
    Client ID Metadata Documents.
  - Tool `inputSchema` / `outputSchema` may use any JSON Schema 2020-12 keyword, and `structuredContent` can be
    any JSON value.
- **Compatibility:** many deployed clients still speak `2025-06-18` / `2025-11-25` (stateful,
  `initialize`-based). The Go SDK negotiates both, so serve both through the SDK and don't hand-roll the
  transport.
- **Official Go SDK:** [`github.com/modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk),
  maintained by the MCP org together with the Go team.
  - **v1.9.1** (2026-12-07). v1.0.0 introduced the API stability guarantee.
  - v1.7.0+ supports spec 2026-07-28 plus 2025-11-25, 2025-06-18, 2025-03-26 and 2024-11-05.
  - Requires **Go 1.26**. 5.5k stars.
  - License: Apache-2.0 for new contributions, existing code MIT.
  - Packages: `mcp` (server/client, `mcp.NewServer`, typed `mcp.AddTool` with schema inference,
    `NewStreamableHTTPHandler`), `auth` (`auth.RequireBearerToken(verifier, opts)` middleware,
    `auth.TokenInfoFromContext`, `ProtectedResourceMetadataHandler` for RFC 9728), `oauthex`, `jsonrpc`.
  - v1.9.0 hardened spec compliance (SEP-2243 headers, MRTR, OAuth/OIDC validation) and added
    `MCPGODEBUG` flags to revert behaviours.
- **Auth best practice for modelbox:**
  - Authorization is optional in the MCP spec. When used over HTTP, tokens go in `Authorization: Bearer <token>`
    and never in the query string.
  - Return `401` with `WWW-Authenticate` (optionally `resource_metadata=` per RFC 9728).
  - **Never pass tokens through to drivers**: validate them at the gateway, and use separate credentials to the
    nodes.
  - Tokens must be issued for this server (audience). Use least-privilege scopes, e.g. one API key per model or
    a model set, with a `mcp`/`openai` capability scope.
  - Validate `Origin`. Rate-limit per key.
  - Minted state handles (if any) must be bound to the authenticated principal.
  - v1 can use opaque random API keys (store a hash, compare in constant time) through
    `auth.RequireBearerToken`. OAuth 2.1 / CIMD can come later for claude.ai-style remote connectors.
  - [Security best practices](https://modelcontextprotocol.io/specification/2026-07-28/basic/security_best_practices)
- **Recommended tools per model type.** Keep tool lists deterministic (the spec says SHOULD), give each tool an
  `outputSchema`, and return `structuredContent` plus a text fallback.

  | Model capability | Tool | Inputs | Output |
  |---|---|---|---|
  | chat | `chat` | `messages[]` or `prompt`, `system?`, `temperature?`, `max_tokens?`, `json_schema?` | text (+ usage) |
  | completion | `complete` | `prompt`, `max_tokens?`, `stop?` | text |
  | vision | `describe_image` / `ask_image` | `image` (base64 or URL fetched by gateway with an SSRF guard), `question` | text |
  | embeddings | `embed` | `input: string \| string[]`, `dimensions?` | `{embeddings: number[][], dims, model}` |
  | embeddings | `similarity` (convenience) | `query`, `documents[]`, `top_k?` | ranked list |
  | ocr | `ocr` | `file` (image/PDF base64 or resource URI), `mode: text\|table\|formula\|markdown`, `pages?` | markdown + per-page structured blocks |
  | document | `parse_document` | `file`, `output: markdown\|json` | markdown / layout JSON |
  | stt | `transcribe` | `audio` (base64 or resource), `language?`, `prompt?`, `timestamps?: none\|segment` | `{text, language, segments?}` |
  | stt | `translate_audio` | as above | English text |
  | tts | `speak` | `text`, `voice?`, `format?` | audio content block (base64 wav) |

  Long-running work (OCR of long PDFs, long audio) should emit `notifications/progress` on the per-request SSE
  stream. Large binary input works better as an upload to the gateway, which returns a handle or URI the tool
  accepts, than as base64 in JSON-RPC.

---

## 5. OpenAI-compatible gateway surface

**Endpoints to expose in v1** ([OpenAI API reference](https://platform.openai.com/docs/api-reference)):

| Endpoint | Purpose | Driver mapping |
|---|---|---|
| `GET /v1/models`, `GET /v1/models/{id}` | catalog of *deployed* models | aggregated by the gateway. Add non-standard fields (`capabilities`, `node`, `status`) under an `x_modelbox` object |
| `POST /v1/chat/completions` | chat, vision (image_url as data URL), tools, `response_format` json_schema | Ollama `/v1/chat/completions` (or `/api/chat` to reach all `options`); llama.cpp/vLLM native OpenAI |
| `POST /v1/completions` | legacy text completion | Ollama / llama.cpp / vLLM |
| `POST /v1/embeddings` | `input` string or array, `dimensions`, `encoding_format` (float/base64) | Ollama `/api/embed` or `/v1/embeddings`; TEI `/v1/embeddings` |
| `POST /v1/audio/transcriptions` | multipart: `file`, `model`, `language`, `prompt`, `response_format` (json/text/srt/vtt/verbose_json), `temperature`, `timestamp_granularities[]`, `stream` | whisper.cpp `/inference` (field-compatible); speaches/vLLM native |
| `POST /v1/audio/translations` | to English | whisper.cpp `translate=true` |
| `POST /v1/audio/speech` (later) | TTS | Ollama / Kokoro-FastAPI |
| `POST /v1/responses` (later) | stateless subset only | Ollama/vLLM support it, but stateful features (`previous_response_id`) are unsupported in Ollama |
| `POST /v1/rerank` (later, Cohere/Jina-style, de-facto) | rerank | TEI / llama.cpp / vLLM |
| `POST /v1/ocr` (modelbox extension) | OCR / document parsing | Ollama VLM prompt / PaddleOCR `/layout-parsing` / docling `/v1/convert/file` |

Also consider `POST /v1/messages` (Anthropic) later, since Ollama, llama.cpp and vLLM all speak it natively.

**Gateway behaviour and tunables:**

- **Per-model routes:** `/<model-slug>/v1/...` and `/mcp/<model-slug>`, plus the global `/v1/...` with the
  `model` field. API keys are scoped to model sets.
- **Per-request params:** pass through the OpenAI params, and accept common extras (`top_k`, `min_p`,
  `repeat_penalty`/`repetition_penalty`, `seed`, `num_ctx`, `keep_alive`) under the top level or an `options`
  object, translated per driver. Template defaults are merged under request values, and admin-set limits
  (max_tokens, max context) are clamped on top.
- **Map errors** to the OpenAI error envelope
  `{"error":{"message","type","param","code"}}`. Map driver 503/queue-full to `429` or `503` with `Retry-After`.

**Streaming (SSE) considerations:**

1. OpenAI format: `Content-Type: text/event-stream`, events of the form `data: <json chunk>\n\n`, terminated by
   `data: [DONE]\n\n`. Chunks are `chat.completion.chunk` objects with `choices[].delta`. `role` comes only on
   the first chunk and `finish_reason` on its own last chunk (Ollama matches this since v0.32.6). With
   `stream_options.include_usage=true`, a final chunk carries `usage` and empty `choices`.
2. **Ollama native `/api/*` streams NDJSON, not SSE.** Either proxy Ollama's `/v1` endpoints (already SSE) or
   transcode NDJSON to SSE in the driver. Transcoding is needed if you use `/api/chat` to reach `num_ctx` and the
   other options. Alternatively, bake those options into a derived model via `/api/create` and keep using `/v1`.
3. Flush after every event (Go: `http.Flusher`). Disable compression and buffering for SSE, and set
   `Cache-Control: no-cache`, `Connection: keep-alive` and `X-Accel-Buffering: no`. Configure any reverse proxy
   (Traefik/nginx/Caddy) with buffering off and long read timeouts.
4. Send heartbeat comments (`: ping\n\n`) every ~15 s during long prefill or model load, so intermediaries don't
   cut idle connections. Model cold-load can take tens of seconds.
5. **Propagate client disconnects:** cancel the upstream request context, so Ollama/llama.cpp stop generating and
   free the slot. Also apply this to MCP, where closing the stream means cancel.
6. **Errors after the stream has started** can't change the HTTP status. Emit `data: {"error":{...}}` and then
   close the stream (OpenAI behaviour). Ollama ≥ 0.40.9 reports mid-stream failures for its Responses and
   Messages streams.
7. Tool-call deltas arrive as fragments in `delta.tool_calls[].function.arguments`. Pass them through unchanged,
   and don't re-chunk.
8. Transcription streaming (`stream=true` on `/v1/audio/transcriptions`) uses the event types
   `transcript.text.delta` and `transcript.text.done`. whisper.cpp has no streaming on `/inference`, so v1 can
   return non-streamed results for STT.
9. Count tokens and latency in the gateway (time to first token, tokens/s) from the final usage chunk or the
   native response stats. Ollama returns `eval_count`, `prompt_eval_count` and durations.
10. Enforce request body size limits per endpoint (audio and PDF uploads) and per-key concurrency. Make queueing
    visible: OpenAI clients retry on 429.

---

## Re-verification commands

```sh
gh api repos/ollama/ollama/releases/latest --jq .tag_name
curl -s "https://hub.docker.com/v2/repositories/ollama/ollama/tags?page_size=10&ordering=last_updated" | jq -r '.results[].name'
gh api repos/ggml-org/llama.cpp/releases/latest --jq .tag_name          # -> ghcr.io/ggml-org/llama.cpp:server-cuda-<tag>
gh api repos/ggml-org/whisper.cpp/git/ref/tags/<tag>  # deref annotated tag -> commit sha -> main-cuda-<sha>
gh api repos/huggingface/text-embeddings-inference/releases/latest --jq .tag_name
gh api repos/modelcontextprotocol/go-sdk/releases/latest --jq .tag_name
curl -s -H 'Accept: application/vnd.docker.distribution.manifest.v2+json' https://registry.ollama.ai/v2/library/gemma4/manifests/e4b | jq '[.layers[].size]|add'
```

## Sources

- Ollama: https://github.com/ollama/ollama, https://docs.ollama.com/api/openai-compatibility,
  https://docs.ollama.com/modelfile, https://docs.ollama.com/faq, https://docs.ollama.com/docker,
  https://docs.ollama.com/gpu, https://github.com/ollama/ollama/blob/main/docs/openapi.yaml,
  https://github.com/ollama/ollama/blob/main/api/types.go, https://ollama.com/library/gemma4/tags,
  https://hub.docker.com/r/ollama/ollama
- llama.cpp: https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md,
  https://github.com/ggml-org/llama.cpp/pkgs/container/llama.cpp
- vLLM: https://docs.vllm.ai/en/latest/deployment/docker.html, https://docs.vllm.ai/en/latest/serving/online_serving/
- TEI: https://github.com/huggingface/text-embeddings-inference
- whisper.cpp: https://github.com/ggml-org/whisper.cpp, https://github.com/ggml-org/whisper.cpp/tree/master/examples/server,
  https://huggingface.co/ggerganov/whisper.cpp
- speaches: https://speaches.ai/, https://github.com/speaches-ai/speaches
- PaddleOCR: https://www.paddleocr.ai/latest/en/version3.x/pipeline_usage/PaddleOCR-VL.html,
  https://huggingface.co/PaddlePaddle/PaddleOCR-VL-1.8-GGUF, https://recipes.vllm.ai/PaddlePaddle/PaddleOCR-VL
- Docling: https://github.com/docling-project/docling-serve
- Gemma 4: https://gemma.ai/models/gemma-4/, https://huggingface.co/google/gemma-4-E4B-it
- GLM-OCR: https://ollama.com/library/glm-ocr, https://huggingface.co/zai-org/GLM-OCR
- MCP: https://modelcontextprotocol.io/specification/2026-07-28/changelog,
  https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http,
  https://modelcontextprotocol.io/specification/2026-07-28/basic/security_best_practices,
  https://github.com/modelcontextprotocol/go-sdk
- OpenAI API: https://platform.openai.com/docs/api-reference
