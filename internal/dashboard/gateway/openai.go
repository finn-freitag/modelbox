package gateway

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/httpx"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// ---------------------------------------------------------------- request types

type openAIContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL *struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

type openAIToolCallIn struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type openAIMessage struct {
	Role       string             `json:"role"`
	Content    json.RawMessage    `json:"content"`
	Name       string             `json:"name"`
	ToolCalls  []openAIToolCallIn `json:"tool_calls"`
	ToolCallID string             `json:"tool_call_id"`
}

type stringList []string

func (s *stringList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*s = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("must be a string or an array of strings")
	}
	*s = many
	return nil
}

// OpenAIChatRequest is the accepted subset of the OpenAI chat request.
type OpenAIChatRequest struct {
	Model         string          `json:"model"`
	Messages      []openAIMessage `json:"messages"`
	Stream        bool            `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	Temperature         *float64          `json:"temperature"`
	TopP                *float64          `json:"top_p"`
	MaxTokens           *int64            `json:"max_tokens"`
	MaxCompletionTokens *int64            `json:"max_completion_tokens"`
	Stop                stringList        `json:"stop"`
	Seed                *int64            `json:"seed"`
	PresencePenalty     *float64          `json:"presence_penalty"`
	FrequencyPenalty    *float64          `json:"frequency_penalty"`
	Tools               []json.RawMessage `json:"tools"`
	ToolChoice          json.RawMessage   `json:"tool_choice"`
	ResponseFormat      *struct {
		Type       string `json:"type"`
		JSONSchema *struct {
			Name   string          `json:"name"`
			Schema json.RawMessage `json:"schema"`
		} `json:"json_schema"`
	} `json:"response_format"`
	ReasoningEffort string          `json:"reasoning_effort"`
	Logprobs        *bool           `json:"logprobs"`
	TopLogprobs     *int64          `json:"top_logprobs"`
	N               *int            `json:"n"`
	User            string          `json:"user"`
	TopK            *int64          `json:"top_k"`
	MinP            *float64        `json:"min_p"`
	RepeatPenalty   *float64        `json:"repeat_penalty"`
	NumCtx          *int64          `json:"num_ctx"`
	KeepAlive       json.RawMessage `json:"keep_alive"`
	Options         options.Values  `json:"options"`
	LogitBias       json.RawMessage `json:"logit_bias"`
}

func (r *OpenAIChatRequest) requestOptions() (options.Values, error) {
	opts := options.Values{}
	put := func(name string, v any) { opts[name] = v }
	if r.Temperature != nil {
		put("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		put("top_p", *r.TopP)
	}
	if r.MaxCompletionTokens != nil {
		put("num_predict", *r.MaxCompletionTokens)
	} else if r.MaxTokens != nil {
		put("num_predict", *r.MaxTokens)
	}
	if len(r.Stop) > 0 {
		put("stop", []any(toAny(r.Stop)))
	}
	if r.Seed != nil {
		put("seed", *r.Seed)
	}
	if r.PresencePenalty != nil {
		put("presence_penalty", *r.PresencePenalty)
	}
	if r.FrequencyPenalty != nil {
		put("frequency_penalty", *r.FrequencyPenalty)
	}
	if r.TopK != nil {
		put("top_k", *r.TopK)
	}
	if r.MinP != nil {
		put("min_p", *r.MinP)
	}
	if r.RepeatPenalty != nil {
		put("repeat_penalty", *r.RepeatPenalty)
	}
	if r.NumCtx != nil {
		put("num_ctx", *r.NumCtx)
	}
	if len(r.KeepAlive) > 0 && string(r.KeepAlive) != "null" {
		var v any
		_ = json.Unmarshal(r.KeepAlive, &v)
		put("keep_alive", v)
	}
	if r.Logprobs != nil {
		put("logprobs", *r.Logprobs)
	}
	if r.TopLogprobs != nil {
		put("top_logprobs", *r.TopLogprobs)
	}
	switch r.ReasoningEffort {
	case "":
	case "none":
		put("think", false)
	case "low", "medium", "high":
		put("think", r.ReasoningEffort)
	default:
		return nil, apierr.New(apierr.Validation, "reasoning_effort must be none, low, medium or high")
	}
	if rf := r.ResponseFormat; rf != nil {
		switch rf.Type {
		case "", "text":
		case "json_object":
			put("format", "json")
		case "json_schema":
			if rf.JSONSchema == nil || len(rf.JSONSchema.Schema) == 0 {
				return nil, apierr.New(apierr.Validation, "response_format.json_schema.schema is required")
			}
			var s any
			if err := json.Unmarshal(rf.JSONSchema.Schema, &s); err != nil {
				return nil, apierr.New(apierr.Validation, "response_format.json_schema.schema must be JSON")
			}
			put("format", s)
		default:
			return nil, apierr.New(apierr.Validation, "unsupported response_format.type %q", rf.Type)
		}
	}
	for k, v := range r.Options {
		opts[k] = v
	}
	return opts, nil
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// decodeImageData extracts base64 from a data URL (or bare base64) and
// enforces the size limit.
func decodeImageData(s string, max int64) (string, error) {
	b64 := s
	if strings.HasPrefix(s, "data:") {
		comma := strings.IndexByte(s, ',')
		if comma < 0 {
			return "", apierr.New(apierr.Validation, "malformed data URL")
		}
		meta := s[5:comma]
		if !strings.HasSuffix(meta, ";base64") || !strings.HasPrefix(meta, "image/") {
			return "", apierr.New(apierr.Validation, "image data URLs must be data:image/<type>;base64,...")
		}
		b64 = s[comma+1:]
	} else if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return "", apierr.New(apierr.Validation, "remote image URLs are not supported; send a base64 data URL")
	}
	if int64(base64.StdEncoding.DecodedLen(len(b64))) > max {
		return "", apierr.New(apierr.PayloadTooLarge, "image exceeds %d bytes", max)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(b64); err != nil {
			return "", apierr.New(apierr.Validation, "image is not valid base64")
		}
	}
	if len(raw) == 0 {
		return "", apierr.New(apierr.Validation, "image is empty")
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// translateMessages converts OpenAI messages to ollama messages.
func translateMessages(in []openAIMessage, maxImage int64) ([]ollamaMessage, bool, error) {
	var out []ollamaMessage
	images := false
	toolNames := map[string]string{}
	for i, m := range in {
		om := ollamaMessage{Role: m.Role}
		switch m.Role {
		case "system", "user", "assistant", "tool":
		case "developer":
			om.Role = "system"
		default:
			return nil, false, apierr.New(apierr.Validation, "messages[%d]: unsupported role %q", i, m.Role)
		}
		if len(m.Content) > 0 && string(m.Content) != "null" {
			var s string
			if err := json.Unmarshal(m.Content, &s); err == nil {
				om.Content = s
			} else {
				var parts []openAIContentPart
				if err := json.Unmarshal(m.Content, &parts); err != nil {
					return nil, false, apierr.New(apierr.Validation, "messages[%d].content must be a string or an array of parts", i)
				}
				var texts []string
				for _, p := range parts {
					switch p.Type {
					case "text":
						texts = append(texts, p.Text)
					case "image_url":
						if p.ImageURL == nil {
							return nil, false, apierr.New(apierr.Validation, "messages[%d]: image_url part without url", i)
						}
						img, err := decodeImageData(p.ImageURL.URL, maxImage)
						if err != nil {
							return nil, false, err
						}
						om.Images = append(om.Images, img)
						images = true
					default:
						return nil, false, apierr.New(apierr.Validation, "messages[%d]: unsupported content part %q", i, p.Type)
					}
				}
				om.Content = strings.Join(texts, "\n")
			}
		}
		for _, tc := range m.ToolCalls {
			var otc ollamaToolCall
			otc.ID = tc.ID
			otc.Function.Name = tc.Function.Name
			args := tc.Function.Arguments
			var s string
			if json.Unmarshal(args, &s) == nil {
				args = json.RawMessage(s)
			}
			if len(args) == 0 || !json.Valid(args) {
				args = json.RawMessage("{}")
			}
			otc.Function.Arguments = args
			om.ToolCalls = append(om.ToolCalls, otc)
			if tc.ID != "" {
				toolNames[tc.ID] = tc.Function.Name
			}
		}
		if m.Role == "tool" {
			om.ToolName = toolNames[m.ToolCallID]
			if om.ToolName == "" {
				om.ToolName = m.Name
			}
		}
		out = append(out, om)
	}
	return out, images, nil
}

// buildOllamaBody assembles an ollama request body.
func buildOllamaBody(model string, stream bool, placed map[options.Placement]options.Values, extra map[string]any) map[string]any {
	body := map[string]any{"model": model, "stream": stream}
	for k, v := range extra {
		body[k] = v
	}
	if o := placed[options.PlacementOptions]; len(o) > 0 {
		body["options"] = o
	}
	for k, v := range placed[options.PlacementRequest] {
		body[k] = v
	}
	return body
}

func ollamaName(d *store.Deployment) string { return d.Template.ModelRef.Name }

func newID(prefix string) string { return prefix + httpx.NewRequestID() + httpx.NewRequestID()[:8] }

// ---------------------------------------------------------------- handlers

// OpenAIModels serves GET /v1/models.
func (g *Gateway) OpenAIModels(w http.ResponseWriter, r *http.Request, p *authz.Principal) {
	ms, err := g.Core.AccessibleModels(r.Context(), p, authz.SurfaceInference)
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	data := []any{}
	for _, m := range ms {
		if g.Core.Ready(m) {
			data = append(data, g.openAIModel(m))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (g *Gateway) openAIModel(m core.Model) map[string]any {
	return map[string]any{"id": m.D.Slug, "object": "model", "created": m.D.CreatedAt.Unix(), "owned_by": "modelbox",
		"x_modelbox": map[string]any{"name": m.D.Name, "capabilities": m.D.Template.Capabilities, "driver": m.D.Driver, "ready": g.Core.Ready(m)}}
}

// OpenAIModel serves GET /v1/models/{model}.
func (g *Gateway) OpenAIModel(w http.ResponseWriter, r *http.Request, p *authz.Principal) {
	m, err := g.Core.ResolveModel(r.Context(), p, authz.SurfaceInference, r.PathValue("model"))
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, g.openAIModel(m))
}

// resolveForInference resolves, checks readiness and rate limit.
func (g *Gateway) resolveForInference(ctx context.Context, p *authz.Principal, slug string, keyLimit *int) (core.Model, error) {
	if slug == "" {
		return core.Model{}, apierr.New(apierr.Validation, "model is required")
	}
	m, err := g.Core.ResolveModel(ctx, p, authz.SurfaceInference, slug)
	if err != nil {
		return m, err
	}
	if err := g.RateLimit(p, m, keyLimit); err != nil {
		return m, err
	}
	return m, nil
}

// OpenAIChat serves POST /v1/chat/completions.
func (g *Gateway) OpenAIChat(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	var req OpenAIChatRequest
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, false); err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	m, err := g.resolveForInference(r.Context(), p, req.Model, keyLimit)
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	body, err := g.openAIChatBody(m, &req)
	if err == nil {
		err = g.requireReady(m)
	}
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	ctx, cancel := g.withTimeout(r.Context())
	defer cancel()
	resp, err := g.postJSON(ctx, m, "/api/chat", body)
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	defer resp.Body.Close()
	meta := openAIStreamMeta{ID: newID("chatcmpl-"), Model: m.D.Slug, Created: time.Now().Unix()}
	if req.Stream {
		meta.IncludeUsage = req.StreamOptions != nil && req.StreamOptions.IncludeUsage
		pt, ct, err := streamOpenAIChat(ctx, w, resp.Body, meta, g.KeepAlive)
		g.record(p, m, start, pt, ct, err)
		return
	}
	var c ollamaChunk
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil || c.Error != "" {
		ferr := ctxErr(ctx)
		if ferr == nil {
			msg := c.Error
			if msg == "" {
				msg = "invalid backend response"
			}
			ferr = apierr.New(apierr.UpstreamError, "%s", msg)
		}
		g.record(p, m, start, 0, 0, ferr)
		httpx.WriteOpenAIError(w, r, g.Log, ferr)
		return
	}
	msg := map[string]any{"role": "assistant", "content": ""}
	tools := false
	if c.Message != nil {
		msg["content"] = c.Message.Content
		if c.Message.Thinking != "" {
			msg["reasoning"] = c.Message.Thinking
		}
		if len(c.Message.ToolCalls) > 0 {
			tools = true
			var tcs []any
			for i, tc := range c.Message.ToolCalls {
				tcs = append(tcs, openAIToolCall(tc, i, false))
			}
			msg["tool_calls"] = tcs
			if c.Message.Content == "" {
				msg["content"] = nil
			}
		}
	}
	g.record(p, m, start, c.PromptEvalCount, c.EvalCount, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": meta.ID, "object": "chat.completion", "created": meta.Created, "model": m.D.Slug,
		"system_fingerprint": "modelbox", "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finishReason(c.DoneReason, tools), "logprobs": nil}},
		"usage": c.usage()})
}

// openAIChatBody validates and translates a chat request.
func (g *Gateway) openAIChatBody(m core.Model, req *OpenAIChatRequest) (map[string]any, error) {
	if err := requireCap(m, "chat", catalog.CapChat); err != nil {
		return nil, err
	}
	if len(req.Messages) == 0 {
		return nil, apierr.New(apierr.Validation, "messages must not be empty")
	}
	if req.N != nil && *req.N != 1 {
		return nil, apierr.New(apierr.Validation, "n > 1 is not supported")
	}
	if len(req.LogitBias) > 0 && string(req.LogitBias) != "null" && string(req.LogitBias) != "{}" {
		return nil, apierr.New(apierr.Validation, "logit_bias is not supported")
	}
	msgs, images, err := translateMessages(req.Messages, g.Core.Settings().MaxBinaryInputBytes)
	if err != nil {
		return nil, err
	}
	if images {
		if err := requireCap(m, "image input", catalog.CapVision); err != nil {
			return nil, err
		}
	}
	tools := req.Tools
	if len(req.ToolChoice) > 0 && string(req.ToolChoice) != "null" {
		var tc string
		if json.Unmarshal(req.ToolChoice, &tc) != nil {
			return nil, apierr.New(apierr.Validation, "tool_choice objects are not supported (use auto or none)")
		}
		switch tc {
		case "none":
			tools = nil
		case "auto":
		default:
			return nil, apierr.New(apierr.Validation, "tool_choice %q is not supported (use auto or none)", tc)
		}
	}
	if len(tools) > 0 {
		if err := requireCap(m, "tools", catalog.CapTools); err != nil {
			return nil, err
		}
	}
	opts, err := req.requestOptions()
	if err != nil {
		return nil, err
	}
	placed, err := g.MergeOptions(m, options.ApplyChat, opts)
	if err != nil {
		return nil, err
	}
	extra := map[string]any{"messages": msgs}
	if len(tools) > 0 {
		extra["tools"] = tools
	}
	return buildOllamaBody(ollamaName(m.D), req.Stream, placed, extra), nil
}

// OpenAICompletionRequest is the accepted subset of /v1/completions.
type OpenAICompletionRequest struct {
	Model         string          `json:"model"`
	Prompt        json.RawMessage `json:"prompt"`
	Suffix        string          `json:"suffix"`
	Stream        bool            `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	Temperature      *float64       `json:"temperature"`
	TopP             *float64       `json:"top_p"`
	MaxTokens        *int64         `json:"max_tokens"`
	Stop             stringList     `json:"stop"`
	Seed             *int64         `json:"seed"`
	PresencePenalty  *float64       `json:"presence_penalty"`
	FrequencyPenalty *float64       `json:"frequency_penalty"`
	Options          options.Values `json:"options"`
}

