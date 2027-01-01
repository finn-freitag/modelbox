// Package mcpsrv exposes deployed models as Model Context Protocol tools
// using the official Go SDK (github.com/modelcontextprotocol/go-sdk) over
// stateless Streamable HTTP (ARCHITECTURE.md §7.3).
//
//   - /mcp/{slug}: tools of one model (chat, complete, embed, similarity, ocr,
//     transcribe, generate_image, edit_image, ... – per the template's mcp_tools), each with an "options"
//     object whose schema carries the model's adjustable options and bounds.
//   - /mcp: the same tools with a required "model" argument (enum of the
//     key's usable models supporting the tool) plus list_models.
//
// Authentication: API key with scope "mcp" via auth.RequireBearerToken
// (Authorization: Bearer; x-api-key is accepted and converted). Access is
// re-evaluated per call (key scope ∩ owner grants). Requests carrying an
// Origin that is not the public origin are rejected with 403. Request bodies
// are capped; binary inputs are base64 with the max_binary_input_bytes cap;
// URL inputs only when the admin enabled allow_url_fetch (https only,
// private/loopback addresses refused).
package mcpsrv

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/gateway"
	"github.com/finn-freitag/modelbox/internal/dashboard/httpx"
	"github.com/finn-freitag/modelbox/internal/dashboard/version"
	"github.com/finn-freitag/modelbox/internal/imageapi"
)

// Server builds MCP handlers.
type Server struct {
	Core    *core.Core
	GW      *gateway.Gateway
	Log     *slog.Logger
	Origin  string // public origin
	MaxBody int64
	fetcher *fetcher
}

// New returns an MCP server.
func New(c *core.Core, gw *gateway.Gateway, log *slog.Logger, origin string, maxBody int64) *Server {
	return &Server{Core: c, GW: gw, Log: log, Origin: origin, MaxBody: maxBody, fetcher: newFetcher()}
}

type principalInfo struct {
	p         *authz.Principal
	rateLimit *int
}

// verify is the bearer token verifier.
func (s *Server) verify(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	p, k, err := s.Core.KeyPrincipal(ctx, token)
	if err != nil {
		if errors.Is(err, apierr.ErrNotFound) {
			return nil, auth.ErrInvalidToken
		}
		return nil, err
	}
	if !p.AllowSurface(authz.SurfaceMCP) {
		// A valid key without scope "mcp": no scopes and no principal, so
		// RequireBearerToken answers 403 insufficient_scope (like /v1 does for
		// keys without "inference") instead of 401 invalid_token.
		ti := &auth.TokenInfo{UserID: p.UserID}
		if k.ExpiresAt != nil {
			ti.Expiration = *k.ExpiresAt
		}
		return ti, nil
	}
	if s.GW != nil && s.GW.Usage != nil {
		s.GW.Usage.TouchKey(p)
	}
	ti := &auth.TokenInfo{UserID: p.UserID, Scopes: []string{string(authz.ScopeMCP)}, Extra: map[string]any{"mbx": principalInfo{p: p, rateLimit: k.RateLimitPerMinute}}}
	if k.ExpiresAt != nil {
		ti.Expiration = *k.ExpiresAt
	}
	return ti, nil
}

