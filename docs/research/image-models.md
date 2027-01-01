# modelbox – image model research (generation, editing, inpainting, upscaling, cut-out, layers)

Status: research only, checked on **2027-01-01**. Nothing in this document is implemented yet. Re-verify versions,
licences and file hashes right before writing a template (`templates/README.md`).

Scope: models for **all** modelbox users, from CPU-only boxes to 80 GB GPUs. Selection criteria, in this order:
licence usable in a self-hosted multi-user service, prompt adherence, quality, a maintained server to run it.

Sources: Hugging Face API (licence, dates, file sizes), licence texts, model cards, the docs of stable-diffusion.cpp
(release `master-1352-400a530`) and vLLM-Omni (`v0.36.0`), leaderboards, and a hands-on test (§6).

---

## 0. Summary

1. **Driver 1: stable-diffusion.cpp `sd-server`** (MIT, ggml family like whisper.cpp, 8.6k stars). One process covers
   generation, instruction editing, masks, multiple reference images and layer decomposition; CPU, CUDA, Vulkan, SYCL.
   Upscaling works too, but only through its script engine (§3.1).
2. **Driver 2: rembg server** (MIT, 26.5k stars): background removal with BiRefNet, runs on CPU.
3. **Driver 3 (later, GPU nodes): vLLM-Omni** (Apache-2.0): SAM 3.1 text-prompted segmentation, full-precision large
   models, Ming-Image.
4. **First templates:** FLUX.2 klein 4B, Z-Image-Turbo, Qwen-Image-2512, Qwen-Image-Edit-2511, Qwen-Image-Layered,
   Kandinsky ImageSR 2.0 Flash, BiRefNet. All Apache-2.0 or MIT.
5. **Protocol:** OpenAI covers only *generate* and *edit with mask*. Everything else needs native modelbox endpoints
   (§5). No common standard exists for upscaling, background removal, segmentation or layers.
6. **Licence traps:** the best-ranked open-weight editors are mostly unusable as defaults. MiniMax-H3-Image **excludes the
   EU**, Qwen-Image-2.1 and Ideogram 4.6 are non-commercial, FLUX.3 klein and Krea 2 have revenue caps (§4).

---

## 1. Generation and editing

"Q4" = size of the 4-bit diffusion model, "encoder" = additional text encoder. Memory need is roughly the larger of the
two when components are loaded one after the other, the sum when everything stays resident, plus working buffers.

| Model | Licence | Does | Q4 / full size | Encoder | Assessment |
|---|---|---|---|---|---|
| **FLUX.2 klein 4B** (BFL) | Apache-2.0 | generate, edit, several references | 2.6 / 7.8 GB | Qwen3-4B (2.5 GB Q4) | Smallest good all-rounder, 4 steps. Vendor: ~13 GB VRAM unquantised. Weakest in blind votes of this list |
| **Z-Image-Turbo** (Alibaba Tongyi) | Apache-2.0 | generate | 3.9 / 12.3 GB | Qwen3-4B | Better images and text than klein 4B at a similar size; few steps; no editing |
| **ERNIE-Image(-Turbo)** (Baidu) | Apache-2.0 | generate | 5.0 / 16.1 GB | Ministral 3 3B | Best GenEval among the small permissive models (vendor numbers) |
| **MOSS-Image SFT** (OpenMOSS) | Apache-2.0 | generate; editing only via community LoRA | 3.2 / 10.2 GB | Qwen3.5-9B (5.7 GB Q4) | Long text and layouts: 96.3 % text coverage on its own paper's benchmark |
| **Qwen-Image-2512** (Alibaba) | Apache-2.0 | generate | 13.3 / 40.9 GB | Qwen2.5-VL-7B | Strong prompt adherence and text; the safe large default |
| **Qwen-Image-Edit-2511** (Alibaba) | Apache-2.0 | edit, several references | 12.8 / 40.9 GB | Qwen2.5-VL-7B + vision part | Best-documented permissive editor |
| LongCat-Image-Edit(-Turbo) (Meituan) | Apache-2.0 | edit | – / 12.5 GB | Qwen2.5-VL-7B | Smaller alternative to Qwen-Image-Edit |
| FireRed-Image-Edit 1.1 | Apache-2.0 | edit | – / 40.9 GB | Qwen2.5-VL-7B | Claims to beat other open editors; only vendor numbers found |
| **HiDream-O1-Image** | MIT | generate, edit | – / 35 GB | none (one model) | Best GenEval/DPG of the permissive models (vendor numbers), 28–50 steps, so slow |
| **Ming-Image-0.2-Design** (Ant) | MIT | generate incl. transparent RGBA | – / 12.3 GB | Ling-mini-2.0 (**36.7 GB**, 12.8 GB W4A8) | Highest-ranked open-weight model on Artificial Analysis. Vendor validates only ≥ 80 GiB GPUs |

