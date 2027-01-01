# modelbox model templates

Every `*.yaml` file in this directory describes one **model template**: a model that installers can deploy
onto a node with one click. `cmd/catalog-gen` validates all templates and compiles them into
`catalog.json`, which is embedded into the dashboard binary as the trusted baseline catalog (see
`docs/ARCHITECTURE.md` section 5).

## Format

One template per file, file name = `<id>.yaml`. Unknown fields are rejected.

```yaml
id: gemma4-e4b                      # unique, lowercase, [a-z0-9.-]; equals the file name
name: "Gemma 4 E4B"                 # display name
vendor: "Google"
description: >-                     # one honest paragraph: what it is good (and bad) at, hardware hint
  ...
license: Apache-2.0                 # SPDX id where one exists; otherwise the model license name (Gemma, Llama-3.2-Community)
license_url: https://...            # the official license text or the model card that declares it
capabilities: [chat, vision, tools] # chat | completion | vision | embeddings | ocr | stt | tools | image-gen | image-edit | image-upscale | image-cutout | image-layers
driver: ollama                      # ollama | whispercpp | sdcpp | rembg
model_ref: { name: "gemma4:e4b", digest: "sha256:..." }
requirements: { ram: 8G, disk: 7G, vram: 0, prefers_gpu: true }
defaults: { num_ctx: 8192, temperature: 1.0, keep_alive: 30m }   # driver option names
limits: { num_ctx: { max: 131072 } }                               # callers may not exceed these
tags: [office, multilingual]
mcp_tools: [chat]                   # optional; derived from capabilities when absent
system_prompt: ""                   # optional fixed prompt (used by the OCR templates)
```

### `model_ref` per driver

- **ollama**: `name` is the library reference `<model>:<tag>` (always write the tag, also `:latest`);
  `digest` is the manifest digest (`sha256:` + 64 hex). It is optional for the validator but every template
  in this directory has one.