// OpenAICompletions serves POST /v1/completions.
func (g *Gateway) OpenAICompletions(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	var req OpenAICompletionRequest
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, false); err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	m, err := g.resolveForInference(r.Context(), p, req.Model, keyLimit)
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	var prompt string
	if err := json.Unmarshal(req.Prompt, &prompt); err != nil {
		var one []string
		if json.Unmarshal(req.Prompt, &one) == nil && len(one) == 1 {
			prompt = one[0]
		} else {
			httpx.WriteOpenAIError(w, r, g.Log, apierr.New(apierr.Validation, "prompt must be a single string"))
			return
		}
	}
	cr := OpenAIChatRequest{Temperature: req.Temperature, TopP: req.TopP, MaxTokens: req.MaxTokens, Stop: req.Stop, Seed: req.Seed,
		PresencePenalty: req.PresencePenalty, FrequencyPenalty: req.FrequencyPenalty, Options: req.Options}
	opts, err := cr.requestOptions()
	var placed map[options.Placement]options.Values
	if err == nil {
		err = requireCap(m, "text completion", catalog.CapCompletion, catalog.CapChat)
	}
	if err == nil {
		placed, err = g.MergeOptions(m, options.ApplyGenerate, opts)
	}
	if err == nil {
		err = g.requireReady(m)
	}
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	extra := map[string]any{"prompt": prompt}
	if req.Suffix != "" {
		extra["suffix"] = req.Suffix
	}
	ctx, cancel := g.withTimeout(r.Context())
	defer cancel()
	resp, err := g.postJSON(ctx, m, "/api/generate", buildOllamaBody(ollamaName(m.D), req.Stream, placed, extra))
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	defer resp.Body.Close()
	meta := openAIStreamMeta{ID: newID("cmpl-"), Model: m.D.Slug, Created: time.Now().Unix()}
	if req.Stream {
		meta.IncludeUsage = req.StreamOptions != nil && req.StreamOptions.IncludeUsage
		pt, ct, err := streamOpenAICompletion(ctx, w, resp.Body, meta, g.KeepAlive)
		g.record(p, m, start, pt, ct, err)
		return
	}
	var c ollamaChunk
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil || c.Error != "" {
		ferr := ctxErr(ctx)
		if ferr == nil {
			ferr = apierr.New(apierr.UpstreamError, "invalid backend response")
		}
		g.record(p, m, start, 0, 0, ferr)
		httpx.WriteOpenAIError(w, r, g.Log, ferr)
		return
	}
	g.record(p, m, start, c.PromptEvalCount, c.EvalCount, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": meta.ID, "object": "text_completion", "created": meta.Created, "model": m.D.Slug,
		"choices": []any{map[string]any{"index": 0, "text": c.Response, "finish_reason": finishReason(c.DoneReason, false), "logprobs": nil}},
		"usage":   c.usage()})
}

