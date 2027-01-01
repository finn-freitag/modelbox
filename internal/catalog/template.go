// Package catalog defines model templates (one YAML file per template under
// templates/), their strict validation and the generated catalog.json
// format. It is shared by cmd/catalog-gen (CI) and the dashboard, which
// re-validates every catalog source with the same code.
//
// The adjustable per-driver option schema lives in the sub-package
// options.
package catalog

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/finn-freitag/modelbox/internal/catalog/options"
)

// Driver names (aliases of the options package constants).
const (
	DriverOllama     = options.DriverOllama
	DriverWhisperCPP = options.DriverWhisperCPP
	DriverSDCPP      = options.DriverSDCPP
	DriverRembg      = options.DriverRembg
)

// Capability is something a model can do.
type Capability string

// Capabilities.
const (
	CapChat       Capability = "chat"
	CapCompletion Capability = "completion"
	CapVision     Capability = "vision"
	CapEmbeddings Capability = "embeddings"
	CapOCR        Capability = "ocr"
	CapSTT        Capability = "stt"
	CapTools      Capability = "tools"
	CapImageGen   Capability = "image-gen"
	CapImageEdit  Capability = "image-edit"
	// CapImageUpscale enlarges pictures, CapImageCutout removes their
	// background, CapImageLayers splits them into layers.
	CapImageUpscale Capability = "image-upscale"
	CapImageCutout  Capability = "image-cutout"
	CapImageLayers  Capability = "image-layers"
)

// AllCapabilities lists every valid capability.
var AllCapabilities = []Capability{CapChat, CapCompletion, CapVision, CapEmbeddings, CapOCR, CapSTT, CapTools, CapImageGen, CapImageEdit,
	CapImageUpscale, CapImageCutout, CapImageLayers}

// MCP tool names a template can expose.
const (
	ToolChat       = "chat"
	ToolComplete   = "complete"
	ToolEmbed      = "embed"
	ToolSimilarity = "similarity"
	ToolOCR        = "ocr"
	ToolTranscribe = "transcribe"

	ToolGenerateImage = "generate_image"
	ToolEditImage     = "edit_image"
	ToolUpscaleImage  = "upscale_image"
	ToolCutout        = "remove_background"
	ToolSplitLayers   = "split_layers"
)

// AllMCPTools lists every valid MCP tool name.
var AllMCPTools = []string{ToolChat, ToolComplete, ToolEmbed, ToolSimilarity, ToolOCR, ToolTranscribe, ToolGenerateImage, ToolEditImage,
	ToolUpscaleImage, ToolCutout, ToolSplitLayers}

// Template describes one installable model. YAML tags define the template
// file format, JSON tags the catalog.json / API format.
type Template struct {
	ID           string       `yaml:"id" json:"id"`
	Name         string       `yaml:"name" json:"name"`
	Vendor       string       `yaml:"vendor,omitempty" json:"vendor,omitempty"`
	Description  string       `yaml:"description,omitempty" json:"description,omitempty"`
	License      string       `yaml:"license" json:"license"`
	LicenseURL   string       `yaml:"license_url,omitempty" json:"license_url,omitempty"`
	Capabilities []Capability `yaml:"capabilities" json:"capabilities"`
	Driver       string       `yaml:"driver" json:"driver"`
	ModelRef     ModelRef     `yaml:"model_ref" json:"model_ref"`
	Requirements Requirements `yaml:"requirements" json:"requirements"`
	// Defaults are driver option values (see package options).
	Defaults options.Values `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	// Limits bound what callers (and deployment defaults) may set.
	Limits options.Limits `yaml:"limits,omitempty" json:"limits,omitempty"`
	Tags   []string       `yaml:"tags,omitempty" json:"tags,omitempty"`
	// MCPTools overrides the MCP tool set; derived from capabilities when
	// empty (see EffectiveMCPTools).
	MCPTools []string `yaml:"mcp_tools,omitempty" json:"mcp_tools,omitempty"`
	// SystemPrompt is a fixed system prompt (e.g. for OCR templates).
	SystemPrompt string `yaml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
}

// ModelRef identifies the model artifact. Ollama templates use Name (and
// optionally Digest); whispercpp and rembg templates use URL, SHA256 and Filename;
// sdcpp templates use Recipe and Files.
type ModelRef struct {
	// Name is the ollama model name, e.g. "gemma4:e4b" or "hf.co/user/repo:Q4_K_M".
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
	// Digest is the ollama manifest digest "sha256:<64 hex>" (optional).
	Digest string `yaml:"digest,omitempty" json:"digest,omitempty"`
	// URL is an https download URL on an allowlisted host.
	URL string `yaml:"url,omitempty" json:"url,omitempty"`
	// SHA256 is the lowercase hex sha256 of the downloaded file.
	SHA256 string `yaml:"sha256,omitempty" json:"sha256,omitempty"`
	// Filename is the target file name (no path components).
	Filename string `yaml:"filename,omitempty" json:"filename,omitempty"`
	// Recipe is the stable-diffusion.cpp recipe the files belong to, e.g.
	// "flux2-klein-4b": it defines the parts a model needs and how to run it.
	Recipe string `yaml:"recipe,omitempty" json:"recipe,omitempty"`
	// Files are the parts of a model that consists of several downloads.
	Files []ModelFile `yaml:"files,omitempty" json:"files,omitempty"`
}

