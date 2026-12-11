package options

// Driver names known to modelbox.
const (
	DriverOllama     = "ollama"
	DriverWhisperCPP = "whispercpp"
)

// Endpoint kinds used in Spec.Applies.
const (
	ApplyChat       = "chat"
	ApplyGenerate   = "generate"
	ApplyEmbed      = "embed"
	ApplyTranscribe = "transcribe"
)

func f(v float64) *float64 { return &v }

var (
	textGen  = []string{ApplyChat, ApplyGenerate}
	allLLM   = []string{ApplyChat, ApplyGenerate, ApplyEmbed}
	whisperA = []string{ApplyTranscribe}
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