// OpenAIEmbeddings serves POST /v1/embeddings.
func (g *Gateway) OpenAIEmbeddings(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	var req struct {
		Model          string          `json:"model"`
		Input          json.RawMessage `json:"input"`
		EncodingFormat string          `json:"encoding_format"`
		Dimensions     *int64          `json:"dimensions"`
		User           string          `json:"user"`
		Options        options.Values  `json:"options"`
	}
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, false); err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	m, err := g.resolveForInference(r.Context(), p, req.Model, keyLimit)
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	if req.EncodingFormat != "" && req.EncodingFormat != "float" && req.EncodingFormat != "base64" {
		httpx.WriteOpenAIError(w, r, g.Log, apierr.New(apierr.Validation, "encoding_format must be float or base64"))
		return
	}
	opts := options.Values{}
	for k, v := range req.Options {
		opts[k] = v
	}
	if req.Dimensions != nil {
		opts["dimensions"] = *req.Dimensions
	}
	res, err := g.embed(r.Context(), m, req.Input, opts)
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	g.record(p, m, start, res.PromptEvalCount, 0, nil)
	data := make([]any, len(res.Embeddings))
	for i, e := range res.Embeddings {
		var emb any = e
		if req.EncodingFormat == "base64" {
			buf := make([]byte, 4*len(e))
			for j, f := range e {
				binary.LittleEndian.PutUint32(buf[4*j:], math.Float32bits(float32(f)))
			}
			emb = base64.StdEncoding.EncodeToString(buf)
		}
		data[i] = map[string]any{"object": "embedding", "index": i, "embedding": emb}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data, "model": m.D.Slug,
		"usage": map[string]any{"prompt_tokens": res.PromptEvalCount, "total_tokens": res.PromptEvalCount}})
}

