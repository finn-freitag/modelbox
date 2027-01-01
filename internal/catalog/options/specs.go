package options

// Driver names known to modelbox.
const (
	DriverOllama     = "ollama"
	DriverWhisperCPP = "whispercpp"
	DriverSDCPP      = "sdcpp"
	DriverRembg      = "rembg"
)

// Endpoint kinds used in Spec.Applies.
const (
	ApplyChat       = "chat"
	ApplyGenerate   = "generate"
	ApplyEmbed      = "embed"
	ApplyTranscribe = "transcribe"
	ApplyImageGen   = "image-generate"
	ApplyImageEdit  = "image-edit"
	ApplyUpscale    = "image-upscale"
	ApplyCutout     = "image-cutout"
	ApplyLayers     = "image-layers"
)

func f(v float64) *float64 { return &v }

var (
	textGen  = []string{ApplyChat, ApplyGenerate}
	allLLM   = []string{ApplyChat, ApplyGenerate, ApplyEmbed}
	whisperA = []string{ApplyTranscribe}
	imageAll = []string{ApplyImageGen, ApplyImageEdit}
	imageEd  = []string{ApplyImageEdit}
	// Splitting into layers samples like an edit.
	imageSampled = []string{ApplyImageGen, ApplyImageEdit, ApplyLayers}
	upscale      = []string{ApplyUpscale}
	cutout       = []string{ApplyCutout}
)