// Handler returns the http.Handler for /mcp and /mcp/{slug}.
func (s *Server) Handler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(s.serverFor, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		Logger:                       s.Log,
		MaxRequestBodyBytes:          s.MaxBody,
		PropagateRequestCancellation: true,
		DisableLocalhostProtection:   true, // Origin is validated below; Host may legitimately be localhost behind a proxy
	})
	// /mcp/{slug} for a model the key cannot use: answer like the other APIs
	// (404 not_found etc.) instead of the SDK's generic 400 when serverFor
	// returns no server.
	checked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slug := r.PathValue("slug"); slug != "" {
			if pi, ok := principalFrom(r); ok {
				if _, err := s.Core.ResolveModel(r.Context(), pi.p, authz.SurfaceMCP, slug); err != nil {
					httpx.WriteError(w, r, s.Log, err)
					return
				}
			}
		}
		h.ServeHTTP(w, r)
	})
	protected := auth.RequireBearerToken(s.verify, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true,
		Scopes: []string{string(authz.ScopeMCP)}})(checked)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && !strings.EqualFold(o, s.Origin) {
			httpx.WriteError(w, r, s.Log, apierr.New(apierr.Forbidden, "origin not allowed"))
			return
		}
		if r.Header.Get("Authorization") == "" {
			if k := r.Header.Get("X-Api-Key"); k != "" {
				r.Header.Set("Authorization", "Bearer "+k)
			}
		}
		protected.ServeHTTP(&authHeaderWriter{ResponseWriter: w}, r)
	})
}

// authHeaderWriter adds a WWW-Authenticate challenge to 401 responses.
type authHeaderWriter struct{ http.ResponseWriter }

func (a *authHeaderWriter) WriteHeader(code int) {
	if code == http.StatusUnauthorized && a.Header().Get("WWW-Authenticate") == "" {
		a.Header().Set("WWW-Authenticate", `Bearer realm="modelbox"`)
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *authHeaderWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *authHeaderWriter) Flush() { _ = http.NewResponseController(a.ResponseWriter).Flush() }

func principalFrom(r *http.Request) (principalInfo, bool) {
	ti := auth.TokenInfoFromContext(r.Context())
	if ti == nil {
		return principalInfo{}, false
	}
	pi, ok := ti.Extra["mbx"].(principalInfo)
	return pi, ok
}

// serverFor builds the (stateless, per-request) MCP server for the caller.
func (s *Server) serverFor(r *http.Request) *mcp.Server {
	pi, ok := principalFrom(r)
	if !ok {
		return nil
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "modelbox", Title: "modelbox local models", Version: version.Version},
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}, Instructions: "Tools run self-hosted AI models managed by modelbox."})
	ctx := r.Context()
	slug := r.PathValue("slug")
	if slug != "" {
		m, err := s.Core.ResolveModel(ctx, pi.p, authz.SurfaceMCP, slug)
		if err != nil {
			return nil // not reached: Handler answers inaccessible slugs first
		}
		for _, tool := range m.D.Template.EffectiveMCPTools() {
			s.addTool(srv, pi, tool, []core.Model{m}, false)
		}
		return srv
	}
	models, err := s.Core.AccessibleModels(ctx, pi.p, authz.SurfaceMCP)
	if err != nil {
		return nil
	}
	s.addListModels(srv, pi)
	for _, tool := range catalog.AllMCPTools {
		var ms []core.Model
		for _, m := range models {
			if slices.Contains(m.D.Template.EffectiveMCPTools(), tool) {
				ms = append(ms, m)
			}
		}
		if len(ms) > 0 {
			s.addTool(srv, pi, tool, ms, true)
		}
	}
	return srv
}

func (s *Server) addListModels(srv *mcp.Server, pi principalInfo) {
	srv.AddTool(&mcp.Tool{Name: "list_models", Title: "List models",
		Description: "List the models you can use, with capabilities, MCP tools and readiness.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			models, err := s.Core.AccessibleModels(ctx, pi.p, authz.SurfaceMCP)
			if err != nil {
				return toolError(err), nil
			}
			out := []map[string]any{}
			for _, m := range models {
				out = append(out, map[string]any{"model": m.D.Slug, "name": m.D.Name, "description": m.D.Template.Description,
					"capabilities": m.D.Template.Capabilities, "tools": m.D.Template.EffectiveMCPTools(), "ready": s.Core.Ready(m)})
			}
			s.GW.Usage.TouchKey(pi.p)
			return result(map[string]any{"models": out}, ""), nil
		})
}

