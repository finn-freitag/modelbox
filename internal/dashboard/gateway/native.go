package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/httpx"
)

// Message is a chat message in the native API (ollama format).
type Message = ollamaMessage

// DefaultOCRPrompt is used for vision models without a fixed system_prompt.
const DefaultOCRPrompt = "Extract all text from this image. Return it as Markdown, preserving structure (headings, lists, tables)."

// ---------------------------------------------------------------- reusable operations (native API + MCP)

// ChatResult is a completed chat.
type ChatResult struct {
	Message    map[string]any
	DoneReason string
	Usage      usageView
	Timings    timingsView
	Text       string
}

// Chat runs a non-streamed chat.
func (g *Gateway) Chat(ctx context.Context, m core.Model, msgs []Message, tools []json.RawMessage, opts options.Values) (*ChatResult, error) {
	body, err := g.chatBody(m, msgs, tools, opts, false)
	if err != nil {
		return nil, err
	}
	c, err := g.complete(ctx, m, "/api/chat", body)
	if err != nil {
		return nil, err
	}
	res := &ChatResult{Message: nativeMessage(c.Message), DoneReason: c.DoneReason, Usage: c.usage(), Timings: c.timings()}
	if c.Message != nil {
		res.Text = c.Message.Content
	}
	return res, nil
}

func (g *Gateway) chatBody(m core.Model, msgs []Message, tools []json.RawMessage, opts options.Values, stream bool) (out ollamaRequest, err error) {
	if err := requireCap(m, "chat", catalog.CapChat, catalog.CapOCR); err != nil {
		return out, err
	}
	if len(msgs) == 0 {
		return out, apierr.New(apierr.Validation, "messages must not be empty")
	}
	max := g.Core.Settings().MaxBinaryInputBytes
	images := false
	for i := range msgs {
		switch msgs[i].Role {
		case "system", "user", "assistant", "tool":
		default:
			return out, apierr.New(apierr.Validation, "messages[%d]: unsupported role %q", i, msgs[i].Role)
		}
		for j, img := range msgs[i].Images {
			b, err := decodeImageData(img, max)
			if err != nil {
				return out, err
			}
			msgs[i].Images[j] = b
			images = true
		}
		for j := range msgs[i].ToolCalls {
			if a := msgs[i].ToolCalls[j].Function.Arguments; len(a) == 0 || !json.Valid(a) {
				msgs[i].ToolCalls[j].Function.Arguments = json.RawMessage("{}")
			}
		}
	}
	if images {
		if err := requireCap(m, "image input", catalog.CapVision, catalog.CapOCR); err != nil {
			return out, err
		}
	}
	if len(tools) > 0 {
		if err := requireCap(m, "tools", catalog.CapTools); err != nil {
			return out, err
		}
	}
	routes, err := g.MergeOptions(m, options.ApplyChat, opts)
	if err != nil {
		return out, err
	}
	extra := map[string]any{"messages": msgs}
	if len(tools) > 0 {
		extra["tools"] = tools
	}
	return newOllamaRequest(m, stream, routes, extra), g.requireReady(m)
}

// complete posts a non-streamed request and decodes the single response.
func (g *Gateway) complete(ctx context.Context, m core.Model, path string, req ollamaRequest) (*ollamaChunk, error) {
	ctx, cancel := g.withTimeout(ctx)
	defer cancel()
	resp, err := g.postJSON(ctx, m, path, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var c ollamaChunk
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		if cerr := ctxErr(ctx); cerr != nil {
			return nil, cerr
		}
		return nil, apierr.New(apierr.UpstreamError, "invalid backend response")
	}
	if c.Error != "" {
		return nil, apierr.New(apierr.UpstreamError, "backend error: %s", c.Error)
	}
	return &c, nil
}

// Generate runs a non-streamed completion.
func (g *Gateway) Generate(ctx context.Context, m core.Model, prompt, system string, opts options.Values) (*ChatResult, error) {
	body, err := g.generateBody(m, NativeGenerateRequest{Prompt: prompt, System: system, Options: opts})
	if err != nil {
		return nil, err
	}
	c, err := g.complete(ctx, m, "/api/generate", body)
	if err != nil {
		return nil, err
	}
	return &ChatResult{Text: c.Response, DoneReason: c.DoneReason, Usage: c.usage(), Timings: c.timings()}, nil
}

