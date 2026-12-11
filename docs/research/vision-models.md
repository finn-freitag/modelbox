# modelbox – vision model research (OCR, documents, SVG, VLMs, detection)

Status: research only, checked on **2026-12-11**. Tier A (qwen3-vl, qwen3.5, ministral-3, granite3.2-vision, minicpm-v4.6) was added to the catalog on 2026-12-11; everything else is still research only. The
template rules in `templates/README.md` still apply: verify the facts again right before writing a YAML file.

Sources: the Hugging Face API (`/api/models/<id>`: license, parameter count, dates and downloads), model cards,
the Ollama registry (`registry.ollama.ai/v2/library/<name>/manifests/<tag>`: sizes, license layer and digest),
the ollama.com library pages, vLLM `v0.35.0` `docs/models/supported_models.md` and `registry.py`, the SGLang `v1.0.0`
model directory, and GitHub repos. Manifest digests were computed the same way as for the existing templates
(sha256 of the manifest bytes; checked against `glm-ocr`).

**Hands-on check (this research, CPU-only VM, `ollama/ollama:0.40.21`, 3 GB container memory limit):** I pulled four
`hf.co/...` GGUF repos with their vision projectors and ran each on a synthetic German invoice image. All four
loaded with `capabilities: [completion, vision]` and transcribed the image correctly in 13–19 s per image on CPU:

| hf.co reference | Ollama arch | Pulled size | Result |
|---|---|---|---|
| `hf.co/PaddlePaddle/PaddleOCR-VL-1.8-GGUF:latest` | `paddleocr` | 1.82 GB | clean text, prompt `OCR:` |
| `hf.co/openbmb/MiniCPM-OCR-1.0-gguf:Q4_K_M` | `qwen35` | 1.43 GB | clean text/Markdown |
| `hf.co/ggml-org/LightOnOCR-2-1B-GGUF:Q8_0` | `qwen3` | 1.09 GB | Markdown, table as HTML `<table>` |
| `hf.co/ggml-org/granite-docling-258M-GGUF:Q8_0` | `llama` | 0.28 GB | DocTags with `<loc_…>` boxes |

So **Tier B works in principle with the current Ollama driver**. It needs no new driver, only `hf.co` model refs in
templates. That requires a validator change, because today only `registry.ollama.ai` names are allowed for
`model_ref` and `hf.co/...` exists only for custom models. A pinned revision/digest story for `hf.co` refs is also
missing (see §7).

---

## 0. Summary recommendation

1. **Now (Tier A, templates only):** add `qwen3-vl` (2b/4b/8b), `qwen3.5` (2b/4b/9b), `ministral-3` (3b/8b/14b),
   `granite3.2-vision:2b` and `minicpm-v4.6`. Together they cover general image Q&A, screenshot→HTML,
   diagram→draw.io, chart reading, alt text, receipt/form→JSON (with `format`/json_schema) and grounding boxes
   (Qwen3-VL), on CPU or GPU. All are Apache-2.0 and in the official Ollama library.
