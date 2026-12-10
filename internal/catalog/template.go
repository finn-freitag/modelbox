// Package catalog defines model templates (one YAML file per template under
// templates/), their strict validation and the generated catalog.json
// format. It is shared by cmd/catalog-gen (CI) and the dashboard, which
// re-validates every catalog source with the same code.
//
// The adjustable per-driver option schema lives in the sub-package
// options.
package catalog

import (
	"maps"
	"slices"

	"github.com/finn-freitag/modelbox/internal/catalog/options"
)

// Driver names (aliases of the options package constants).
const (
	DriverOllama     = options.DriverOllama
	DriverWhisperCPP = options.DriverWhisperCPP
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
)

// AllCapabilities lists every valid capability.
var AllCapabilities = []Capability{CapChat, CapCompletion, CapVision, CapEmbeddings, CapOCR, CapSTT, CapTools}

// MCP tool names a template can expose.
const (
	ToolChat       = "chat"
	ToolComplete   = "complete"
	ToolEmbed      = "embed"
	ToolSimilarity = "similarity"
	ToolOCR        = "ocr"
	ToolTranscribe = "transcribe"
)

// AllMCPTools lists every valid MCP tool name.
var AllMCPTools = []string{ToolChat, ToolComplete, ToolEmbed, ToolSimilarity, ToolOCR, ToolTranscribe}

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
// optionally Digest); whispercpp templates use URL, SHA256 and Filename.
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
}

// IsFile reports whether the reference is a file download (whispercpp).
func (r ModelRef) IsFile() bool { return r.URL != "" }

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
// stt→transcribe. vision and tools add no tool of their own. The result
// is in AllMCPTools order.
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
	return c
}