// OCRPrompt returns the prompt text sent WITH the image as the user message
// (OCR templates like GLM-OCR use a raw prompt template that does not render
// system messages). A custom prompt is only allowed when the template has no
// fixed system_prompt.
func OCRPrompt(m core.Model, custom string) (string, error) {
	fixed := strings.TrimSpace(m.D.Template.SystemPrompt)
	custom = strings.TrimSpace(custom)
	switch {
	case fixed != "" && custom != "":
		return "", apierr.New(apierr.Validation, "model %q uses a fixed OCR prompt; prompt is not allowed", m.D.Slug)
	case fixed != "":
		return fixed, nil
	case custom != "":
		if len(custom) > 4096 {
			return "", apierr.New(apierr.Validation, "prompt longer than 4096 characters")
		}
		return custom, nil
	}
	return DefaultOCRPrompt, nil
}

// OCR recognizes text in an image (base64 or data URL).
func (g *Gateway) OCR(ctx context.Context, m core.Model, image, prompt string, opts options.Values) (*ChatResult, error) {
	if err := requireCap(m, "OCR", catalog.CapOCR, catalog.CapVision); err != nil {
		return nil, err
	}
	text, err := OCRPrompt(m, prompt)
	if err != nil {
		return nil, err
	}
	return g.Chat(ctx, m, []Message{{Role: "user", Content: text, Images: []string{image}}}, nil, opts)
}

// Transcribe sends audio to whisper.cpp /inference. It returns the raw body
// and content type (JSON or text depending on response_format).
func (g *Gateway) Transcribe(ctx context.Context, m core.Model, filename string, audio io.ReadSeeker, opts options.Values) ([]byte, string, error) {
	if err := requireCap(m, "speech-to-text", catalog.CapSTT); err != nil {
		return nil, "", err
	}
	routes, err := g.MergeOptions(m, options.ApplyTranscribe, opts)
	if err != nil {
		return nil, "", err
	}
	if err := g.requireReady(m); err != nil {
		return nil, "", err
	}
	ctx, cancel := g.withTimeout(ctx)
	defer cancel()
	resp, err := g.post(ctx, m, "/inference", routes, func(rt route) (io.ReadCloser, string, error) {
		if _, err := audio.Seek(0, io.SeekStart); err != nil {
			return nil, "", err
		}
		b := newTranscribeBody(filename, audio, rt.placed[options.PlacementForm])
		return b, b.contentType, nil
	})
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, "", apierr.New(apierr.UpstreamError, "reading transcription failed")
	}
	return b, transcriptContentType(resp.Header.Get("Content-Type")), nil
}

// transcribeBody streams a multipart transcription request.
type transcribeBody struct {
	*io.PipeReader
	contentType string
	done        chan struct{}
}

func newTranscribeBody(filename string, audio io.Reader, form options.Values) *transcribeBody {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	b := &transcribeBody{PipeReader: pr, contentType: mw.FormDataContentType(), done: make(chan struct{})}
	go func() {
		defer close(b.done)
		err := func() error {
			for k, v := range form {
				if err := mw.WriteField(k, options.FormatValue(v)); err != nil {
					return err
				}
			}
			h := make(textproto.MIMEHeader)
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, sanitizeFilename(filename)))
			h.Set("Content-Type", "application/octet-stream")
			fw, err := mw.CreatePart(h)
			if err != nil {
				return err
			}
			if _, err := io.Copy(fw, audio); err != nil {
				return err
			}
			return mw.Close()
		}()
		pw.CloseWithError(err)
	}()
	return b
}

// Close stops the writer and waits until it no longer reads the audio (which
// may be sent again to another node).
func (b *transcribeBody) Close() error {
	err := b.PipeReader.Close()
	<-b.done
	return err
}

// transcriptContentType passes on only the content types whisper.cpp
// produces for its response formats; anything else a (malicious) node sends,
// e.g. text/html, becomes text/plain.
func transcriptContentType(ct string) string {
	mt, _, err := mime.ParseMediaType(ct)
	switch {
	case ct == "":
		return "application/json"
	case err != nil:
		return "text/plain; charset=utf-8"
	case mt == "application/json":
		return "application/json"
	case mt == "text/plain", mt == "text/vtt", mt == "application/x-subrip", mt == "text/srt", mt == "application/srt":
		return mt + "; charset=utf-8"
	}
	return "text/plain; charset=utf-8"
}