2. **Next (Tier B, small validator change plus one test per model):** allow `hf.co/<official vendor or ggml-org>/…`
   refs in curated templates, then add **PaddleOCR-VL-1.8** (OmniDocBench v1.6 #1, 97.43, 0.9B, Apache-2.0),
   **MiniCPM-OCR 1.0** (96.44, Apache-2.0), and **LightOnOCR-2-1B** (Apache-2.0). Each is a strong upgrade over `deepseek-ocr` for office OCR and was tested
   to run on CPU in Ollama. **Granite Vision 5.0 4B** (Apache-2.0: charts→CSV, tables, **invoice/form key-value
   extraction with a JSON schema**) has an official GGUF that **does not load via `hf.co` in Ollama 0.40.21**, so it
   needs llama-server (planned second LLM driver) or vLLM. These models
   are element/page OCR models: whole-page layout (reading order, region crops) still needs a layout stage (see the
   `document` capability in §6).
3. **Phase 2 (generic OpenAI-compatible engine driver on vLLM/SGLang, NVIDIA GPU):** this unlocks
   **Unlimited-OCR-2**, which, unlike the user's assumption, now has **stock support** in vLLM `v0.35.0`
   (`UnlimitedOCRForCausalLM`) and in SGLang `v1.0.0` (`unlimited_ocr_v2.py`). It also unlocks Unlimited-OCR (v1),
   DeepSeek-OCR-2, dots.ocr, granite-docling-v2, LightOnOCR-3, Nemotron Parse 2.0, olmOCR-2, MinerU2.5-Pro and the
   larger Qwen3-VL/InternVL/Molmo2 models. Baidu still *recommends* its custom SGLang wheel for best long-document
   behaviour, so treat stock-engine parity as **to be tested**.
4. **Phase 3 (own images):** **Unlimited-SVG** (raster→editable SVG, MIT). vLLM serves it only after patching
   three constants in vLLM's `deepseek_ocr.py` processor (2048×2048 global view). The alternative is a
   community-only GGUF for llama.cpp. StarVector and OmniSVG (both Apache-2.0) need custom code, and so do
   Florence-2 (MIT; vLLM only via the out-of-tree `bart-plugin`) and detectors (Grounding DINO, OWLv2, RF-DETR,
   SAM 2.1). These need new capability types (`svg`, `detection`, `segmentation`) and a small custom "vision tasks"
   server image.
5. **Do not add (licence):** Chandra OCR 2 and Surya OCR 2.5 (Datalab modified OpenRAIL-M: revenue/funding caps),
   HunyuanOCR (Tencent licence **excludes the EU/UK/South Korea**), Ultralytics YOLO (AGPL-3.0), and Nanonets-OCR2
   (no licence declared). Treat these as **conditional**, never defaults: Liquid LFM models (commercial use only
   under USD 10M annual revenue), Moondream 3.x (forbids offering it as a general-purpose hosted model service,
   which is exactly what a modelbox deployment can look like), and SAM 3/3.1 (custom SAM License, gated).

---

## 1. Serving tiers used in this document

| Tier | Meaning | modelbox work |
|---|---|---|
| **A** | Official Ollama library tag | template only (minutes) |
| **B** | GGUF + mmproj from the **official vendor HF account** or `ggml-org` (llama.cpp maintainers), runs in Ollama via `hf.co/…` or in `llama-server` | allow `hf.co` refs in curated templates; one smoke test per model |
| **C** | Stock vLLM (`vllm/vllm-openai:v0.35.0`) or SGLang (`lmsysorg/sglang:v1.0.0`) architecture support | generic "OpenAI-compatible engine" driver; NVIDIA (or ROCm) GPU |
| **D** | Custom code, patches, custom wheels, Transformers-only or non-LLM pipelines | own image build and maintenance |

**CPU** column: "yes" means usable for interactive single images on a modern 4–8 core CPU (as tested above or
≤ ~4B Q4). "slow" means it works but takes minutes per page or needs ≥ 16 GB RAM. "no" means a GPU stack is needed.
VRAM figures are **estimates** (BF16 weights ≈ 2 B/param plus KV cache/runtime) unless a source is given.

---

## 2. Category 1 – Document OCR / parsing

OmniDocBench **v1.6** end-to-end "Overall" (higher is better) comes from the official leaderboard in the
[OmniDocBench README](https://github.com/opendatalab/OmniDocBench) (v1.6_full table): PaddleOCR-VL-1.8 **97.43**,
MiniCPM-OCR 1.0 **96.44**, PaddleOCR-VL-1.6 96.34, MinerU2.5-Pro 95.75, GLM-OCR 95.22, PaddleOCR-VL-1.5 94.93,
Unlimited-OCR (v1) 94.00, MinerU-2.5 93.04, dots.ocr 90.77, DeepSeek-OCR 2 90.25, HunyuanOCR 89.95, olmOCR 85.74,
Mistral OCR (API) 85.66, Nanonets-OCR-s 83.61, Marker 78.44. **Unlimited-OCR-2 is not on that leaderboard.** Baidu
reports SOTA on the multi-page MPDocBench and the 100-page MarathonDocBench instead (vendor claim,
[card](https://huggingface.co/baidu/Unlimited-OCR-2)).

| Model | Vendor (HF) | License | Size | RAM/VRAM | Tier | Serving path | Office use case | Notes |
|---|---|---|---|---|---|---|---|---|
| GLM-OCR *(in catalog)* | Z.ai `zai-org` | MIT | 1.3B (HF safetensors) | 5 GB RAM | A | `glm-ocr:latest` | default OCR | ODB v1.6 95.22; also `ggml-org/GLM-OCR-GGUF`, vLLM, SGLang |
| DeepSeek-OCR *(in catalog)* | DeepSeek | MIT | 3.3B | 9 GB RAM | A | `deepseek-ocr:latest` | second opinion | superseded by OCR-2 / Unlimited-OCR |
| **PaddleOCR-VL-1.8** | Baidu `PaddlePaddle` | Apache-2.0 | 0.96B; GGUF 0.94 GB + 0.88 GB mmproj | ~3 GB RAM; CPU yes (**tested**) | **B** (C, D for full pipeline) | `hf.co/PaddlePaddle/PaddleOCR-VL-1.8-GGUF`; vLLM `PaddleOCRVLForConditionalGeneration`; full layout pipeline = PaddleOCR serving (drivers.md §1.9) | text/table/formula/chart/seal OCR | **ODB v1.6 #1 (97.43)**. Element-level prompts `OCR:`, `Table Recognition:`, `Formula Recognition:`, `Chart Recognition:`, `Seal Recognition:`, `Spotting:`; page-level needs PP-DocLayoutV3/V4. Released 2026-08-31. [card](https://huggingface.co/PaddlePaddle/PaddleOCR-VL-1.8) |
| **MiniCPM-OCR 1.0** | OpenBMB `openbmb` | Apache-2.0 | 1.3B (fine-tune of MiniCPM-V-4.6) | GGUF Q4_K_M 0.53 GB + 0.90 GB mmproj; CPU yes (**tested**) | **B** (C) | `hf.co/openbmb/MiniCPM-OCR-1.0-gguf:Q4_K_M`; vLLM/SGLang (MiniCPMV) | Markdown/JSON parsing, scans, curved pages | ODB v1.6 96.44. Vendor SDK = PP-DocLayoutV3 layout + region recognition over HTTP (vLLM/SGLang/llama.cpp/Ollama). 2026-10-21; 514k downloads. [card](https://huggingface.co/openbmb/MiniCPM-OCR-1.0) |
| **LightOnOCR-2-1B** | LightOn `lightonai` | Apache-2.0 | 1.0B | GGUF Q8_0 0.64 GB + 0.45 GB mmproj; CPU yes (**tested**) | **B** (C) | `hf.co/ggml-org/LightOnOCR-2-1B-GGUF:Q8_0`; vLLM `LightOnOCRForConditionalGeneration` | full page → Markdown with HTML tables (no prompt needed) | European vendor (FR). [card](https://huggingface.co/lightonai/LightOnOCR-2-1B) |
| LightOnOCR-3 0.8B / 1B / 4B | LightOn | Apache-2.0 | 0.85B / 1.0B / 4.5B | 2–10 GB VRAM (est.) | C | `vllm serve lightonai/LightOnOCR-3-1B` (card) | as above, newer | 0.8B/4B use the Qwen3.5 architecture, so a GGUF is plausible but **no official GGUF yet**. 2026-10-07. [card](https://huggingface.co/lightonai/LightOnOCR-3-1B) |
| granite-docling-258M | IBM `ibm-granite` | Apache-2.0 | 0.26B | GGUF 0.18 + 0.10 GB; CPU yes (**tested**) | B | `hf.co/ggml-org/granite-docling-258M-GGUF:Q8_0`; docling-serve VLM pipeline | page → DocTags (with boxes) → Markdown/JSON via docling-core | the output is **DocTags** and needs docling-core to convert; tiny, good CI candidate |
| granite-docling-v2 500M / 2B | IBM | Apache-2.0 | 0.58B / 2.7B | 2–7 GB VRAM (est.) | C | vLLM `GraniteDoclingForConditionalGeneration` (listed in v0.35.0 docs; card still says nightly) | high-throughput document conversion | 2B released 2026-11-23, 1.1k likes; the card claims ~10 pages/s on H100. No GGUF yet. [card](https://huggingface.co/ibm-granite/granite-docling-v2-2b) |
| **Unlimited-OCR-2** | Baidu `baidu` | MIT | 3.3B (MoE, ~0.5B active, DeepSeek-OCR-based) | ≥ 16 GB VRAM recommended (est.; the vendor tested on A800-80GB) | **C** (D for vendor-recommended path) | **stock** vLLM `v0.35.0` (`UnlimitedOCRForCausalLM`, model listed) and SGLang `v1.0.0` (`unlimited_ocr_v2.py`); vendor recommends a **custom SGLang wheel** `sglang-0.5.20.dev13+g75b9b06b02` + env vars (`SGLANG_UOCR_*`) | **multi-page PDFs / whole books in one request** (SR-SWA: bounded memory regardless of length) | NVIDIA tested; vLLM docs also mention a ROCm path. CPU no. Prompt `"<PAGE><image>"*n + "Multi page parsing."`. 2026-10-26; GitHub `baidu/Unlimited-OCR` 33k★. [card](https://huggingface.co/baidu/Unlimited-OCR-2) |
| Unlimited-OCR (v1) | Baidu | MIT | 3.3B | ≥ 12 GB VRAM (est.) | C | vLLM (also image `vllm/vllm-openai:unlimited-ocr`, 2026-06-28), SGLang | long single/multi-page parsing | ODB v1.6 94.00; 4.27M downloads |
| DeepSeek-OCR-2 | DeepSeek | Apache-2.0 | 3.4B | ~10 GB VRAM (est.) | C | vLLM `DeepseekOCR2ForCausalLM` | page → Markdown | ODB v1.6 90.25; **not** in the Ollama library |
| dots.ocr / dots.mocr | rednote `dots-studio` | MIT | 3.0B | GGUF 1.9 + 1.3 GB; ~8 GB VRAM | B (dots.ocr) / C | `hf.co/ggml-org/dots.ocr-GGUF` (**not tested**); vLLM `DotsOCRForCausalLM` | layout + text in one pass (JSON with boxes) | ODB v1.6 90.77; dots.mocr (2026-03) is the newer model, with no ggml-org GGUF |
| MinerU2.5-Pro-2605-1.2B | OpenDataLab (Shanghai AI Lab) | Apache-2.0 (model) | 1.16B | ~4 GB VRAM (est.) | C/D | vLLM via the `mineru-vl-utils` two-stage client (architecture is Qwen2-VL-style; check) | PDF → Markdown/JSON | ODB v1.6 95.75. Watch the **MinerU application licence** separately (not checked here); only community GGUFs |
| olmOCR-2-7B-1025 | Ai2 `allenai` | Apache-2.0 | 8.3B (Qwen2.5-VL-7B fine-tune) | ~18 GB VRAM BF16, FP8 variant available | C | vLLM (Qwen2_5_VL arch) | batch PDF → text | ODB v1.6 85.74; superseded by the smaller models above |
| NVIDIA Nemotron Parse 2.0 | NVIDIA | OpenMDW-1.1 (tokenizer CC-BY-4.0) | 0.9B | GPU (NVIDIA-optimized) | C | vLLM `NemotronParseForConditionalGeneration` (card validated v0.20–v0.26; **v0.35 untested**) | text + layout classes + bboxes + reading order | 1.55M downloads; "ready for commercial use" (card) |
| GOT-OCR-2.0 | StepFun | Apache-2.0 | 0.56B | small | D | Transformers only (not in the vLLM registry) | legacy | superseded; not recommended |
| Qwen3-VL / Qwen3.5 (general) | Alibaba `Qwen` | Apache-2.0 | 2–9B | see §4 | A | Ollama | "good enough" OCR plus understanding | 32 OCR languages (Qwen3-VL card) |
| docling-serve (pipeline) | IBM / LF AI & Data | MIT | – | CPU images | (driver) | `ghcr.io/docling-project/docling-serve-cpu` **v1.42.0** (2026-12-10) | PDF/DOCX/PPTX → Markdown/JSON | already a planned document driver (drivers.md §1.10); can call a remote VLM such as an Ollama-hosted model |

**Mistral OCR:** no open weights found on HF (only unrelated community fine-tunes named "mistral ocr"). It is
API-only and therefore out of scope.

---

## 3. Category 2 – Image → SVG / diagram code / chart data / HTML

| Model | Vendor | License | Size | RAM/VRAM | Tier | Serving path | Office use case | Notes |
|---|---|---|---|---|---|---|---|---|
| **Unlimited-SVG** | Baidu `baidu` | MIT | 3.3B total, ~0.5B active (DeepSeek-OCR arch, 64 experts) | ≥ 12–16 GB VRAM (est.); BF16 GPU required by the vendor | **D** (B-experimental) | **vLLM 0.33** + a patch of `vllm/transformers_utils/processors/deepseek_ocr.py` (`BASE_SIZE=2048`, `IMAGE_SIZE=2048`, `CROP_MODE=False`), `--max-model-len 32768`, `--max-num-seqs 1`; or Transformers (`trust_remote_code`, pinned torch 2.6/transformers 4.46.3) | logo/icon/diagram/chart → **editable SVG** (output >10k tokens) | `config.architectures = [UnlimitedSVGForCausalLM, DeepseekOCRForCausalLM]`. Input must be padded to 2048×2048 on grey with alpha flattened to white, prompt `<image> SVG:`, greedy for CAD/diagrams (T 0–0.3) and 0.5–0.8 for photos. Released 2026-12-01; GitHub 4.7k★. Community GGUFs (e.g. `markldn/Unlimited-SVG-GGUF`, needs llama.cpp with the `deepseek2-ocr` arch, CPU mmproj) are **not from Baidu**, so no Tier B. [card](https://huggingface.co/baidu/Unlimited-SVG) |
| StarVector 1B / 8B im2svg | ServiceNow research (`starvector`, GitHub `joanrod/star-vector` 4.7k★) | Apache-2.0 (as declared on HF) | 1.4B / 7.5B | 4 / 16 GB VRAM (est.) | D | custom code (StarCoder + image encoder); not in vLLM | icons/simple graphics → SVG | 2025-01; little activity since 2025-11. **Check the StarCoder base-model licence chain before use** (not verified) |
| OmniSVG 1.1 4B / 8B | OmniSVG (Fudan/StepFun authors) | Apache-2.0 (code 2.7k★ and weights) | Qwen2.5-VL-3B/7B based | 8–18 GB VRAM (est.) | D | custom SVG tokenizer + Transformers | text/image → SVG icons | 2025-12; research quality |
| PaddleOCR-VL-1.8 `Chart Recognition:` | Baidu | Apache-2.0 | 0.9B | CPU ok | B | as in §2 | chart → table | element prompt |
| PP-Chart2Table | Baidu | Apache-2.0 | small | CPU | D | PaddleOCR/PaddleX pipeline only | chart → table | part of the Paddle pipeline |
| **Granite Vision 5.0 4B** | IBM | Apache-2.0 | 4.0B | GGUF Q4_K_M 2.1 GB + 1.16 GB mmproj; ~5 GB RAM | **B** (C: native vLLM ≥ 0.32) | `hf.co/ibm-granite/granite-vision-5.0-4b-GGUF:Q4_K_M` **failed in Ollama 0.40.21** (pull succeeds, load fails: `unsupported file type`, a non-GGUF JSON blob in the layers). Use `llama-server -m … --mmproj …` (llama.cpp driver) or vLLM instead (see §9) | **chart → CSV/summary/Python**, complex table → HTML/OTSL, **invoice/form fields by JSON schema**, figure description | Released 2026-11-30 together with granite-docling-v2. [card](https://huggingface.co/ibm-granite/granite-vision-5.0-4b) |
| Qwen3-VL (2B–32B) | Alibaba | Apache-2.0 | see §4 | – | A | Ollama | **screenshot/diagram → draw.io / HTML / CSS / JS** ("Visual Coding Boost", card), chart Q&A | best Tier A option for image→code; quality grows with size |
| UI2Code_N | Z.ai | MIT | 10.3B (GLM-4.1V base) | ~22 GB VRAM | C (GLM-4.1V arch in vLLM, check) | vLLM | UI screenshot → HTML | low adoption (601 downloads) |
| ChartVerse 2B/4B/8B | OpenDataLab | Apache-2.0 | Qwen3-VL fine-tunes | – | C (B via conversion) | vLLM (Qwen3VL arch) | chart reasoning | very low adoption (≈100 downloads); not recommended |
| google/deplot | Google | Apache-2.0 | 0.28B | CPU | D | Transformers (Pix2Struct) | chart → table | old (2023); superseded |

Image → **mermaid/drawio**: no reputable dedicated model was found, only small individual fine-tunes (e.g.
`DangIT02/qwen3vl-flowchart-to-mermaid_*`, `masamasa4/qwen-drawio`). Use Qwen3-VL (draw.io/HTML per its card) or
Qwen3.5/Gemma 4 with a prompt, and validate the output with a parser (mermaid-cli / XML schema) in the gateway.

---

## 4. Category 3 – General visual Q&A VLMs (beyond the catalog)

Already in the catalog: gemma4 (e2b/e4b/12b/26b/31b, vision), mistral-small3.2, qwen3.5:0.8b.

| Model | Vendor | License | Ollama tag → download size (Q4_K_M unless noted) | RAM | Tier | CPU | Notes |
|---|---|---|---|---|---|---|---|
| **Qwen3-VL** | Alibaba | Apache-2.0 | `qwen3-vl:2b` 1.89 GB, `:4b` 3.34 GB, `:8b` 6.19 GB, `:30b` (MoE A3B) 19.6 GB, `:32b` 20.9 GB | 3 / 5 / 8 / 22 / 24 GB | **A** | 2b/4b yes, 8b slow | caps vision/tools/thinking; grounding (2D boxes), 32-language OCR, draw.io/HTML. Ollama default params T=1, top_k 20, top_p 0.95. Digests: 2b `sha256:0635d9d857d497aeadba3d7d27485746c50554446f9f6ec01ef39788221adbe8`, 4b `sha256:a1b29c246319cdcb1f3842f36d29f198f737c0cf516ba1bcba34b1b974e87980`, 8b `sha256:9cf69da2b16d097f7def535917c4b55a95d6c7ee5700eb69ab86b01b3cfca487`, 30b `sha256:eda0be1008774ea4e575187712b9a3b1201f3e66e7ecff899cc295db1cf00248` |
| **Qwen3.5** | Alibaba | Apache-2.0 | `qwen3.5:2b` 2.68 GB (Q8_0), `:4b` 3.32 GB, `:9b` 6.55 GB, `:27b` 17.5 GB, `:35b` (MoE) 22.1 GB | 4 / 5 / 8 / 20 / 25 GB | **A** | 2b/4b yes | natively multimodal successor family; catalog has only 0.8b. Digests: 2b `sha256:0689d44085e06d165161a8a9a1731344278cfb5aade63a3c3dbdb48ab54b130a`, 4b `sha256:d8b0f5e9760cd1682034f292d7ef72ec46f432149be0df7574bf2d6e92e38c04`, 9b `sha256:56671c2ab9385f9cfcb404638e32cd62d88e3501d44822208363c010179a3c90` |
| Qwen3.6 / Qwen3.8 / Qwen4 | Alibaba | Apache-2.0 | `qwen3.6:latest` 22.6 GB (35B MoE); `qwen3.8:27b` 17.7 GB; `qwen4:35b-a3b` 37.0 GB | 25–40 GB | A | no | large GPU-node options (all vision-capable per ollama.com) |
| **Ministral 3** | Mistral AI | Apache-2.0 | `ministral-3:3b` 2.95 GB, `:8b` 6.02 GB, `:14b` 9.08 GB | 4 / 8 / 11 GB | **A** | 3b yes | vision + tools, Ollama T=0.15; EU vendor. Digests: 3b `sha256:f04aa1c738f64e13c625b82ae92504fc0260fa6723b509ed1ece0fa188179b1d`, 8b `sha256:1922accd5827ebe6829e536369195db25eaf664528dc66206d646ea3bb386b71`, 14b `sha256:4760c35aeb9d9e9c6174c2492562c0b999e80a222804fd96b1915ab72bbcdcf7` |
| **Granite 3.2 Vision 2B** | IBM | Apache-2.0 | `granite3.2-vision:2b` 2.44 GB (`sha256:3be41a661804ad72cd08269816c5a145f1df6479ad07e2b3a7e29dba575d2669`) | 4 GB | **A** | yes | document understanding (tables/charts); Ollama ships T=0, num_ctx 16384. Older than Granite Vision 4.1/5.0, which are Tier B |
| **MiniCPM-V 4.6** | OpenBMB | Apache-2.0 (HF) | `minicpm-v4.6:latest` 1.64 GB (`sha256:e95583acac773b45d95469c069db44808c87295f924183f4c942d52616b2d132`) | 2.5 GB | **A** | yes | **no license layer in the Ollama manifest**: cite the HF licence. ~Qwen3.5-2B-level OCRBench claim; 256K context |
| MiniCPM-V 4.5 | OpenBMB | Apache-2.0 (HF) | `minicpm-v4.5:latest` 6.12 GB | 8 GB | A | slow | no licence layer either |
| MiniCPM-V 4.7 1B / 35B-A3B | OpenBMB | Apache-2.0 | – (official GGUF `openbmb/MiniCPM-V-4.7-1B-gguf`) | 2 / 25 GB | B / C | 1B yes | 2026-10; newest MiniCPM-V; not in the Ollama library |
| Gemma 3 4B/12B/27B | Google | Gemma Terms of Use | `gemma3:4b` 3.35 GB … | – | A | – | superseded by Gemma 4 (Apache-2.0), skip |
| Llama 3.2 Vision 11B | Meta | Llama 3.2 Community + AUP | `llama3.2-vision:11b` 7.82 GB | 12 GB | A | slow | the Llama 3.2 *multimodal* licence historically excluded EU-domiciled licensees (**re-check the current text before adding**); weaker than Qwen3-VL-8B → skip |
| Llama 4 Scout | Meta | Llama 4 Community | `llama4:scout` 67 GB | – | A | no | too big, licence restrictions → skip |
| Moondream 2 | vikhyatk | Apache-2.0 | `moondream:1.8b` 1.74 GB (2024 build) | 2 GB | A | yes | stale build; the newer Moondream 3.x has a different licence (excluded list) |
| LLaVA / BakLLaVA / llava-phi3 | community | mixed | various | – | A | – | outdated (2023/24), skip |
| Molmo 3 4B/8B | Ai2 | Apache-2.0 | `molmo3:4b` 4.5 GB, `:8b` 7.4 GB (safetensors/nvfp4 format) | – | A (**Mac only today**) | – | ollama.com says it runs on Mac only for now, so it is unusable on Linux nodes; pointing/segmentation best-in-class (Ai2 claim). Molmo2 is in vLLM (C) |
| SmolVLM2 256M/500M/2.2B | Hugging Face | Apache-2.0 | – (`ggml-org/SmolVLM2-*-GGUF`) | <2 GB | B | yes | tiny, good **CI** candidate for the vision path |
| InternVL3 / 3.5 | Shanghai AI Lab `OpenGVLab` | Apache-2.0 (HF tag; check LLM base) | – (`ggml-org/InternVL3-{1,2,8,14}B-Instruct-GGUF`) | – | B / C | small ones yes | strong benchmarks; no Ollama library entry |
| Kimi-VL-A3B-Thinking-2506 | Moonshot | MIT | – (`ggml-org/Kimi-VL-A3B-Thinking-2506-GGUF`) | ~12 GB | B / C | slow | 16B MoE A3B |
| Phi-4-multimodal | Microsoft | MIT | – | – | C | – | vision+audio; little traction |
| Pixtral 12B | Mistral | Apache-2.0 | – (`ggml-org/pixtral-12b-GGUF`) | – | B / C | – | superseded by Ministral 3 / Mistral Small 3.2 |
| Step3-VL-10B | StepFun | Apache-2.0 | – | ~22 GB | C | – | vLLM `Step3-VL` |
| mimo-v2.6 9B | Xiaomi | MIT (per Ollama licence layer) | `mimo-v2.6:9b` 6.55 GB | 8 GB | A | slow | code/agent focus, vision-capable |
| LFM3-VL 2B / LFM2.5-VL | Liquid AI | **LFM Open License v1.0** (commercial use only below USD 10M revenue) | `lfm3-vl:latest` 1.48 GB | 2.5 GB | A | yes | conditional (see §8) |

---

## 5. Category 4 – Detection, grounding, segmentation, captioning, extraction

None of these are LLM-chat models except the VLM-based options. Most need a custom "vision tasks" server
(Tier D) with a new API shape.

| Model | Vendor | License | Size | Tier | Serving | Office use | Notes |
|---|---|---|---|---|---|---|---|
| **Qwen3-VL (grounding)** | Alibaba | Apache-2.0 | 2–8B | **A** | Ollama chat; prompt for JSON boxes | "find the signature / logo / table", redaction boxes | coordinates are emitted as text, so the gateway must parse and normalize them; good enough for office use without a detector |
| Granite Vision 5.0 (KVP) | IBM | Apache-2.0 | 4B | B | see §3 | **receipts, invoices, forms → JSON schema** | purpose-built field extraction |
| Florence-2 base/large | Microsoft | MIT | 0.23B / 0.78B | D (C via `vllm-project/bart-plugin`, Apache-2.0, 14★) | Transformers (`florence-community/*` are native-Transformers ports) | captioning/alt text, OCR with regions, phrase grounding, detection | 16.5M downloads (base); CPU-friendly; old (2024) but still the best tiny multi-task model |
| Grounding DINO base/tiny | IDEA-Research | Apache-2.0 | 0.23B / 0.17B | D | Transformers zero-shot-object-detection | open-vocabulary detection ("stamp", "signature") | CPU ok |
| OWLv2 | Google | Apache-2.0 | 0.15B | D | Transformers | open-vocabulary detection | CPU ok |
| RF-DETR (nano…large) | Roboflow | Apache-2.0 (repo 10.3k★) | 32M (base) | D | `rfdetr` package / Transformers | fixed-class detection after fine-tuning | real-time; a permissive YOLO alternative |
| SAM 2.1 (tiny…large) | Meta | Apache-2.0 | 39M–224M | D | Transformers mask-generation | cut-outs, background removal for documents/photos | CPU-feasible for small variants |
| SAM 3 / 3.1 | Meta | **SAM License** (custom, gated, trade-control/military clauses) | 0.86B | D | Transformers | text-prompted segmentation | conditional only (see §8) |
| PP-DocLayoutV3 | Baidu | Apache-2.0 | small | D | PaddleOCR / PaddleX | **document layout regions** (needed by PaddleOCR-VL & MiniCPM-OCR page parsing) | the key missing piece for a `document` capability |
| Table Transformer (detection) | Microsoft | MIT | 29M | D | Transformers | table regions in PDFs | old but solid |
| BLIP captioning large | Salesforce | BSD-3-Clause | 0.47B | D | Transformers | alt text | superseded by small VLMs (Qwen3-VL-2B, MiniCPM-V-4.6) |
| Ultralytics YOLO11 / YOLO26 | Ultralytics | **AGPL-3.0** | – | – | – | – | excluded (§8) |

**Alt text / captioning recommendation:** use Tier A VLMs (`qwen3-vl:2b`, `minicpm-v4.6`, `ministral-3:3b`) with a
fixed caption prompt template. No extra driver is needed.

---

## 6. New capability types and API/MCP sketches

Current capabilities are `chat|completion|vision|embeddings|ocr|stt|tools`. Proposed additions (each derives
its MCP tools from the capability, like `ocr` today):

| Capability | Meaning | Drivers | Template fields needed |
|---|---|---|---|
| `document` | multi-page **PDF/image set → Markdown/JSON** with pages, tables and optional boxes | Ollama/OpenAI-engine VLM + gateway-side PDF rasterisation; later docling-serve / PaddleOCR pipeline / Unlimited-OCR-2 (native multi-page) | `input: {pdf: true, max_pages}`, `output_formats: [markdown, json, doctags, html]`, `page_mode: per_page|multi_page`, `prompts:{page, table, formula, chart}` |
| `extract` | image/PDF + **JSON Schema → JSON** (invoices, receipts, IDs, forms) | any VLM with structured output (Ollama `format`, vLLM `guided_json`) | `system_prompt`, recommended `max_image_px` |
| `svg` | raster image → SVG document | engine driver (Unlimited-SVG, patched vLLM) | `input_canvas: 2048`, `pad_color`, `max_tokens: 30000`, temperature presets (`diagram`, `photo`) |
| `grounding` | text query + image → boxes `[{label, box:[x0,y0,x1,y1], score?}]` | VLM (Qwen3-VL) via prompt+parser, or a detector | `box_format: qwen_1000|pixel|normalized`, parser id |
| `detection` / `segmentation` | fixed or open-vocabulary detection / masks | custom vision-tasks server (Florence-2, Grounding DINO, SAM 2.1, RF-DETR) | `labels`, `threshold`, mask encoding (RLE/PNG) |
| `caption` (optional) | image → alt text | any `vision` model with a fixed prompt | could stay a `vision` + `system_prompt` template instead of a new type |

Native API sketches (`/api/v1/models/{slug}/…`; multipart or base64, same 20 MiB cap and SSRF rules as `ocr`):

```http
POST /api/v1/models/{slug}/document
  { "file": "<base64 pdf|png|jpg>", "mime": "application/pdf", "pages": "1-20",
    "dpi": 200, "output": ["markdown","json"], "include_boxes": false, "options": {...} }
→ { "pages": [ { "index": 1, "markdown": "...", "blocks": [ {"type":"table","html":"...","box":[...]} ] } ],
    "markdown": "<joined>", "usage": {...}, "truncated": false }
  # long jobs: 202 + /api/v1/jobs/{id} (SSE progress per page)

POST /api/v1/models/{slug}/extract
  { "image": "<b64>" | "file": "<b64 pdf>", "schema": { JSON Schema }, "instructions": "..." }
→ { "data": {...}, "valid": true, "errors": [] }   # gateway validates against the schema, 1 retry on failure

POST /api/v1/models/{slug}/svg
  { "image": "<b64>", "preset": "diagram|photo", "options": {"temperature": 0.2} }
→ { "svg": "<svg ...>", "well_formed": true, "tokens": 12345 }   # XML parse check; sanitize (strip <script>, on*=, external href)

POST /api/v1/models/{slug}/detect
  { "image": "<b64>", "labels": ["signature","stamp"], "threshold": 0.3 }
→ { "width": 1654, "height": 2339, "detections": [ {"label":"stamp","box":[x0,y0,x1,y1],"score":0.82} ] }
```

MCP tools (per-model `/mcp/{slug}`, aggregate `/mcp` adds `model`):

| Tool | Input | Output |
|---|---|---|
| `parse_document` | `file_base64`, `mime`, `pages?`, `format?` (markdown/json) | Markdown text content + optional JSON resource |
| `extract_fields` | `file_base64`, `schema` (object), `instructions?` | JSON (structuredContent) |
| `image_to_svg` | `image_base64`, `preset?` | SVG as text content (mime `image/svg+xml`) |
| `describe_image` | `image_base64`, `detail?` (alt/short/long), `language?` | text |
| `locate_objects` | `image_base64`, `query` or `labels[]` | `[{label, box, score}]` (structuredContent) |

Security notes: SVG output must be sanitised before any UI rendering (scripts, event handlers, external refs).
PDF rasterisation in the gateway (e.g. pdfium/mupdf) is a parser attack surface: run it in the node or in a
sandboxed helper with page/size limits. AGPL MuPDF bindings would affect modelbox's licence, so prefer
**pdfium** (BSD/Apache) or poppler (GPL, separate process only); choose deliberately.

---

## 7. Phased plan

### Phase 1 – Tier A templates (no code changes)

| Template id (proposal) | `model_ref` | Capabilities | Why |
|---|---|---|---|
| `qwen3-vl-2b` | `qwen3-vl:2b` | chat, vision, tools | tiny general VLM, grounding, CPU |
| `qwen3-vl-4b` | `qwen3-vl:4b` | chat, vision, tools | **recommended general vision default for CPU nodes** |
| `qwen3-vl-8b` | `qwen3-vl:8b` | chat, vision, tools | screenshot→HTML / draw.io, better OCR |
| `qwen3.5-2b`, `qwen3.5-4b`, `qwen3.5-9b` | `qwen3.5:<size>` | chat, vision, tools | extends the existing 0.8b entry |
| `ministral-3-3b`, `ministral-3-8b`, `ministral-3-14b` | `ministral-3:<size>` | chat, vision, tools | EU vendor, Apache-2.0, low temperature |
| `granite3.2-vision-2b` | `granite3.2-vision:2b` | vision, ocr | document/chart understanding, small |
| `minicpm-v4.6` | `minicpm-v4.6:latest` | vision | 1.6 GB, strong for its size (licence from HF: no layer in Ollama) |

(Digests in §4. Re-verify `num_ctx` limits on the tags pages when writing the YAML.)

### Phase 1b – Tier B (small change: curated `hf.co` refs)

- Validator: accept `model_ref.name` of the form `hf.co/<owner>/<repo>:<quant>` for **curated** templates, with an
  allowlist of owners (`ggml-org`, `PaddlePaddle`, `openbmb`, `ibm-granite`, `lightonai`, `Qwen`, `google`,
  `mistralai`, …). Pin the HF commit/revision and record the GGUF and mmproj `sha256` (LFS oid) in the template.
  Verify after pull, because `hf.co` refs resolve to the repo head.
- Templates: `paddleocr-vl-1.8` (prompt `OCR:`, **new default OCR candidate**), `minicpm-ocr-1.0`, `lightonocr-2-1b`,
  (`granite-vision-5.0-4b` only via a llama.cpp driver; the Ollama `hf.co` pull failed), `granite-docling-258m` (DocTags output; use as a CI vision
  model). Optional: `smolvlm2-256m` for CI.

### Phase 2 – generic OpenAI-compatible engine driver (vLLM / SGLang, GPU)

The driver manages one container per model (`vllm/vllm-openai:v0.35.0` / `lmsysorg/sglang:v1.0.0`), passes
`--served-model-name`, `--max-model-len`, `--gpu-memory-utilization`, `--limit-mm-per-prompt`, and health-checks
`/health`. It unlocks (all stock architectures in vLLM v0.35.0):

1. **Unlimited-OCR-2** (`baidu/Unlimited-OCR-2`): first test whether stock vLLM/SGLang reproduce the vendor's
   unlimited-horizon behaviour; otherwise move it to Phase 3 with the custom SGLang wheel.
2. PaddleOCR-VL-1.8 at throughput, DeepSeek-OCR-2, Unlimited-OCR (v1), dots.ocr, LightOnOCR-3, granite-docling-v2,
   Granite Vision 5.0, Nemotron Parse 2.0 (re-test on v0.35), MiniCPM-V-4.7/MiniCPM-OCR, Qwen3-VL-30B/32B,
   InternVL3.5, Molmo2, olmOCR-2.
3. Gateway: add the `document` endpoint with server-side PDF→image and per-page fan-out, so that Tier A/B OCR
   models also handle PDFs.

### Phase 3 – custom images (Tier D)

1. **Unlimited-SVG**: a `modelbox/vllm-unlimited-svg` image from `vllm/vllm-openai` (version pinned to the one
   Baidu tested, 0.33.0) with the processor-constant patch, plus a gateway pre-processor (EXIF transpose, alpha→white,
   pad to 2048² grey) and post-processor (extract `<svg>…</svg>`, XML check, sanitize). Capability `svg`.
2. **Unlimited-OCR-2 (vendor path)**: only if Phase 2 parity fails; this means Baidu's custom SGLang wheel and the
   `SGLANG_UOCR_*` env vars on NVIDIA.
3. **Vision-tasks server** (small FastAPI image, CPU/GPU): Florence-2 (MIT), Grounding DINO / OWLv2, SAM 2.1,
   PP-DocLayoutV3. Capabilities `detection`, `segmentation`, plus layout for `document`.
4. Optional: StarVector / OmniSVG as alternative `svg` backends (research grade).

---

## 8. Excluded or conditional models

| Model | Reason |
|---|---|
| Chandra OCR 2 (`datalab-to/chandra-ocr-2`) | modified OpenRAIL-M: "free for research, personal use, and startups under $2M funding/revenue", no use competing with Datalab's API ([card](https://huggingface.co/datalab-to/chandra-ocr-2)). Strong (olmOCR-bench 85.8, vendor claim) but not freely redistributable as a modelbox default |
| Surya OCR 2.5 / Marker | Surya weights: modified OpenRAIL-M, startups under $5M ([card](https://huggingface.co/datalab-to/surya-ocr-2.5)). Marker/Surya *code* is Apache-2.0 per the card (it was GPL-3.0 historically; not re-checked here) |
| HunyuanOCR (`tencent/HunyuanOCR`) | Tencent Hunyuan Community License: "DOES NOT APPLY IN THE EUROPEAN UNION, UNITED KINGDOM AND SOUTH KOREA" ([LICENSE](https://huggingface.co/tencent/HunyuanOCR/blob/main/LICENSE)) |
| Nanonets-OCR2-3B / OCR-s | no licence declared in the model card metadata or README head (2026-12-11) |
| Ultralytics YOLO11/YOLO26 | AGPL-3.0 (code 64k★ and weights `Ultralytics/YOLO26`), so network use triggers the copyleft. Use RF-DETR/Grounding DINO instead |
| Moondream 3 / 3.1 | Moondream Model License 1.0: commercial use OK, **but** "You may not provide a General-Purpose Hosted Model Service" without a separate licence ([license](https://moondream.ai/licenses/model/1.0)). A modelbox deployment exposed via API/MCP to other users could fall under this. Moondream 2 (Apache-2.0) is fine but old |
| Liquid LFM3-VL / LFM2.5-VL(-Extract) / LFM3-Omni / d1 | LFM Open License v1.0: commercial use limited to entities below USD 10M annual revenue. Conditional; tag as `license-restricted`, never a default |
| SAM 3 / 3.1 | custom SAM License (gated, trade-control and military-use clauses). Conditional; SAM 2.1 (Apache-2.0) is the default choice |
| Gemma 3 family, MedGemma 1/2 | Gemma Terms / Health AI Developer Foundations terms, superseded by Apache-2.0 Gemma 4 (already in the catalog); MedGemma is out of scope |
| Llama 3.2 Vision, Llama 4 | Llama community licences with AUP (and historic EU restriction for the 3.2 multimodal models; re-check), and weaker than or larger than the alternatives |
| Molmo 3 (Ollama) | Apache-2.0, but Ollama runs it on Mac only for now |
| Mistral OCR | API-only, no open weights |
| GOT-OCR 2.0, deplot, BLIP, LLaVA family | outdated; better Apache/MIT replacements exist |
| Image generation/editing | out of scope. Not trivially servable through the current drivers (no image-generation endpoint in the drivers researched); not investigated further |

---

## 9. Open points / to verify before templating

- Granite Vision 5.0 GGUF in Ollama 0.40.21: **tested, fails** (`read GGUF metadata …: unsupported file type`, the
  first bytes are `{"me`: a JSON file in the repo is treated as a model layer). Retest with a newer Ollama, or
  serve it with `llama-server`. An Unlimited-SVG community GGUF was not tested (download aborted; community uploader anyway).
- Ollama's `hf.co` pulls resolve the repo head: the template needs a pinned revision and blob checksums, which may
  require pulling through `/api/create` from verified blobs instead.
- Unlimited-OCR-2 on stock vLLM 0.35 / SGLang 1.0: multi-page quality and memory versus the vendor wheel.
- MinerU application/code licence (the model is Apache-2.0; the toolkit licence was not checked).
- StarVector base-model licence chain.

## Sources

- Baidu: <https://huggingface.co/baidu/Unlimited-OCR-2>, <https://huggingface.co/baidu/Unlimited-OCR>,
  <https://huggingface.co/baidu/Unlimited-SVG>, <https://github.com/baidu/Unlimited-OCR>, <https://github.com/baidu/Unlimited-SVG>
- vLLM v0.35.0 supported models: <https://github.com/vllm-project/vllm/blob/v0.35.0/docs/models/supported_models.md>,
  registry <https://github.com/vllm-project/vllm/blob/v0.35.0/vllm/model_executor/models/registry.py>; Florence-2 plugin <https://github.com/vllm-project/bart-plugin>
- SGLang v1.0.0 models dir: <https://github.com/sgl-project/sglang/tree/v1.0.0/python/sglang/srt/models>; image `lmsysorg/sglang:v1.0.0`
- OmniDocBench leaderboard (v1.6): <https://github.com/opendatalab/OmniDocBench>
- PaddleOCR-VL-1.8: <https://huggingface.co/PaddlePaddle/PaddleOCR-VL-1.8>, GGUF <https://huggingface.co/PaddlePaddle/PaddleOCR-VL-1.8-GGUF>
- MiniCPM-OCR 1.0: <https://huggingface.co/openbmb/MiniCPM-OCR-1.0>, <https://huggingface.co/openbmb/MiniCPM-OCR-1.0-gguf>
- LightOnOCR: <https://huggingface.co/lightonai/LightOnOCR-2-1B>, <https://huggingface.co/lightonai/LightOnOCR-3-1B>, <https://huggingface.co/ggml-org/LightOnOCR-2-1B-GGUF>
- IBM: <https://huggingface.co/ibm-granite/granite-vision-5.0-4b>, <https://huggingface.co/ibm-granite/granite-vision-5.0-4b-GGUF>,
  <https://huggingface.co/ibm-granite/granite-docling-v2-2b>, <https://huggingface.co/ggml-org/granite-docling-258M-GGUF>
- DeepSeek-OCR-2: <https://huggingface.co/deepseek-ai/DeepSeek-OCR-2>; dots: <https://huggingface.co/dots-studio/dots.ocr>, <https://huggingface.co/ggml-org/dots.ocr-GGUF>
- MinerU2.5-Pro: <https://huggingface.co/opendatalab/MinerU2.5-Pro-2605-1.2B>; olmOCR-2: <https://huggingface.co/allenai/olmOCR-2-7B-1025>
- Nemotron Parse 2.0: <https://huggingface.co/nvidia/NVIDIA-Nemotron-Parse-2.0>
- Datalab: <https://huggingface.co/datalab-to/chandra-ocr-2>, <https://huggingface.co/datalab-to/surya-ocr-2.5>
- Tencent: <https://huggingface.co/tencent/HunyuanOCR>; Nanonets: <https://huggingface.co/nanonets/Nanonets-OCR2-3B>
- Ollama library pages and registry manifests: <https://ollama.com/library/qwen3-vl>, `/qwen3.5`, `/ministral-3`,
  `/granite3.2-vision`, `/minicpm-v4.6`, `/minicpm-v4.5`, `/molmo3`, `/lfm3-vl`, `/llama3.2-vision`, `/moondream`,
  `/qwen3.6`, `/qwen3.8`, `/qwen4`, `/mimo-v2.6`; `https://registry.ollama.ai/v2/library/<name>/manifests/<tag>`
- Qwen3-VL card: <https://huggingface.co/Qwen/Qwen3-VL-8B-Instruct>
- SVG: <https://huggingface.co/starvector/starvector-8b-im2svg>, <https://github.com/joanrod/star-vector>,
  <https://huggingface.co/OmniSVG/OmniSVG1.1_8B>, <https://github.com/OmniSVG/OmniSVG>, community GGUF <https://huggingface.co/markldn/Unlimited-SVG-GGUF>
- Detection/segmentation: <https://huggingface.co/microsoft/Florence-2-large>, <https://huggingface.co/IDEA-Research/grounding-dino-base>,
  <https://huggingface.co/google/owlv2-base-patch16-ensemble>, <https://github.com/roboflow/rf-detr>, <https://huggingface.co/facebook/sam2.1-hiera-large>,
  <https://github.com/facebookresearch/sam3/blob/main/LICENSE>, <https://huggingface.co/Ultralytics/YOLO26>, <https://github.com/ultralytics/ultralytics>
- Licences: LFM <https://huggingface.co/LiquidAI/LFM3-VL-2B/blob/main/LICENSE>, Moondream <https://moondream.ai/licenses/model/1.0>
- docling-serve release v1.42.0: <https://github.com/docling-project/docling-serve/releases>