### Prompt adherence: numbers

Independent blind votes (Artificial Analysis, read 2027-01-01, Elo; "–" = not listed):

| Model | Text-to-image | Editing |
|---|---|---|
| Ming-Image-0.2-Design | **1094** | – |
| Qwen-Image-2.1 (non-commercial) | 1046 | 1082 |
| FLUX.3 Image klein (revenue cap) | 1037 | 1064 |
| Ideogram 4.6 High (non-commercial; the listing may be the hosted version) | 985 | 1089 |
| HiDream-O1-Image | 979 | – |
| Z-Image-Turbo | 935 | – |
| FLUX.2 klein 4B | 835 | 935 |
| MiniMax-H3-Image (not licensed for the EU) | not checked | 1131 |

Blind votes measure preference, not only adherence. Qwen-Image-2512, Qwen-Image-Edit-2511, MOSS-Image, ERNIE-Image and
LongCat are **not** listed there. An older Arena snapshot (2026-09-21, via search) had Qwen-Image-Edit-2511 at 1235 and
FLUX.2 klein 4B at 1188 for editing.

Prompt-following benchmarks, **published by the vendors** (HiDream and ERNIE model cards), higher is better:

| Model | GenEval | DPG |
|---|---|---|
| HiDream-O1-Image | 0.90 | 89.8 |
| ERNIE-Image / Turbo (no prompt enhancer) | 0.89 / 0.87 | – |
| Qwen-Image (first version) | 0.87 | 88.3 |
| FLUX.2 dev (non-commercial) | 0.87 | 87.6 |
| Z-Image-Turbo | 0.82 | 84.9 |

---

## 2. Specific tasks

| Task | Recommended | Licence | Runs on | Notes |
|---|---|---|---|---|
| Fill / replace a masked area | FLUX.2 klein 4B, Qwen-Image-Edit-2511 | Apache-2.0 | `sd-server` | mask + prompt |
| Remove an object | same, or LaMa / MI-GAN without prompt | Apache-2.0 / check | `sd-server`; LaMa has no maintained server (IOPaint is archived) | |
| Extend an image (outpaint) | same editors | Apache-2.0 | gateway enlarges the canvas and builds the mask | not tested |
| **Upscale, faithful** | **Kandinsky ImageSR 2.0 Flash** (2B, 2.1 GB) / 4B (4.2 GB) | MIT | `sd-server` scripts | 1x/2x/4x, `creativity` 0–8: low keeps text |
| Upscale, restoration | SeedVR2 3B / 7B (3.4 / 8.3 GB) | Apache-2.0 | `sd-server` scripts (experimental) | no prompt |
| Upscale, tiny and fast | Real-ESRGAN | BSD-3-Clause | `sd-server` scripts | invents the least |
| **Background removal** | **BiRefNet** (0.97 GB, lite 0.22 GB); IS-Net (0.18 GB, Apache-2.0) for small servers | MIT | rembg, CPU ok | returns RGBA or the mask; BiRefNet needs 7 to 8 GB RAM while it works, IS-Net 1 GB |
| Background removal, newest | BEN3 (0.46 GB) | MIT, but built on DINOv3 (own licence) | rembg | clarify DINOv3 terms first; the open version lacks the vendor's fusion network |
| **Extract "the red car"** | **SAM 3.1** (text and/or boxes → all instances) | SAM License: commercial use allowed, military etc. prohibited; gated download | vLLM-Omni, ~2.2 GiB GPU memory | earlier research excluded it for its licence; "conditional" fits better |
| Select by click / box | SAM 2.1 (large 0.9 GB) | Apache-2.0 | no ready server; rembg only has the original SAM | needs a small own server |
| **Split into editable layers** | **Qwen-Image-Layered** (Q4 12.8 GB) | Apache-2.0 | `sd-server`, vLLM-Omni | returns RGBA layers, hidden parts are filled in |
| Layers, design focus | Ming-Image-0.2-Design-Layer | MIT | vLLM-Omni (recipe names 0.1) | also extracts by bounding box |
| Depth map | Depth Anything V2 Small / DA3-Small | Apache-2.0 | no ready server | larger V2 models are non-commercial |