// toolKind maps MCP tools to option endpoint kinds.
var toolKind = map[string]string{
	catalog.ToolChat: options.ApplyChat, catalog.ToolComplete: options.ApplyGenerate, catalog.ToolEmbed: options.ApplyEmbed,
	catalog.ToolSimilarity: options.ApplyEmbed, catalog.ToolOCR: options.ApplyChat, catalog.ToolTranscribe: options.ApplyTranscribe,
	catalog.ToolGenerateImage: options.ApplyImageGen, catalog.ToolEditImage: options.ApplyImageEdit,
	catalog.ToolUpscaleImage: options.ApplyUpscale, catalog.ToolCutout: options.ApplyCutout, catalog.ToolSplitLayers: options.ApplyLayers,
}

// optionsSchema returns the options property schema filtered to the tool.
func (s *Server) optionsSchema(tool string, ms []core.Model, aggregate bool) map[string]any {
	var sch map[string]any
	if !aggregate {
		sch = s.Core.OptionsSchema(ms[0])
	} else {
		var err error
		if sch, err = options.RequestSchema(ms[0].D.Driver, nil, nil, nil); err != nil {
			sch = map[string]any{"type": "object"}
		}
		sch["description"] = "Model options; defaults and bounds depend on the model (see the model's schema endpoint)."
		// Deployment-level options differ per model (and are mostly not
		// adjustable): leave them out of the shared schema.
		if props, ok := sch["properties"].(map[string]any); ok {
			for name, p := range props {
				if pm, ok := p.(map[string]any); ok && pm["x-modelbox-deployment-level"] == true {
					delete(props, name)
				}
			}
		}
	}
	delete(sch, "$schema")
	if props, ok := sch["properties"].(map[string]any); ok {
		for name := range props {
			if spec, ok := options.Lookup(ms[0].D.Driver, name); ok && !slices.Contains(spec.Applies, toolKind[tool]) {
				delete(props, name)
			}
		}
	}
	return sch
}