func sanitizeFilename(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == '"' || r == '\\' || r == '/' || r > 126 {
			return '_'
		}
		return r
	}, s)
	if s == "" {
		s = "audio"
	}
	if len(s) > 100 {
		s = s[len(s)-100:]
	}
	return s
}

// ---------------------------------------------------------------- native handlers

// NativeModels serves GET /api/v1/models.
func (g *Gateway) NativeModels(w http.ResponseWriter, r *http.Request, p *authz.Principal) {
	ms, err := g.Core.AccessibleModels(r.Context(), p, authz.SurfaceInference)
	if err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	out := []core.ModelInfo{}
	for _, m := range ms {
		out = append(out, g.Core.ModelInfo(m))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": out})
}

func (g *Gateway) nativeResolve(w http.ResponseWriter, r *http.Request, p *authz.Principal) (core.Model, bool) {
	m, err := g.Core.ResolveModel(r.Context(), p, authz.SurfaceInference, r.PathValue("slug"))
	if err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return m, false
	}
	return m, true
}

// NativeModel serves GET /api/v1/models/{slug}.
func (g *Gateway) NativeModel(w http.ResponseWriter, r *http.Request, p *authz.Principal) {
	m, ok := g.nativeResolve(w, r, p)
	if !ok {
		return
	}
	info := g.Core.ModelInfo(m)
	b, _ := json.Marshal(info)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	out["options_schema"] = g.Core.OptionsSchema(m)
	httpx.WriteJSON(w, http.StatusOK, out)
}

// NativeSchema serves GET /api/v1/models/{slug}/schema.
func (g *Gateway) NativeSchema(w http.ResponseWriter, r *http.Request, p *authz.Principal) {
	m, ok := g.nativeResolve(w, r, p)
	if !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, g.Core.OptionsSchema(m))
}

// nativeStart resolves the model and checks the rate limit.
func (g *Gateway) nativeStart(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) (core.Model, bool) {
	m, ok := g.nativeResolve(w, r, p)
	if !ok {
		return m, false
	}
	if err := g.RateLimit(p, m, keyLimit); err != nil {
		httpx.DrainBody(r, g.Cfg.MaxInferenceBodyBytes)
		httpx.WriteError(w, r, g.Log, err)
		return m, false
	}
	return m, true
}

// NativeChatRequest is the native chat body.
type NativeChatRequest struct {
	Messages []Message         `json:"messages"`
	Tools    []json.RawMessage `json:"tools"`
	Options  options.Values    `json:"options"`
	Stream   bool              `json:"stream"`
}

// NativeChat serves POST /api/v1/models/{slug}/chat.
func (g *Gateway) NativeChat(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	m, ok := g.nativeStart(w, r, p, keyLimit)
	if !ok {
		return
	}
	var req NativeChatRequest
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, true); err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	if !req.Stream {
		res, err := g.Chat(r.Context(), m, req.Messages, req.Tools, req.Options)
		if err != nil {
			g.record(p, m, start, 0, 0, err)
			httpx.WriteError(w, r, g.Log, err)
			return
		}
		g.record(p, m, start, res.Usage.PromptTokens, res.Usage.CompletionTokens, nil)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"model": m.D.Slug, "created_at": time.Now().UTC(), "message": res.Message,
			"done_reason": res.DoneReason, "usage": res.Usage, "timings": res.Timings})
		return
	}
	body, err := g.chatBody(m, req.Messages, req.Tools, req.Options, true)
	g.nativeStream(w, r, p, m, start, "/api/chat", body, err, true)
}

func (g *Gateway) nativeStream(w http.ResponseWriter, r *http.Request, p *authz.Principal, m core.Model, start time.Time, path string, req ollamaRequest, err error, chat bool) {
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	ctx, cancel := g.withTimeout(r.Context())
	defer cancel()
	resp, err := g.postJSON(ctx, m, path, req)
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	defer resp.Body.Close()
	pt, ct, err := streamNative(ctx, w, resp.Body, m.D.Slug, chat)
	g.record(p, m, start, pt, ct, err)
}

// NativeGenerateRequest is the native generate body.
type NativeGenerateRequest struct {
	Prompt  string         `json:"prompt"`
	System  string         `json:"system"`
	Suffix  string         `json:"suffix"`
	Images  []string       `json:"images"`
	Options options.Values `json:"options"`
	Stream  bool           `json:"stream"`
}