"Element extraction" is three different things: **cut out the foreground** (BiRefNet), **cut out what I name** (SAM 3.1:
exact pixels of the original) and **decompose into layers** (Qwen-Image-Layered: generative, so pixels are re-drawn).

Do not use as defaults: BRIA RMBG 2.0/3.0 (own licence, not open source). Note that **rembg uses RMBG 2.0 by default**, so
the driver must always set the model explicitly.

---

## 3. Servers (possible drivers)

| Server | Licence | Hardware | Covers | Verdict |
|---|---|---|---|---|
| **stable-diffusion.cpp `sd-server`** | MIT | CPU, CUDA, Vulkan, SYCL, ROCm | generate, edit, mask, references, layers, LoRA; upscaling via scripts | **driver 1** |
| **rembg** `rembg s` v2.0.100 | MIT | CPU; CUDA image must be built | background removal, original SAM | **driver 2** |
| **vLLM-Omni** v0.36.0 | Apache-2.0 | CUDA mainly, some ROCm/Intel | nearly all models here at full precision, SAM 3.1 | driver 3; image is ~21–25 GB, one model per process |
| ComfyUI | **GPL-3.0** | all | everything | node-graph API, custom nodes run arbitrary code; not as a managed driver |
| Ollama | MIT | images on macOS only when announced (Jan 2026); no Linux release found | Z-Image, FLUX.2 klein | re-check, would be the cheapest path |
| LocalAI | MIT | all | much | overlaps with modelbox (see `drivers.md`) |
| vision.cpp | MIT | CPU, Vulkan | BiRefNet, MobileSAM, MI-GAN, ESRGAN, depth | ideal feature set, but 66 stars, last push 2026-04, library without a server |

### 3.1 Integrating `sd-server`

- Images: `ghcr.io/leejet/stable-diffusion.cpp`, tags seen: `master-cuda`, `master-vulkan`, `master-sycl`. They are
  **moving tags**, so pin by digest. For CPU, build from the pinned release binary.
- A model consists of **several files** (diffusion model, encoder, VAE, sometimes vision part and tokenizer). Today's
  `ModelRef` holds one file: it needs a list of `{role, url, sha256, filename}`, and shared encoders need reference counting.
- Recipes can be selected **per request** (`model.recipe` + files), so one process can serve several deployments.
  `--weight-residency-ttl` corresponds to `keep_alive`.
- **Use the native `POST /sdcpp/v1/img_gen`, not the OpenAI route.** On the OpenAI and WebUI routes the server parses
  `<sd_cpp_extra_args>{json}</sd_cpp_extra_args>` **inside the prompt**, so any caller could bypass modelbox's option limits.
- Jobs are asynchronous: 202 + polling, with progress, previews and cancel. Cancel must be called when a client disconnects.
- **Never proxy `/sdcpp/v1/dgl/*`, downloads or the media view**: DGL runs caller-supplied scripts. Upscaling needs DGL,
  so the node agent must submit its own fixed script with the image as input, never caller text.
- No stable API promise ("API and command-line options may change between releases"): contract tests per pinned version.

---

## 4. Licences: excluded or conditional

| Model | Problem | Handling |
|---|---|---|
| MiniMax-H3-Image | excludes EU, UK, South Korea and USA; separate authorisation for hosting for third parties | exclude |
| Qwen-Image-2.1 (+ Turbo) | Qwen Research License: non-commercial only | not in the catalog; custom model at the user's own responsibility |
| Ideogram 4.6 dev, FLUX.2 dev, FLUX.2 klein **9B** | non-commercial | same |
| FLUX.3 Image klein | commercial use only below USD 5M revenue, content filter or review required, AI labelling required, gated | conditional |
| Krea 2 | commercial use only below USD 1M revenue | conditional |
| BRIA RMBG 2.0 / 3.0 | vendor licence | exclude |