- **whispercpp**: `url` must point to `https://huggingface.co/<repo>/resolve/<full commit sha>/<file>` (pinned
  commit, never `main`), `sha256` is required (the file's LFS oid) and `filename` is the name stored on the node.
- **sdcpp**: `recipe` is the name of a recipe built into stable-diffusion.cpp (`GET /sdcpp/v1/recipes` of a running
  `sd-server`); `files` lists its parts, each with `role` (the recipe's slot), `url` (pinned commit, as above),
  `sha256`, `filename` and `size` in bytes. Only `.gguf` and `.safetensors`. Use the **same file and filename** for a part
  that several templates need (text encoder, VAE): nodes then store it once. Two recipes are modelbox's own:
  `upscale-esrgan` (role `upscaler`) and `upscale-kandinsky-flash` (roles `diffusion_model`, `vae`).
- **rembg**: `url` and `sha256` as for whisper.cpp, an `.onnx` file. `filename` must be `<model>.onnx` with the name of a
  rembg model, because rembg prepares the image depending on it: `isnet-general-use`, `birefnet-general`,
  `birefnet-general-lite`, `birefnet-portrait`, `silueta`, `u2net` or `u2netp`.

Only `https://` URLs on `huggingface.co` and `registry.ollama.ai` are accepted for model downloads.

### Requirements, defaults, limits

- `ram`: realistic resident memory while serving with the default context: weights + KV cache at
  `defaults.num_ctx` + about 0.5-1 GB runtime overhead (vision projector included). The scheduler reserves
  this amount on the node.
- `disk`: download size rounded up.
- `vram`: 0 unless the model cannot run without a GPU. `prefers_gpu: true` makes the scheduler pick GPU nodes
  first (the model still runs on CPU, just slowly).
- `defaults`: driver options applied when the caller does not set them. Use the vendor's recommended
  temperature (the value Ollama ships in the model's `params` layer is a good reference). Embedding models
  only need `keep_alive`. whisper.cpp templates use `language` (`auto` or a language code) and `temperature`; English-only (`.en`)
  models pin it with `limits: { language: { fixed: true } }`.
- sdcpp templates set `width`/`height` (the model's native size), `steps` and `cfg_scale` from the model card, and
  `max_megapixels` (which bounds the memory an image needs). `ram` is the largest part plus about 2-3 GB for computing:
  the parts are not in memory at the same time.
- `limits.num_ctx.max`: the model's real context window (Ollama shows it on the tags page). Large values
  are allowed; admins cap them further per node.

### Tags

Free-form, lowercase. Used so far: `office`, `multilingual`, `vision`, `ocr`, `embeddings`, `stt`, `image`,
`thinking`, `tiny`, `small`, `large`, `ci` (small enough for the CPU-only CI VM), `cpu-ok`,
`gpu-recommended`, `recommended` (the default pick for its capability).

## Adding a template

1. Pick the exact tag/file. Do not use moving references when a specific tag exists (`qwen3:8b`, not `qwen3`).
2. Collect and verify the facts (checklist below). Write the file as `templates/<id>.yaml`.
3. Regenerate and validate the catalog:

   ```sh
   GOFLAGS=-p=2 go run ./cmd/catalog-gen          # validates all templates, rewrites templates/catalog.json
   GOFLAGS=-p=2 go run ./cmd/catalog-gen -check   # CI: fails if catalog.json is stale or a template is invalid
   ```

4. Commit the YAML together with the regenerated `catalog.json`.

## Verification checklist

Do every step on the day you add or update a template and write the date into the comment at the top of
the file.

**Ollama models**

- [ ] The tag exists: `https://ollama.com/library/<name>/tags`.
- [ ] Manifest digest: fetch the manifest with the Docker v2 media type and hash the raw body:

  ```sh
  curl -s -H 'Accept: application/vnd.docker.distribution.manifest.v2+json' \
    https://registry.ollama.ai/v2/library/<name>/manifests/<tag> | tee m.json | sha256sum
  jq '[.layers[].size] | add' m.json        # exact download size in bytes
  ```

  The first 12 hex characters must appear on the ollama.com tags page. **Manifest lists:** some newer tags
  (gemma4, qwen3.5) are Ollama manifest lists with a llama.cpp (GGUF) child and an MLX child. The tags page
  shows the digest of the *list* (fetch it with
  `Accept: application/vnd.ollama.manifest.list.v2+json`), while the Docker v2 request above returns the
  llama.cpp child. Use the **child digest**: it is what Linux nodes pull and what `/api/tags` reports. Check
  that it appears in the list's `manifests[]` with `"runner": "llamacpp"` (it also appears on the tags page
  under the explicit quantization tag, e.g. `gemma4:e4b-it-q4_K_M`).
- [ ] Capabilities: the badges on `https://ollama.com/library/<name>` (tools, vision, thinking, embedding)
  and the input types on the tags page (`Text, Image input`). Only list `tools` when the model can really
  produce tool calls.
- [ ] Context window: the tags page (`128K context window`) -> `limits.num_ctx.max`.
- [ ] Defaults: the `params` layer of the manifest (`curl -sL .../v2/library/<name>/blobs/<digest>`)
  shows the vendor temperature; the `template` layer tells you whether system prompts are rendered at all.
- [ ] License: the upstream model card on Hugging Face (`license:` tag via
  `https://huggingface.co/api/models/<org>/<repo>`) and the license file. Permissive licenses
  (Apache-2.0, MIT, BSD) are fine; well-known model licenses (Gemma terms, Llama community license) are
  allowed but must be named in `license` and in the description. Non-commercial or unclear licenses are
  not accepted.

**whisper.cpp models**

- [ ] Current commit of `ggerganov/whisper.cpp`: `curl -s https://huggingface.co/api/models/ggerganov/whisper.cpp | jq -r .sha`.
- [ ] sha256 and size: `curl -s https://huggingface.co/api/models/ggerganov/whisper.cpp/tree/main | jq '.[] | select(.path=="<file>") | .lfs'`.
- [ ] The pinned URL resolves and matches: `curl -sI .../resolve/<sha>/<file>` shows `x-repo-commit: <sha>`
  and `x-linked-etag: "<sha256>"` (it redirects to the Hugging Face CDN). For small files, download and run
  `sha256sum`.

**Image models (sdcpp)**

- [ ] The recipe exists in the pinned `sd-server` image, and the template's roles cover its required slots.
- [ ] sha256, size and commit of every file as for whisper.cpp; the URL uses the repository's current name (a renamed one
  answers 307).
- [ ] The license of **every** part: quantised re-uploads are sometimes tagged with a more permissive license than the
  original. Check the original model card.
- [ ] Generate (and edit) one image with it.

**Background removal (rembg)**

- [ ] sha256, size, commit and license as above.
- [ ] Cut out at least **two** pictures in a row with the container of `docker-compose.yml` and take `ram` from the peak:
  ONNX models need far more memory while they work than their file size suggests (BiRefNet lite: 0.2 GB file, 7 GB).

**All templates**

- [ ] Description is honest about weaknesses and hardware needs, aimed at office use (summaries, drafting,
  translation, OCR of scans, meeting transcription, document search).
- [ ] `ram`/`disk` follow the rules above.
- [ ] `go run ./cmd/catalog-gen` passes.

## Notes on specific templates

- **OCR templates** (`glm-ocr`, `deepseek-ocr`) carry a fixed `system_prompt` that is the vendor-recommended
  task prompt. Both models use a raw `{{ .Prompt }}` template in Ollama, so a system message is not rendered:
  the gateway has to send `system_prompt` as the user text that accompanies the image.
- **nomic-embed-text** expects the task prefixes `search_query: ` / `search_document: ` in the input.