func (g *Gateway) generateBody(m core.Model, req NativeGenerateRequest) (out ollamaRequest, err error) {
	if err := requireCap(m, "text completion", catalog.CapCompletion, catalog.CapChat); err != nil {
		return out, err
	}
	max := g.Core.Settings().MaxBinaryInputBytes
	extra := map[string]any{"prompt": req.Prompt}
	if req.System != "" {
		extra["system"] = req.System
	}
	if req.Suffix != "" {
		extra["suffix"] = req.Suffix
	}
	if len(req.Images) > 0 {
		if err := requireCap(m, "image input", catalog.CapVision); err != nil {
			return out, err
		}
		var imgs []string
		for _, img := range req.Images {
			b, err := decodeImageData(img, max)
			if err != nil {
				return out, err
			}
			imgs = append(imgs, b)
		}
		extra["images"] = imgs
	}
	routes, err := g.MergeOptions(m, options.ApplyGenerate, req.Options)
	if err != nil {
		return out, err
	}
	return newOllamaRequest(m, req.Stream, routes, extra), g.requireReady(m)
}

// NativeGenerate serves POST /api/v1/models/{slug}/generate.
func (g *Gateway) NativeGenerate(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	m, ok := g.nativeStart(w, r, p, keyLimit)
	if !ok {
		return
	}
	var req NativeGenerateRequest
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, true); err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	body, err := g.generateBody(m, req)
	if req.Stream {
		g.nativeStream(w, r, p, m, start, "/api/generate", body, err, false)
		return
	}
	var c *ollamaChunk
	if err == nil {
		c, err = g.complete(r.Context(), m, "/api/generate", body)
	}
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	g.record(p, m, start, c.PromptEvalCount, c.EvalCount, nil)
	out := map[string]any{"model": m.D.Slug, "created_at": time.Now().UTC(), "response": c.Response, "done_reason": c.DoneReason,
		"usage": c.usage(), "timings": c.timings()}
	if c.Thinking != "" {
		out["thinking"] = c.Thinking
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// NativeEmbed serves POST /api/v1/models/{slug}/embed.
func (g *Gateway) NativeEmbed(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	m, ok := g.nativeStart(w, r, p, keyLimit)
	if !ok {
		return
	}
	var req struct {
		Input   json.RawMessage `json:"input"`
		Options options.Values  `json:"options"`
	}
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, true); err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	res, err := g.embed(r.Context(), m, req.Input, req.Options)
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	g.record(p, m, start, res.PromptEvalCount, 0, nil)
	dims := 0
	if len(res.Embeddings) > 0 {
		dims = len(res.Embeddings[0])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"model": m.D.Slug, "embeddings": res.Embeddings, "dimensions": dims,
		"usage": usageView{PromptTokens: res.PromptEvalCount, TotalTokens: res.PromptEvalCount}})
}

// imageTypes are accepted OCR upload types.
var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

// NativeOCR serves POST /api/v1/models/{slug}/ocr (multipart or JSON).
func (g *Gateway) NativeOCR(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	m, ok := g.nativeStart(w, r, p, keyLimit)
	if !ok {
		return
	}
	image, prompt, opts, err := g.readOCRInput(w, r)
	if err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	res, err := g.OCR(r.Context(), m, image, prompt, opts)
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	g.record(p, m, start, res.Usage.PromptTokens, res.Usage.CompletionTokens, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"model": m.D.Slug, "text": res.Text, "usage": res.Usage, "timings": res.Timings})
}

func (g *Gateway) readOCRInput(w http.ResponseWriter, r *http.Request) (image, prompt string, opts options.Values, err error) {
	max := g.Core.Settings().MaxBinaryInputBytes
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt == "multipart/form-data" {
		r.Body = http.MaxBytesReader(w, r.Body, max+1<<20)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return "", "", nil, multipartErr(err)
		}
		defer r.MultipartForm.RemoveAll()
		f, hdr, err := r.FormFile("file")
		if err != nil {
			return "", "", nil, apierr.New(apierr.Validation, "multipart field file is required")
		}
		defer f.Close()
		if hdr.Size > max {
			return "", "", nil, apierr.New(apierr.PayloadTooLarge, "image exceeds %d bytes", max)
		}
		data, err := io.ReadAll(io.LimitReader(f, max+1))
		if err != nil {
			return "", "", nil, err
		}
		ct := http.DetectContentType(data)
		if ct == "application/pdf" {
			return "", "", nil, apierr.New(apierr.UnsupportedMediaType, "PDF input is not supported; render pages to images first")
		}
		if !imageTypes[ct] {
			return "", "", nil, apierr.New(apierr.UnsupportedMediaType, "unsupported image type %s (png, jpeg, webp, gif)", ct)
		}
		if o := r.FormValue("options"); o != "" {
			if err := json.Unmarshal([]byte(o), &opts); err != nil {
				return "", "", nil, apierr.New(apierr.Validation, "options must be a JSON object")
			}
		}
		return encodeB64(data), r.FormValue("prompt"), opts, nil
	}
	var req struct {
		Image   string         `json:"image"`
		Prompt  string         `json:"prompt"`
		Options options.Values `json:"options"`
	}
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, true); err != nil {
		return "", "", nil, err
	}
	if req.Image == "" {
		return "", "", nil, apierr.New(apierr.Validation, "image is required")
	}
	img, err := decodeImageData(req.Image, max)
	if err != nil {
		return "", "", nil, err
	}
	return img, req.Prompt, req.Options, nil
}