func (s *Server) addTool(srv *mcp.Server, pi principalInfo, tool string, ms []core.Model, aggregate bool) {
	props := map[string]any{}
	required := []string{}
	if aggregate {
		var slugs []string
		for _, m := range ms {
			slugs = append(slugs, m.D.Slug)
		}
		sort.Strings(slugs)
		props["model"] = map[string]any{"type": "string", "enum": slugs, "description": "Model slug (see list_models)."}
		required = append(required, "model")
	}
	props["options"] = s.optionsSchema(tool, ms, aggregate)
	allowURL := s.Core.Settings().AllowURLFetch
	var desc string
	var out map[string]any
	switch tool {
	case catalog.ToolChat:
		desc = "Chat with the model. Pass either prompt (+ optional system) or a messages array."
		props["prompt"] = map[string]any{"type": "string", "description": "User message."}
		props["system"] = map[string]any{"type": "string", "description": "Optional system prompt."}
		props["messages"] = map[string]any{"type": "array", "description": "Full conversation (alternative to prompt).",
			"items": map[string]any{"type": "object", "required": []string{"role", "content"}, "properties": map[string]any{
				"role": map[string]any{"type": "string", "enum": []string{"system", "user", "assistant"}}, "content": map[string]any{"type": "string"},
				"images": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Base64 images (vision models)."}}}}
		out = textOutSchema()
	case catalog.ToolComplete:
		desc = "Raw text completion of a prompt."
		props["prompt"] = map[string]any{"type": "string"}
		props["system"] = map[string]any{"type": "string"}
		required = append(required, "prompt")
		out = textOutSchema()
	case catalog.ToolEmbed:
		desc = "Compute embedding vectors for one or more texts."
		props["input"] = map[string]any{"oneOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 2048}}}
		required = append(required, "input")
		out = map[string]any{"type": "object", "properties": map[string]any{"embeddings": map[string]any{"type": "array"}, "dimensions": map[string]any{"type": "integer"}}}
	case catalog.ToolSimilarity:
		desc = "Rank documents by semantic similarity (cosine) to a query."
		props["query"] = map[string]any{"type": "string"}
		props["documents"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 1000}
		props["top_k"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 1000}
		required = append(required, "query", "documents")
		out = map[string]any{"type": "object", "properties": map[string]any{"results": map[string]any{"type": "array"}}}
	case catalog.ToolOCR:
		desc = "Extract text (Markdown) from an image (PNG/JPEG/WebP/GIF)."
		props["image"] = map[string]any{"type": "string", "description": "Base64 image or data URL."}
		if allowURL {
			props["url"] = map[string]any{"type": "string", "format": "uri", "description": "https URL of the image (fetched by the server)."}
		}
		if aggregate || strings.TrimSpace(ms[0].D.Template.SystemPrompt) == "" {
			props["prompt"] = map[string]any{"type": "string", "description": "Instructions (only for models without a fixed OCR prompt)."}
		}
		out = textOutSchema()
	case catalog.ToolTranscribe:
		desc = "Transcribe speech in an audio file (wav, mp3, m4a, ogg, flac, webm)."
		props["audio"] = map[string]any{"type": "string", "description": "Base64 audio."}
		props["filename"] = map[string]any{"type": "string"}
		if allowURL {
			props["url"] = map[string]any{"type": "string", "format": "uri", "description": "https URL of the audio (fetched by the server)."}
		}
		out = map[string]any{"type": "object"}
	case catalog.ToolGenerateImage:
		desc = "Create an image from a text description. Takes from a few seconds to several minutes, depending on the hardware."
		props["prompt"] = map[string]any{"type": "string", "description": "What the image should show."}
		required = append(required, "prompt")
		out = imageOutSchema()
	case catalog.ToolEditImage:
		desc = "Change an image as described, or create a new one from several images. Takes from a few seconds to several minutes, depending on the hardware."
		props["prompt"] = map[string]any{"type": "string", "description": "What to change."}
		props["images"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": gateway.MaxImageInputs,
			"description": "Base64 images or data URLs (PNG/JPEG/WebP): the one to change, then references."}
		if allowURL {
			props["url"] = map[string]any{"type": "string", "format": "uri", "description": "https URL of the image to change (fetched by the server; alternative to images)."}
		}
		props["mask"] = map[string]any{"type": "string", "description": "Optional base64 image: only the white areas are redrawn, black ones are kept."}
		props["keep_unmasked"] = map[string]any{"type": "boolean", "description": "Copy everything outside the mask unchanged from the original (default true with a mask)."}
		required = append(required, "prompt")
		if !allowURL {
			required = append(required, "images")
		}
		out = imageOutSchema()
	case catalog.ToolUpscaleImage, catalog.ToolCutout, catalog.ToolSplitLayers:
		switch tool {
		case catalog.ToolUpscaleImage:
			desc = "Enlarge an image by a factor (options.scale, 2 or 4) and sharpen its details."
		case catalog.ToolCutout:
			desc = "Remove the background of an image. Returns a PNG with transparency, or with options.mask_only the mask."
		default:
			desc = "Split an image into transparent layers (PNG), the background first. Hidden parts are filled in, so the layers can be moved. Can take several minutes."
			props["prompt"] = map[string]any{"type": "string", "description": "Optional description of what the image shows."}
		}
		props["image"] = map[string]any{"type": "string", "description": "Base64 image or data URL (PNG/JPEG/WebP)."}
		if allowURL {
			props["url"] = map[string]any{"type": "string", "format": "uri", "description": "https URL of the image (fetched by the server; alternative to image)."}
		} else {
			required = append(required, "image")
		}
		out = imageOutSchema()
	default:
		return
	}
	if !aggregate {
		desc += " Model: " + ms[0].D.Name + "."
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	t := &mcp.Tool{Name: tool, Description: desc, InputSchema: schema, OutputSchema: out,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(allowURL && slices.Contains([]string{catalog.ToolOCR, catalog.ToolTranscribe, catalog.ToolEditImage,
			catalog.ToolUpscaleImage, catalog.ToolCutout, catalog.ToolSplitLayers}, tool))}}
	srv.AddTool(t, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.call(ctx, pi, tool, ms, aggregate, req.Params.Arguments), nil
	})
}

func ptr[T any](v T) *T { return &v }

func textOutSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}, "usage": map[string]any{"type": "object"}}}
}

func imageOutSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"width": map[string]any{"type": "integer"}, "height": map[string]any{"type": "integer"},
		"seed": map[string]any{"type": "integer", "description": "Repeat the call with this seed to get the same image."}}}
}

type toolArgs struct {
	Model     string            `json:"model"`
	Options   options.Values    `json:"options"`
	Prompt    string            `json:"prompt"`
	System    string            `json:"system"`
	Messages  []gateway.Message `json:"messages"`
	Input     json.RawMessage   `json:"input"`
	Query     string            `json:"query"`
	Documents []string          `json:"documents"`
	TopK      int               `json:"top_k"`
	Image     string            `json:"image"`
	Audio     string            `json:"audio"`
	URL       string            `json:"url"`
	Filename  string            `json:"filename"`

	Images       []string `json:"images"`
	Mask         string   `json:"mask"`
	KeepUnmasked *bool    `json:"keep_unmasked"`
}

// call executes one tool call. Access is re-checked on every call.
func (s *Server) call(ctx context.Context, pi principalInfo, tool string, ms []core.Model, aggregate bool, raw json.RawMessage) *mcp.CallToolResult {
	var a toolArgs
	if len(raw) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return toolError(apierr.New(apierr.Validation, "invalid arguments: %v", err))
		}
	}
	slug := ms[0].D.Slug
	if aggregate {
		if a.Model == "" {
			return toolError(apierr.New(apierr.Validation, "model is required"))
		}
		slug = a.Model
	}
	m, err := s.Core.ResolveModel(ctx, pi.p, authz.SurfaceMCP, slug)
	if err != nil {
		return toolError(err)
	}
	if !slices.Contains(m.D.Template.EffectiveMCPTools(), tool) {
		return toolError(apierr.New(apierr.Validation, "model %q does not offer tool %s", slug, tool))
	}
	if err := s.GW.RateLimit(pi.p, m, pi.rateLimit); err != nil {
		return toolError(err)
	}
	release, err := s.GW.Acquire(pi.p)
	if err != nil {
		return toolError(err)
	}
	defer release()
	ctx = gateway.WithCaller(ctx, pi.p)
	start := time.Now()
	res, prompt, completion, err := s.run(ctx, m, tool, &a)
	if s.GW.Usage != nil {
		s.GW.Usage.Add(pi.p, m.D, time.Since(start), prompt, completion, gateway.ErrorCode(err))
	}
	if err != nil {
		return toolError(err)
	}
	return res
}