Watch out for quantised re-uploads tagged "apache-2.0" although the original is not (seen with Qwen-Image-2.1).

Suggestion: a template field `license_class: open | conditional | non-commercial` with a confirmation dialog on deploy.

**EU labelling duty:** according to secondary sources, AI Act Art. 50 has applied since 2026-08-02 and includes
machine-readable marking of generated images. Whether and how it affects modelbox or its operators was **not** checked
legally. Technically sensible either way: a default-on provenance marker in the metadata of generated images.

---

## 5. Protocols

### 5.1 What exists

| API | Generate | Edit + mask | Upscale | Background | Segmentation | Layers | Model |
|---|---|---|---|---|---|---|---|
| **OpenAI Images** | yes | yes | no | only `background: transparent` | no | no | sync, SSE previews |
| vLLM-Omni | yes | yes, plus `mask_image`, steps, seed | no | no | **`/v1/images/segmentations`** | via chat completions | sync |
| A1111 `/sdapi/v1` | yes | yes | not in `sd-server` | no | no | no | sync + progress; widely supported by clients |
| `sd-server` native | yes | yes | DGL only | no | no | yes | jobs |
| OpenRouter Images | yes | references, no mask field | no | `background` | no | not a request field | sync, SSE, jobs |
| Hugging Face tasks | yes | prompt + image | no | no | labels, no text prompt | no | not stated |
| Replicate | everything | … | … | … | … | … | jobs, but **schema differs per model** |
| ComfyUI | everything | … | … | … | … | … | jobs, workflow graphs |

Stability AI used to be the obvious template for task endpoints, but its current API docs list only audio.

**Conclusion:** use OpenAI for what it covers, and define own endpoints for the rest. For segmentation, adopt the
vLLM-Omni request/response shape.

### 5.2 Mask conventions differ

- OpenAI: mask with an **alpha channel**; transparent = edit. Its guide calls the mask guidance, not an exact boundary.
- `sd-server`, vLLM-Omni: **white = edit**.

The gateway must define one rule and convert. Proposal: on `/v1` OpenAI semantics, on the native API white = edit.
Optionally composite the original back outside the mask so that it is guaranteed to stay unchanged.

### 5.3 Proposed modelbox API

OpenAI-compatible: `POST /v1/images/generations`, `POST /v1/images/edits` (`b64_json`; SSE previews later).

Native, multipart or JSON, under `/api/v1/models/{slug}/`:

| Endpoint | Capability | Input | Output |
|---|---|---|---|
| `images/generate` | `image-gen` | `prompt`, `negative_prompt?`, `size`, `n`, `options{steps, seed, guidance}` | images |
| `images/edit` | `image-edit` | `prompt`, `images[]`, `mask?`, `keep_unmasked?` | images |
| `images/upscale` | `image-upscale` | `image`, `scale` 1/2/4, `creativity?` | image |
| `images/cutout` | `image-cutout` | `image`, `output: rgba\|mask` | image |
| `images/segment` | `image-segment` | `image`, `prompt?`, `boxes?`, `threshold`, `mask_format: png\|rle` | `[{score, box, mask}]` |
| `images/layers` | `image-layers` | `image`, `prompt?`, `count` | ordered RGBA layers |

- **Jobs:** generation takes seconds to many minutes. `Prefer: respond-async` → `202` + `/api/v1/jobs/{id}` with progress and
  cancel. The same mechanism is planned for `document`, so build it once. Clients behind proxies with ~100 s timeouts need it.
- **Limits:** pixels × steps × n instead of tokens, for rate limits and usage too. Today's 16 MB JSON body limit is
  too small for several reference images: prefer multipart.
- **Storage:** return results directly; keep job results only briefly (e.g. 10 min), since images can be personal data.
- **MCP:** `generate_image`, `edit_image`, `upscale_image`, `remove_background`, `segment_image`, `split_layers`; result as MCP image
  content. Large images overflow client contexts, so offer a downscaled preview plus a download link.
- **Memory:** image models compete with Ollama for the same VRAM/RAM, and neither process knows about the other. The
  scheduler's reservations must cover both.

---

## 6. Hands-on test

