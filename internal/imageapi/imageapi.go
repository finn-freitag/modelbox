// Package imageapi is the format of image jobs between the dashboard and the
// node agents: the dashboard posts a Request to a driver that serves Path, the
// node answers with a stream of Events, one JSON object per line. It hides the
// differences between image backends from the dashboard.
package imageapi

// Path is the upstream path image drivers serve.
const Path = "/v1/images"

// Operations.
const (
	OpGenerate = "generate" // text → image
	OpEdit     = "edit"     // image(s) + text → image, optionally only where Mask is white
	OpUpscale  = "upscale"  // image → larger image
	OpCutout   = "cutout"   // image → image without background, or its mask
	OpLayers   = "layers"   // image → transparent layers, the background first
)

// Request is one image job. Image data is base64 without a data URL prefix.
type Request struct {
	Op     string `json:"op"`
	Prompt string `json:"prompt,omitempty"`
	// Images are the inputs; the first one is the image to change, further ones
	// (only for edits) are references.
	Images []string `json:"images,omitempty"`
	// Mask is a grayscale image of the same size as the first input: white =
	// redraw, black = keep.
	Mask    string  `json:"mask,omitempty"`
	Options Options `json:"options"`
}

// Options are the parameters of a job (see options.Specs for the drivers);
// nil = the model's default.
type Options struct {
	Width             *int64   `json:"width,omitempty"`
	Height            *int64   `json:"height,omitempty"`
	N                 *int64   `json:"n,omitempty"`
	Steps             *int64   `json:"steps,omitempty"`
	CFGScale          *float64 `json:"cfg_scale,omitempty"`
	DistilledGuidance *float64 `json:"distilled_guidance,omitempty"`
	NegativePrompt    *string  `json:"negative_prompt,omitempty"`
	Seed              *int64   `json:"seed,omitempty"`
	Strength          *float64 `json:"strength,omitempty"`
	Sampler           *string  `json:"sampler,omitempty"`
	Scheduler         *string  `json:"scheduler,omitempty"`
	FlowShift         *float64 `json:"flow_shift,omitempty"`
	OutputFormat      *string  `json:"output_format,omitempty"`
	OutputCompression *int64   `json:"output_compression,omitempty"`
	VAETiling         *bool    `json:"vae_tiling,omitempty"`
	Scale             *int64   `json:"scale,omitempty"`
	Creativity        *int64   `json:"creativity,omitempty"`
	Layers            *int64   `json:"layers,omitempty"`
	MaskOnly          *bool    `json:"mask_only,omitempty"`
	CleanEdges        *bool    `json:"clean_edges,omitempty"`
}

// Event statuses. Done, Failed end the stream.
const (
	StatusQueued  = "queued"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
)

// Event is one line of the answer.
type Event struct {
	Status string `json:"status"`
	Progress
	// Images are the results (base64) in format Format; only when done.
	Images []string `json:"images,omitempty"`
	Format string   `json:"format,omitempty"`
	// Error describes a failure.
	Error string `json:"error,omitempty"`
}

// Progress says what a running job is doing.
type Progress struct {
	// Stage is the backend's name of the current step, e.g. "loading",
	// "sampling" or "vae_decode".
	Stage string `json:"stage,omitempty"`
	// Completed of Total units of the stage are done (Total 0 = unknown).
	Completed int64 `json:"completed,omitempty"`
	Total     int64 `json:"total,omitempty"`
	// Image is the number of the image being sampled, from 1.
	Image     int64 `json:"image,omitempty"`
	ElapsedMS int64 `json:"elapsed_ms,omitempty"`
}