func (s *Server) run(ctx context.Context, m core.Model, tool string, a *toolArgs) (*mcp.CallToolResult, int64, int64, error) {
	max := s.Core.Settings().MaxBinaryInputBytes
	switch tool {
	case catalog.ToolChat:
		msgs := a.Messages
		if len(msgs) == 0 {
			if a.Prompt == "" {
				return nil, 0, 0, apierr.New(apierr.Validation, "prompt or messages is required")
			}
			if a.System != "" {
				msgs = append(msgs, gateway.Message{Role: "system", Content: a.System})
			}
			msgs = append(msgs, gateway.Message{Role: "user", Content: a.Prompt})
		}
		r, err := s.GW.Chat(ctx, m, msgs, nil, a.Options)
		if err != nil {
			return nil, 0, 0, err
		}
		return result(map[string]any{"text": r.Text, "usage": r.Usage}, r.Text), r.Usage.PromptTokens, r.Usage.CompletionTokens, nil
	case catalog.ToolComplete:
		r, err := s.GW.Generate(ctx, m, a.Prompt, a.System, a.Options)
		if err != nil {
			return nil, 0, 0, err
		}
		return result(map[string]any{"text": r.Text, "usage": r.Usage}, r.Text), r.Usage.PromptTokens, r.Usage.CompletionTokens, nil
	case catalog.ToolEmbed:
		in, err := gateway.ParseEmbedInput(a.Input)
		if err != nil {
			return nil, 0, 0, err
		}
		r, err := s.GW.EmbedTexts(ctx, m, in, a.Options)
		if err != nil {
			return nil, 0, 0, err
		}
		dims := 0
		if len(r.Embeddings) > 0 {
			dims = len(r.Embeddings[0])
		}
		return result(map[string]any{"embeddings": r.Embeddings, "dimensions": dims}, fmt.Sprintf("%d embeddings with %d dimensions", len(r.Embeddings), dims)), r.PromptEvalCount, 0, nil
	case catalog.ToolSimilarity:
		if a.Query == "" || len(a.Documents) == 0 || len(a.Documents) > 1000 {
			return nil, 0, 0, apierr.New(apierr.Validation, "query and 1-1000 documents are required")
		}
		r, err := s.GW.EmbedTexts(ctx, m, append([]string{a.Query}, a.Documents...), a.Options)
		if err != nil {
			return nil, 0, 0, err
		}
		type hit struct {
			Index    int     `json:"index"`
			Score    float64 `json:"score"`
			Document string  `json:"document"`
		}
		var hits []hit
		for i, d := range a.Documents {
			hits = append(hits, hit{Index: i, Score: Cosine(r.Embeddings[0], r.Embeddings[i+1]), Document: d})
		}
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
		if a.TopK > 0 && a.TopK < len(hits) {
			hits = hits[:a.TopK]
		}
		var sb strings.Builder
		for _, h := range hits {
			fmt.Fprintf(&sb, "%.4f  [%d] %s\n", h.Score, h.Index, truncate(h.Document, 200))
		}
		return result(map[string]any{"results": hits}, sb.String()), r.PromptEvalCount, 0, nil
	case catalog.ToolOCR:
		img := a.Image
		if img == "" && a.URL != "" {
			b, err := s.fetch(ctx, a.URL, max)
			if err != nil {
				return nil, 0, 0, err
			}
			img = base64.StdEncoding.EncodeToString(b)
		}
		if img == "" {
			return nil, 0, 0, apierr.New(apierr.Validation, "image is required")
		}
		r, err := s.GW.OCR(ctx, m, img, a.Prompt, a.Options)
		if err != nil {
			return nil, 0, 0, err
		}
		return result(map[string]any{"text": r.Text, "usage": r.Usage}, r.Text), r.Usage.PromptTokens, r.Usage.CompletionTokens, nil
	case catalog.ToolTranscribe:
		var audio []byte
		var err error
		switch {
		case a.Audio != "":
			if int64(base64.StdEncoding.DecodedLen(len(a.Audio))) > max {
				return nil, 0, 0, apierr.New(apierr.PayloadTooLarge, "audio exceeds %d bytes", max)
			}
			if audio, err = base64.StdEncoding.DecodeString(a.Audio); err != nil {
				return nil, 0, 0, apierr.New(apierr.Validation, "audio is not valid base64")
			}
		case a.URL != "":
			if audio, err = s.fetch(ctx, a.URL, max); err != nil {
				return nil, 0, 0, err
			}
		default:
			return nil, 0, 0, apierr.New(apierr.Validation, "audio is required")
		}
		opts := a.Options
		if opts == nil {
			opts = options.Values{}
		}
		opts["response_format"] = "json"
		body, _, err := s.GW.Transcribe(ctx, m, a.Filename, strings.NewReader(string(audio)), opts)
		if err != nil {
			return nil, 0, 0, err
		}
		var out map[string]any
		if json.Unmarshal(body, &out) != nil {
			out = map[string]any{"text": string(body)}
		}
		text, _ := out["text"].(string)
		return result(out, strings.TrimSpace(text)), 0, 0, nil
	case catalog.ToolGenerateImage, catalog.ToolEditImage, catalog.ToolUpscaleImage, catalog.ToolCutout, catalog.ToolSplitLayers:
		res, err := s.image(ctx, m, tool, a, max)
		return res, 0, 0, err
	}
	return nil, 0, 0, apierr.New(apierr.Validation, "unknown tool")
}