// ollamaSpecs: names and semantics follow ollama api/types.go (Options and
// Runner) and the request types of /api/chat, /api/generate, /api/embed.
var ollamaSpecs = []Spec{
	// Load-time ("runner") options: changing them reloads the model. Like
	// keep_alive they are deployment-level: callers may only change them where
	// the deployment marks them adjustable (Bound.Adjustable).
	{Name: "num_ctx", Type: TypeInt, Min: f(128), Max: f(2097152), LoadTime: true, DeploymentLevel: true, Placement: PlacementOptions, Applies: allLLM,
		Description: "Context window size in tokens. Larger values need more RAM/VRAM. Backend default depends on server config and VRAM."},
	{Name: "num_batch", Type: TypeInt, Min: f(1), Max: f(65536), Default: int64(512), LoadTime: true, DeploymentLevel: true, Placement: PlacementOptions, Applies: allLLM,
		Description: "Prompt processing batch size."},
	{Name: "num_gpu", Type: TypeInt, Min: f(-1), Max: f(1024), Unlimited: []float64{-1}, LoadTime: true, DeploymentLevel: true, Placement: PlacementOptions, Applies: allLLM,
		Description: "Number of layers offloaded to the GPU; 0 = CPU only, -1 or unset = automatic."},
	{Name: "main_gpu", Type: TypeInt, Min: f(0), Max: f(64), Default: int64(0), LoadTime: true, DeploymentLevel: true, Placement: PlacementOptions, Applies: allLLM,
		Description: "Index of the GPU used for small tensors when splitting across GPUs."},
	{Name: "use_mmap", Type: TypeBool, LoadTime: true, DeploymentLevel: true, Placement: PlacementOptions, Applies: allLLM,
		Description: "Memory-map the model file instead of reading it into RAM."},
	{Name: "num_thread", Type: TypeInt, Min: f(0), Max: f(1024), Default: int64(0), Unlimited: []float64{0}, LoadTime: true, DeploymentLevel: true, Placement: PlacementOptions, Applies: allLLM,
		Description: "CPU threads used for computation; 0 = automatic (physical cores). Capped by the node's CPU thread limit."},

	// Sampling / generation options.
	{Name: "num_predict", Type: TypeInt, Min: f(-2), Max: f(1048576), Default: int64(-1), Unlimited: []float64{-1, -2}, Placement: PlacementOptions, Applies: textGen,
		Description: "Maximum number of tokens to generate; -1 = unlimited, -2 = fill the context."},
	{Name: "num_keep", Type: TypeInt, Min: f(-1), Max: f(1048576), Placement: PlacementOptions, Applies: textGen,
		Description: "Number of prompt tokens kept when the context is shifted; -1 = all."},
	{Name: "temperature", Type: TypeFloat, Min: f(0), Max: f(5), Default: 0.8, Placement: PlacementOptions, Applies: textGen,
		Description: "Sampling temperature; higher is more creative, 0 is (almost) deterministic."},
	{Name: "top_k", Type: TypeInt, Min: f(0), Max: f(10000), Default: int64(40), Placement: PlacementOptions, Applies: textGen,
		Description: "Sample only from the k most likely tokens; 0 disables."},
	{Name: "top_p", Type: TypeFloat, Min: f(0), Max: f(1), Default: 0.9, Placement: PlacementOptions, Applies: textGen,
		Description: "Nucleus sampling: sample from the smallest token set whose probability exceeds p."},
	{Name: "min_p", Type: TypeFloat, Min: f(0), Max: f(1), Default: 0.0, Placement: PlacementOptions, Applies: textGen,
		Description: "Minimum token probability relative to the most likely token."},
	{Name: "typical_p", Type: TypeFloat, Min: f(0), Max: f(1), Default: 1.0, Placement: PlacementOptions, Applies: textGen,
		Description: "Locally typical sampling; 1.0 disables (deprecated by ollama, still accepted)."},
	{Name: "repeat_last_n", Type: TypeInt, Min: f(-1), Max: f(1048576), Default: int64(64), Placement: PlacementOptions, Applies: textGen,
		Description: "How many recent tokens are considered for repetition penalties; 0 = off, -1 = num_ctx."},
	{Name: "repeat_penalty", Type: TypeFloat, Min: f(0), Max: f(10), Default: 1.0, Placement: PlacementOptions, Applies: textGen,
		Description: "Penalty for repeated tokens; 1.0 = off."},
	{Name: "presence_penalty", Type: TypeFloat, Min: f(-2), Max: f(2), Default: 0.0, Placement: PlacementOptions, Applies: textGen,
		Description: "Penalty for tokens that already appeared."},
	{Name: "frequency_penalty", Type: TypeFloat, Min: f(-2), Max: f(2), Default: 0.0, Placement: PlacementOptions, Applies: textGen,
		Description: "Penalty proportional to how often a token appeared."},
	{Name: "seed", Type: TypeInt, Min: f(-1), Max: f(2147483647), Placement: PlacementOptions, Applies: textGen,
		Description: "Random seed; a fixed seed makes output reproducible. Unset or -1 = random."},
	{Name: "stop", Type: TypeStringList, MaxLen: 16, MaxItemLen: 256, Placement: PlacementOptions, Applies: textGen,
		Description: "Stop sequences (string or list of strings, max 16)."},
	{Name: "mirostat", Type: TypeInt, Min: f(0), Max: f(2), Default: int64(0), Placement: PlacementOptions, Applies: textGen,
		Description: "Mirostat sampling: 0 = off, 1 = Mirostat, 2 = Mirostat 2.0."},
	{Name: "mirostat_tau", Type: TypeFloat, Min: f(0), Max: f(20), Default: 5.0, Placement: PlacementOptions, Applies: textGen,
		Description: "Mirostat target entropy (coherence vs. diversity)."},
	{Name: "mirostat_eta", Type: TypeFloat, Min: f(0), Max: f(1), Default: 0.1, Placement: PlacementOptions, Applies: textGen,
		Description: "Mirostat learning rate."},

	// Top-level request fields.
	{Name: "keep_alive", Type: TypeDuration, Default: "5m", DeploymentLevel: true, Placement: PlacementRequest, Applies: allLLM,
		Description: "How long the model stays loaded after the request: duration string (\"30m\") or seconds; negative = forever (deployment defaults only), 0 = unload now."},
	{Name: "think", Type: TypeBoolOrEnum, Enum: []string{"low", "medium", "high"}, Placement: PlacementRequest, Applies: textGen,
		Description: "Enable thinking for reasoning models: true/false or effort \"low\"/\"medium\"/\"high\"."},
	{Name: "format", Type: TypeJSON, MaxLen: 65536, Placement: PlacementRequest, Applies: textGen,
		Description: "Structured output: \"json\" or a JSON Schema object."},
	{Name: "raw", Type: TypeBool, Default: false, Placement: PlacementRequest, Applies: []string{ApplyGenerate},
		Description: "Bypass the prompt template (generate only)."},
	{Name: "truncate", Type: TypeBool, Default: true, Placement: PlacementRequest, Applies: []string{ApplyEmbed},
		Description: "Truncate inputs that exceed the context instead of failing (embed only)."},
	{Name: "dimensions", Type: TypeInt, Min: f(1), Max: f(65536), Placement: PlacementRequest, Applies: []string{ApplyEmbed},
		Description: "Number of embedding dimensions to return, for models that support it (embed only)."},
	{Name: "logprobs", Type: TypeBool, Default: false, Placement: PlacementRequest, Applies: textGen,
		Description: "Return log probabilities of generated tokens."},
	{Name: "top_logprobs", Type: TypeInt, Min: f(0), Max: f(20), Placement: PlacementRequest, Applies: textGen,
		Description: "Number of most likely alternatives returned per token when logprobs is enabled."},
}