// ModelFile is one part of a multi-file model.
type ModelFile struct {
	// Role is the recipe slot the file fills (see SDCPPRoles).
	Role     string `yaml:"role" json:"role"`
	URL      string `yaml:"url" json:"url"`
	SHA256   string `yaml:"sha256" json:"sha256"`
	Filename string `yaml:"filename" json:"filename"`
	// Size is the exact size in bytes (0 = unknown). It makes the progress
	// display and the disk accounting of shared files exact.
	Size int64 `yaml:"size,omitempty" json:"size,omitempty"`
}

// IsFile reports whether the reference is a file download (whispercpp, rembg).
func (r ModelRef) IsFile() bool { return r.URL != "" }

// Key is the identity of the model on a node, as drivers report it: the
// ollama name, the file name or the joined names of all files.
func (r ModelRef) Key() string {
	switch {
	case len(r.Files) > 0:
		parts := make([][2]string, len(r.Files))
		for i, f := range r.Files {
			parts[i] = [2]string{f.Role, f.Filename}
		}
		return FileSetKey(parts)
	case r.IsFile():
		return r.Filename
	}
	return r.Name
}

// FileSetKey is the identity of a multi-file model given the {role, file
// name} pairs of its files: the file names joined by "+", the main model
// first. It does not depend on the order of the files.
func FileSetKey(files [][2]string) string {
	rank := func(role string) int {
		if role == "diffusion_model" || role == "model" {
			return 0
		}
		return 1
	}
	files = slices.Clone(files)
	slices.SortFunc(files, func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(rank(a[0]), rank(b[0])), cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f[1]
	}
	return strings.Join(names, "+")
}

// Requirements are the resources a deployment reserves on a node.
type Requirements struct {
	RAM        Size `yaml:"ram" json:"ram_bytes"`
	VRAM       Size `yaml:"vram,omitempty" json:"vram_bytes,omitempty"`
	Disk       Size `yaml:"disk" json:"disk_bytes"`
	PrefersGPU bool `yaml:"prefers_gpu,omitempty" json:"prefers_gpu,omitempty"`
}

// HasCapability reports whether t declares c.
func (t *Template) HasCapability(c Capability) bool { return slices.Contains(t.Capabilities, c) }

// EffectiveMCPTools returns MCPTools if set, otherwise the tools derived
// from the capabilities (see MCPToolsFor).
func (t *Template) EffectiveMCPTools() []string {
	if len(t.MCPTools) > 0 {
		return slices.Clone(t.MCPTools)
	}
	return MCPToolsFor(t.Capabilities)
}

// MCPToolsFor derives MCP tools from capabilities: chat→chat,
// completion→complete, embeddings→embed+similarity, ocr→ocr,
// stt→transcribe, image-gen→generate_image, image-edit→edit_image,
// image-upscale→upscale_image, image-cutout→remove_background,
// image-layers→split_layers. vision and tools add no tool of their own. The
// result is in AllMCPTools order.
func MCPToolsFor(caps []Capability) []string {
	want := map[string]bool{}
	for _, c := range caps {
		switch c {
		case CapChat:
			want[ToolChat] = true
		case CapCompletion:
			want[ToolComplete] = true
		case CapEmbeddings:
			want[ToolEmbed], want[ToolSimilarity] = true, true
		case CapOCR:
			want[ToolOCR] = true
		case CapSTT:
			want[ToolTranscribe] = true
		case CapImageGen:
			want[ToolGenerateImage] = true
		case CapImageEdit:
			want[ToolEditImage] = true
		case CapImageUpscale:
			want[ToolUpscaleImage] = true
		case CapImageCutout:
			want[ToolCutout] = true
		case CapImageLayers:
			want[ToolSplitLayers] = true
		}
	}
	var out []string
	for _, tool := range AllMCPTools {
		if want[tool] {
			out = append(out, tool)
		}
	}
	return out
}

// Clone returns a deep copy of t (Defaults values are copied shallowly,
// which is sufficient for canonical option values that are never mutated).
func (t Template) Clone() Template {
	c := t
	c.Capabilities = slices.Clone(t.Capabilities)
	c.Tags = slices.Clone(t.Tags)
	c.MCPTools = slices.Clone(t.MCPTools)
	c.Defaults = maps.Clone(t.Defaults)
	c.Limits = maps.Clone(t.Limits)
	c.ModelRef.Files = slices.Clone(t.ModelRef.Files)
	return c
}