// imageOps maps the image tools to operations.
var imageOps = map[string]string{
	catalog.ToolGenerateImage: imageapi.OpGenerate, catalog.ToolEditImage: imageapi.OpEdit, catalog.ToolUpscaleImage: imageapi.OpUpscale,
	catalog.ToolCutout: imageapi.OpCutout, catalog.ToolSplitLayers: imageapi.OpLayers,
}

// image runs an image tool and returns the results as image content.
func (s *Server) image(ctx context.Context, m core.Model, tool string, a *toolArgs, max int64) (*mcp.CallToolResult, error) {
	in := gateway.ImageInput{Op: imageOps[tool], Prompt: a.Prompt, Options: a.Options}
	if in.Op != imageapi.OpGenerate {
		if a.Image != "" { // "images" is the name for edits, which take several
			a.Images = append([]string{a.Image}, a.Images...)
		}
		if a.URL != "" {
			if len(a.Images) > 0 {
				return nil, apierr.New(apierr.Validation, "pass either an image or url")
			}
			b, err := s.fetch(ctx, a.URL, max)
			if err != nil {
				return nil, err
			}
			in.Images = append(in.Images, b)
		}
		for _, x := range a.Images {
			b, err := gateway.ImageBytes(x, max)
			if err != nil {
				return nil, err
			}
			in.Images = append(in.Images, b)
		}
		if a.Mask != "" {
			var err error
			if in.Mask, err = gateway.ImageBytes(a.Mask, max); err != nil {
				return nil, err
			}
			in.KeepUnmasked = a.KeepUnmasked == nil || *a.KeepUnmasked
		}
	}
	out, err := s.GW.Images(ctx, m, in, nil)
	if err != nil {
		return nil, err
	}
	info := map[string]any{"width": out.Width, "height": out.Height}
	text := fmt.Sprintf("%d image(s), %dx%d", len(out.Images), out.Width, out.Height)
	if out.Seed >= 0 {
		info["seed"] = out.Seed
		text += fmt.Sprintf(", seed %d", out.Seed)
	}
	res := result(info, text)
	for _, b := range out.Images {
		res.Content = append(res.Content, &mcp.ImageContent{Data: b, MIMEType: "image/" + out.Format})
	}
	return res, nil
}

func (s *Server) fetch(ctx context.Context, url string, max int64) ([]byte, error) {
	if !s.Core.Settings().AllowURLFetch {
		return nil, apierr.New(apierr.Forbidden, "URL inputs are disabled by the administrator; send base64 data")
	}
	return s.fetcher.get(ctx, url, max)
}

// Cosine returns the cosine similarity of two vectors.
func Cosine(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func result(structured any, text string) *mcp.CallToolResult {
	if text == "" {
		b, _ := json.Marshal(structured)
		text = string(b)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, StructuredContent: structured}
}

func toolError(err error) *mcp.CallToolResult {
	e, ok := apierr.As(err)
	msg := e.Message
	if !ok {
		msg = "internal error"
	}
	if e.RetryAfter > 0 {
		msg += fmt.Sprintf("; retry after %d s", e.RetryAfter)
	}
	r := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "error (" + string(e.Code) + "): " + msg}}}
	r.IsError = true
	return r
}