// whisperSpecs: multipart form fields of whisper.cpp server POST /inference.
var whisperSpecs = []Spec{
	{Name: "language", Type: TypeString, Pattern: `^(auto|[a-z]{2,3})$`, Default: "en", Placement: PlacementForm, Applies: whisperA,
		Description: "Spoken language as ISO 639-1 code, or \"auto\" to detect it."},
	{Name: "detect_language", Type: TypeBool, Default: false, Placement: PlacementForm, Applies: whisperA,
		Description: "Only detect the language and return it, without transcribing."},
	{Name: "translate", Type: TypeBool, Default: false, Placement: PlacementForm, Applies: whisperA,
		Description: "Translate the transcription to English."},
	{Name: "temperature", Type: TypeFloat, Min: f(0), Max: f(1), Default: 0.0, Placement: PlacementForm, Applies: whisperA,
		Description: "Initial decoding temperature."},
	{Name: "temperature_inc", Type: TypeFloat, Min: f(0), Max: f(1), Default: 0.2, Placement: PlacementForm, Applies: whisperA,
		Description: "Temperature increment used for fallback decoding."},
	{Name: "prompt", Type: TypeString, MaxLen: 4096, Placement: PlacementForm, Applies: whisperA,
		Description: "Initial prompt (vocabulary, spelling, style hints)."},
	{Name: "carry_initial_prompt", Type: TypeBool, Default: false, Placement: PlacementForm, Applies: whisperA,
		Description: "Keep the initial prompt for every decoding window."},
	{Name: "response_format", Type: TypeEnum, Enum: []string{"json", "text", "srt", "vtt", "verbose_json"}, Default: "json", Placement: PlacementForm, Applies: whisperA,
		Description: "Output format."},
	{Name: "beam_size", Type: TypeInt, Min: f(-1), Max: f(16), Placement: PlacementForm, Applies: whisperA,
		Description: "Beam search width; -1 = greedy decoding."},
	{Name: "best_of", Type: TypeInt, Min: f(1), Max: f(16), Placement: PlacementForm, Applies: whisperA,
		Description: "Number of candidates when sampling with non-zero temperature."},
	{Name: "offset_t", Type: TypeInt, Min: f(0), Max: f(86400000), Default: int64(0), Placement: PlacementForm, Applies: whisperA,
		Description: "Start offset into the audio in milliseconds."},
	{Name: "duration", Type: TypeInt, Min: f(0), Max: f(86400000), Default: int64(0), Placement: PlacementForm, Applies: whisperA,
		Description: "Duration of audio to process in milliseconds; 0 = all."},
	{Name: "max_context", Type: TypeInt, Min: f(-1), Max: f(16384), Default: int64(-1), Placement: PlacementForm, Applies: whisperA,
		Description: "Maximum number of text context tokens to keep; -1 = model default."},
	{Name: "max_len", Type: TypeInt, Min: f(0), Max: f(10000), Default: int64(0), Placement: PlacementForm, Applies: whisperA,
		Description: "Maximum segment length in characters; 0 = no limit."},
	{Name: "split_on_word", Type: TypeBool, Default: false, Placement: PlacementForm, Applies: whisperA,
		Description: "Split segments on word boundaries instead of tokens."},
	{Name: "audio_ctx", Type: TypeInt, Min: f(0), Max: f(1500), Default: int64(0), Placement: PlacementForm, Applies: whisperA,
		Description: "Audio context size; 0 = full. Smaller is faster but less accurate."},
	{Name: "word_thold", Type: TypeFloat, Min: f(0), Max: f(1), Default: 0.01, Placement: PlacementForm, Applies: whisperA,
		Description: "Word timestamp probability threshold."},
	{Name: "entropy_thold", Type: TypeFloat, Min: f(0), Max: f(10), Default: 2.4, Placement: PlacementForm, Applies: whisperA,
		Description: "Entropy threshold for decoder fallback."},
	{Name: "logprob_thold", Type: TypeFloat, Min: f(-10), Max: f(0), Default: -1.0, Placement: PlacementForm, Applies: whisperA,
		Description: "Log probability threshold for decoder fallback."},
	{Name: "no_timestamps", Type: TypeBool, Default: false, Placement: PlacementForm, Applies: whisperA,
		Description: "Do not compute timestamps."},
	{Name: "suppress_non_speech", Type: TypeBool, Default: false, Placement: PlacementForm, Applies: whisperA,
		Description: "Suppress non-speech tokens (e.g. [music])."},
}