type embedResult struct {
	Embeddings      [][]float64 `json:"embeddings"`
	PromptEvalCount int64       `json:"prompt_eval_count"`
	Error           string      `json:"error"`
}

// ParseEmbedInput accepts a string or an array of strings.
func ParseEmbedInput(raw json.RawMessage) ([]string, error) {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil || len(many) == 0 {
		return nil, apierr.New(apierr.Validation, "input must be a string or a non-empty array of strings (token arrays are not supported)")
	}
	if len(many) > 2048 {
		return nil, apierr.New(apierr.Validation, "input has more than 2048 items")
	}
	return many, nil
}

// embed runs /api/embed.
func (g *Gateway) embed(ctx context.Context, m core.Model, input json.RawMessage, opts options.Values) (*embedResult, error) {
	if err := requireCap(m, "embeddings", catalog.CapEmbeddings); err != nil {
		return nil, err
	}
	in, err := ParseEmbedInput(input)
	if err != nil {
		return nil, err
	}
	return g.EmbedTexts(ctx, m, in, opts)
}

// EmbedTexts embeds texts (capability embeddings required).
func (g *Gateway) EmbedTexts(ctx context.Context, m core.Model, in []string, opts options.Values) (*embedResult, error) {
	if err := requireCap(m, "embeddings", catalog.CapEmbeddings); err != nil {
		return nil, err
	}
	placed, err := g.MergeOptions(m, options.ApplyEmbed, opts)
	if err != nil {
		return nil, err
	}
	if err := g.requireReady(m); err != nil {
		return nil, err
	}
	ctx, cancel := g.withTimeout(ctx)
	defer cancel()
	resp, err := g.postJSON(ctx, m, "/api/embed", buildOllamaBody(ollamaName(m.D), false, placed, map[string]any{"input": in}))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var res embedResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || res.Error != "" {
		return nil, apierr.New(apierr.UpstreamError, "invalid backend response")
	}
	if len(res.Embeddings) != len(in) {
		return nil, apierr.New(apierr.UpstreamError, "backend returned %d embeddings for %d inputs", len(res.Embeddings), len(in))
	}
	return &res, nil
}