func multipartErr(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return apierr.New(apierr.PayloadTooLarge, "upload exceeds %d bytes", mbe.Limit)
	}
	return apierr.New(apierr.Validation, "invalid multipart body")
}

// formOptions reads whisper options from multipart fields (except reserved
// fields) plus an optional JSON "options" field.
func formOptions(driver string, form map[string][]string, reserved ...string) (options.Values, error) {
	strs := map[string]string{}
	var jsonOpts options.Values
	for k, vs := range form {
		if len(vs) == 0 {
			continue
		}
		skip := false
		for _, r := range reserved {
			if k == r {
				skip = true
			}
		}
		if skip {
			continue
		}
		if k == "options" {
			if err := json.Unmarshal([]byte(vs[0]), &jsonOpts); err != nil {
				return nil, apierr.New(apierr.Validation, "options must be a JSON object")
			}
			continue
		}
		strs[k] = vs[0]
	}
	v, err := options.ParseStrings(driver, strs)
	if err != nil {
		return nil, core.OptionError("request", err)
	}
	if v == nil {
		v = options.Values{}
	}
	for k, x := range jsonOpts {
		v[k] = x
	}
	return v, nil
}

// NativeTranscribe serves POST /api/v1/models/{slug}/transcribe.
func (g *Gateway) NativeTranscribe(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	m, ok := g.nativeStart(w, r, p, keyLimit)
	if !ok {
		return
	}
	g.transcribeHTTP(w, r, p, m, false, false, httpx.WriteError)
}

type errFn func(http.ResponseWriter, *http.Request, *slog.Logger, error)

// transcribeHTTP handles the multipart transcription request of both APIs.
func (g *Gateway) transcribeHTTP(w http.ResponseWriter, r *http.Request, p *authz.Principal, m core.Model, openAI, translate bool,
	writeErr errFn) {
	start := time.Now()
	r.Body = http.MaxBytesReader(w, r.Body, g.Cfg.MaxUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeErr(w, r, g.Log, multipartErr(err))
		return
	}
	defer r.MultipartForm.RemoveAll()
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, r, g.Log, apierr.New(apierr.Validation, "multipart field file is required"))
		return
	}
	defer f.Close()
	reserved := []string{"model", "stream", "timestamp_granularities[]", "timestamp_granularities"}
	if openAI && r.FormValue("stream") == "true" {
		writeErr(w, r, g.Log, apierr.New(apierr.Validation, "streaming transcription is not supported"))
		return
	}
	opts, err := formOptions(m.D.Driver, r.MultipartForm.Value, reserved...)
	if err != nil {
		writeErr(w, r, g.Log, err)
		return
	}
	if translate {
		opts["translate"] = true
	}
	body, ct, err := g.Transcribe(r.Context(), m, hdr.Filename, f, opts)
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		writeErr(w, r, g.Log, err)
		return
	}
	g.record(p, m, start, 0, 0, nil)
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func encodeB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// OpenAITranscriptions serves POST /v1/audio/transcriptions (translate=false)
// and /v1/audio/translations (translate=true).
func (g *Gateway) OpenAITranscriptions(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int, translate bool) {
	r.Body = http.MaxBytesReader(w, r.Body, g.Cfg.MaxUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, multipartErr(err))
		return
	}
	m, err := g.resolveForInference(r.Context(), p, r.FormValue("model"), keyLimit)
	if err != nil {
		r.MultipartForm.RemoveAll()
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	g.transcribeHTTP(w, r, p, m, true, translate, httpx.WriteOpenAIError)
}