// Samplers and schedulers of stable-diffusion.cpp (GET /sdcpp/v1/capabilities).
var (
	sdSamplers = []string{"euler", "euler_a", "heun", "dpm2", "dpm++2s_a", "dpm++2m", "dpm++2mv2", "ipndm", "ipndm_v", "lcm",
		"ddim_trailing", "tcd", "res_multistep", "res_2s", "er_sde", "euler_cfg_pp", "euler_a_cfg_pp", "euler_ge",
		"dpm++2m_sde", "dpm++2m_sde_bt", "lms"}
	sdSchedulers = []string{"discrete", "normal", "karras", "exponential", "ays", "gits", "sgm_uniform", "simple", "smoothstep",
		"kl_optimal", "lcm", "bong_tangent", "logit_normal", "flux2", "flux", "beta"}
)

// sdcppSpecs: parameters of an image job. The node agent translates them to
// stable-diffusion.cpp's native request (internal/drivers/sdcpp); what is not
// set falls back to the recipe's defaults.
var sdcppSpecs = []Spec{
	{Name: "width", Type: TypeInt, Min: f(64), Max: f(8192), Placement: PlacementImage, Applies: imageAll,
		Description: "Image width in pixels, rounded to a multiple of 16. Edits use the size of the input image when unset."},
	{Name: "height", Type: TypeInt, Min: f(64), Max: f(8192), Placement: PlacementImage, Applies: imageAll,
		Description: "Image height in pixels, rounded to a multiple of 16. Edits use the size of the input image when unset."},
	{Name: "n", Type: TypeInt, Min: f(1), Max: f(8), Default: int64(1), Placement: PlacementImage, Applies: imageAll,
		Description: "Number of images; they are computed one after the other."},
	{Name: "steps", Type: TypeInt, Min: f(1), Max: f(150), Placement: PlacementImage, Applies: imageSampled,
		Description: "Sampling steps. Time grows linearly with them; distilled (turbo) models need 4 to 9."},
	{Name: "cfg_scale", Type: TypeFloat, Min: f(0), Max: f(30), Placement: PlacementImage, Applies: imageSampled,
		Description: "How strictly the image follows the prompt. 1 turns guidance off, as distilled models expect; higher values double the time."},
	{Name: "distilled_guidance", Type: TypeFloat, Min: f(0), Max: f(100), Placement: PlacementImage, Applies: imageSampled,
		Description: "Guidance value of models that were trained with one (FLUX dev family)."},
	{Name: "negative_prompt", Type: TypeString, MaxLen: 8192, Placement: PlacementImage, Applies: imageSampled,
		Description: "What should not be in the image. Only works with cfg_scale above 1."},
	{Name: "seed", Type: TypeInt, Min: f(-1), Max: f(4294967295), Placement: PlacementImage, Applies: []string{ApplyImageGen, ApplyImageEdit, ApplyLayers, ApplyUpscale},
		Description: "Random seed; a fixed seed makes the image reproducible. Unset or -1 = random (the response tells which)."},
	{Name: "strength", Type: TypeFloat, Min: f(0), Max: f(1), Default: 1.0, Placement: PlacementImage, Applies: imageEd,
		Description: "How much the edited area may change: 1 redraws it, lower values keep its structure. Used with a mask and by models without reference images."},
	{Name: "sampler", Type: TypeEnum, Enum: sdSamplers, Placement: PlacementImage, Applies: imageSampled,
		Description: "Sampling method."},
	{Name: "scheduler", Type: TypeEnum, Enum: sdSchedulers, Placement: PlacementImage, Applies: imageSampled,
		Description: "Noise schedule."},
	{Name: "flow_shift", Type: TypeFloat, Min: f(0), Max: f(100), Placement: PlacementImage, Applies: imageSampled,
		Description: "Shift of the noise schedule of flow models; higher values favour composition over detail."},
	{Name: "output_format", Type: TypeEnum, Enum: []string{"png", "jpeg", "webp"}, Default: "png", Placement: PlacementImage, Applies: []string{ApplyImageGen, ApplyImageEdit, ApplyUpscale},
		Description: "File format of the result. PNG is lossless."},
	{Name: "output_compression", Type: TypeInt, Min: f(0), Max: f(100), Placement: PlacementImage, Applies: []string{ApplyImageGen, ApplyImageEdit, ApplyUpscale},
		Description: "Quality of JPEG and WebP output (100 = best)."},
	{Name: "scale", Type: TypeInt, Min: f(1), Max: f(4), Default: int64(2), Placement: PlacementImage, Applies: upscale,
		Description: "Enlargement factor for width and height: 2 or 4; 1 keeps the size and only adds detail, which not every model can do."},
	{Name: "creativity", Type: TypeInt, Min: f(0), Max: f(8), Default: int64(2), Placement: PlacementImage, Applies: upscale,
		Description: "How much detail the model may invent. Low values stay close to the original and keep text readable. Ignored by models without this setting."},
	{Name: "layers", Type: TypeInt, Min: f(1), Max: f(10), Default: int64(3), Placement: PlacementImage, Applies: []string{ApplyLayers},
		Description: "Number of layers to split the image into. Time and memory grow with it."},
	{Name: "max_megapixels", Type: TypeFloat, Min: f(0.05), Max: f(32), Default: 4.0, DeploymentLevel: true, Placement: PlacementImage, Applies: []string{ApplyImageGen, ApplyImageEdit, ApplyLayers, ApplyUpscale},
		Description: "Largest result as a multiple of 1024 x 1024 pixels. Time and memory grow with it."},
	{Name: "vae_tiling", Type: TypeBool, Default: false, DeploymentLevel: true, Placement: PlacementImage, Applies: imageSampled,
		Description: "Convert between pixels and the model's latent space in tiles: much less memory for large images, slightly slower."},
}

// rembgSpecs: parameters of background removal.
var rembgSpecs = []Spec{
	{Name: "mask_only", Type: TypeBool, Default: false, Placement: PlacementImage, Applies: cutout,
		Description: "Return the mask (white = foreground) instead of the picture with a transparent background."},
	{Name: "clean_edges", Type: TypeBool, Default: false, Placement: PlacementImage, Applies: cutout,
		Description: "Remove the color of the old background from half-transparent edges such as hair. Takes a little longer."},
	{Name: "max_megapixels", Type: TypeFloat, Min: f(0.05), Max: f(16), Default: 16.0, DeploymentLevel: true, Placement: PlacementImage, Applies: cutout,
		Description: "Largest image as a multiple of 1024 x 1024 pixels."},
}