Intel i5-12400 VM with 6 vCPU, **no GPU**, process limited to 3.5 GB RAM + 1 GB swap. `sd-server` `master-1352-400a530`, FLUX.2
klein 4B Q4_K_M + Qwen3-4B Q4_K_M, 512×512, 4 steps, weights loaded from disk per component:

| Run | Time | Result |
|---|---|---|
| Generate: "red mug left, cactus right, yellow note between them with the handwritten text modelbox" | 71 s | objects, positions and text all correct |
| `/v1/images/edits`, **white = edit** mask, "replace the cactus with a white vase holding a pink tulip" | 138 s | surroundings practically unchanged (mean difference 0.9 of 255), cactus removed, but **no vase drawn** |
| same with an **OpenAI-style alpha mask** | 142 s | vase and tulip drawn very well, but the mask was **not respected** (the tulip reaches ~70 px above the area) |

- Memory hit the 3.5 GB limit plus 0.23 GB swap. It works, but 5-6 GB is a sensible minimum for a template.
- The alpha channel was ignored without an error: the mask conversion in §5.2 is mandatory, not cosmetic.
- One run per case with random edit seeds: this shows feasibility and protocol behaviour, it is not a quality benchmark.
- Step time was ~14 s for generation and ~28 s for editing. At 1024×1024 expect at least 4 times as long (estimate).

---

## 7. Plan

Phases 1 and 2 are implemented (with IS-Net as an addition).

| Phase | Content |
|---|---|
| 1 | multi-file `ModelRef`; `sd-server` driver; `image-gen` + `image-edit` on `/v1` and native; job API; UI playground with mask brush; FLUX.2 klein 4B, Z-Image-Turbo, Qwen-Image-2512, Qwen-Image-Edit-2511 |
| 2 | rembg driver with BiRefNet (`image-cutout`); `image-upscale` with Kandinsky Flash and Real-ESRGAN; `image-layers` with Qwen-Image-Layered |
| 3 | vLLM-Omni driver: SAM 3.1, Ming-Image, HiDream-O1; licence classes in the catalog |

## 8. Open points

- GPU speed and real VRAM peaks: no GPU available here, all sizes in §1 are file sizes, not measurements.
- Own side-by-side test of the candidates for prompt adherence (same 20–30 prompts), since independent numbers are missing for
  half of them.
- Ming-Image-0.2: the sd.cpp guide and the vLLM-Omni recipe name only 0.1.
- Run on a CPU so far: FLUX.2 klein 4B (create, edit, mask), Real-ESRGAN, Kandinsky Flash, IS-Net and BiRefNet. Researched from
  docs only: Z-Image, the Qwen-Image models including layers, SAM 3.1.
- Licences of LaMa and MI-GAN weights.

## Sources

- stable-diffusion.cpp: <https://github.com/leejet/stable-diffusion.cpp>, API: `examples/server/api.md`, guides: `docs/models/`
- vLLM-Omni: <https://docs.vllm.ai/projects/vllm-omni/en/latest/>, segmentation: `docs/serving/image_segmentation_api.md`
- rembg: <https://github.com/danielgatis/rembg>; vision.cpp: <https://github.com/Acly/vision.cpp>
- OpenAI: <https://developers.openai.com/api/reference/resources/images/methods/edit>, <https://developers.openai.com/api/docs/guides/image-generation>
- OpenRouter: <https://openrouter.ai/docs/guides/overview/multimodal/image-generation>; Replicate: <https://replicate.com/docs/reference/http>
- Hugging Face tasks: <https://huggingface.co/docs/inference-providers/tasks/image-to-image>; ComfyUI: <https://docs.comfy.org/development/comfyui-server/comms_routes>
- Leaderboards: <https://artificialanalysis.ai/image/leaderboard/text-to-image>, <https://artificialanalysis.ai/image/leaderboard/editing>, <https://arena.ai/leaderboard/image-edit>
- Model cards and licences: `https://huggingface.co/<vendor>/<model>` for each model above; Krea 2: <https://krea.ai/krea-2-licensing>
- Ollama image generation: <https://ollama.com/blog/image-generation>
- AI Act timing (secondary): <https://www.gibsondunn.com/eu-ai-act-omnibus-agreement-postponed-high-risk-deadlines-and-other-key-changes/>
