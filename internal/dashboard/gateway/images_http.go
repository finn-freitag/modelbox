package gateway

import (
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/httpx"
	"github.com/finn-freitag/modelbox/internal/imageapi"
)

// ---------------------------------------------------------------- native API

// imageResult is the native representation of an ImageOutput.
type imageResult struct {
	Images  []imageView `json:"images"`
	Width   int         `json:"width"`
	Height  int         `json:"height"`
	Seed    *int64      `json:"seed,omitempty"`
	Timings struct {
		TotalMS int64 `json:"total_ms"`
	} `json:"timings"`
}

type imageView struct {
	B64JSON   []byte `json:"b64_json"` // encoding/json writes base64
	MediaType string `json:"media_type"`
}

func newImageResult(o *ImageOutput) imageResult {
	res := imageResult{Width: o.Width, Height: o.Height}
	if o.Seed >= 0 {
		res.Seed = &o.Seed
	}
	res.Timings.TotalMS = o.Elapsed.Milliseconds()
	for _, b := range o.Images {
		res.Images = append(res.Images, imageView{B64JSON: b, MediaType: "image/" + o.Format})
	}
	return res
}

// NativeImageGenerate serves POST /api/v1/models/{slug}/images/generate.
func (g *Gateway) NativeImageGenerate(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	m, ok := g.nativeStart(w, r, p, keyLimit)
	if !ok {
		return
	}
	var req struct {
		Prompt  string         `json:"prompt"`
		Options options.Values `json:"options"`
	}
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, true); err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	g.nativeImages(w, r, p, m, start, ImageInput{Op: imageapi.OpGenerate, Prompt: req.Prompt, Options: req.Options})
}

// NativeImageEdit serves POST /api/v1/models/{slug}/images/edit (multipart or
// JSON).
func (g *Gateway) NativeImageEdit(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	m, ok := g.nativeStart(w, r, p, keyLimit)
	if !ok {
		return
	}
	in, err := g.readNativeEdit(w, r)
	if err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	g.nativeImages(w, r, p, m, start, in)
}

// NativeImageTool serves the operations that change one picture (multipart or
// JSON): POST /api/v1/models/{slug}/images/{upscale,cutout,layers}.
func (g *Gateway) NativeImageTool(op string) func(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	return func(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
		start := time.Now()
		m, ok := g.nativeStart(w, r, p, keyLimit)
		if !ok {
			return
		}
		in, err := g.readNativeTool(w, r)
		if err != nil {
			httpx.WriteError(w, r, g.Log, err)
			return
		}
		in.Op = op
		g.nativeImages(w, r, p, m, start, in)
	}
}

func (g *Gateway) readNativeTool(w http.ResponseWriter, r *http.Request) (in ImageInput, err error) {
	max := g.Core.Settings().MaxBinaryInputBytes
	if isMultipart(r) {
		r.Body = http.MaxBytesReader(w, r.Body, g.Cfg.MaxUploadBytes)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return in, multipartErr(err)
		}
		defer r.MultipartForm.RemoveAll()
		if in.Images, err = formImages(r, max, "image"); err != nil {
			return in, err
		}
		in.Prompt = r.FormValue("prompt")
		if o := r.FormValue("options"); o != "" {
			if err := json.Unmarshal([]byte(o), &in.Options); err != nil {
				return in, apierr.New(apierr.Validation, "options must be a JSON object")
			}
		}
		return in, nil
	}
	var req struct {
		Image   string         `json:"image"`
		Prompt  string         `json:"prompt"`
		Options options.Values `json:"options"`
	}
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, true); err != nil {
		return in, err
	}
	if req.Image != "" {
		b, err := ImageBytes(req.Image, max)
		if err != nil {
			return in, err
		}
		in.Images = [][]byte{b}
	}
	in.Prompt, in.Options = req.Prompt, req.Options
	return in, nil
}

func isMultipart(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == "multipart/form-data"
}

func (g *Gateway) readNativeEdit(w http.ResponseWriter, r *http.Request) (in ImageInput, err error) {
	in.Op = imageapi.OpEdit
	max := g.Core.Settings().MaxBinaryInputBytes
	if isMultipart(r) {
		r.Body = http.MaxBytesReader(w, r.Body, g.Cfg.MaxUploadBytes)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return in, multipartErr(err)
		}
		defer r.MultipartForm.RemoveAll()
		if in.Images, err = formImages(r, max, "image", "image[]"); err != nil {
			return in, err
		}
		masks, err := formImages(r, max, "mask")
		if err != nil {
			return in, err
		}
		if len(masks) > 0 {
			in.Mask = masks[0]
		}
		in.Prompt = r.FormValue("prompt")
		if v := r.FormValue("keep_unmasked"); v != "" {
			if in.KeepUnmasked, err = strconv.ParseBool(v); err != nil {
				return in, apierr.New(apierr.Validation, "keep_unmasked must be true or false")
			}
		}
		if o := r.FormValue("options"); o != "" {
			if err := json.Unmarshal([]byte(o), &in.Options); err != nil {
				return in, apierr.New(apierr.Validation, "options must be a JSON object")
			}
		}
		return in, nil
	}
	var req struct {
		Prompt       string         `json:"prompt"`
		Images       stringList     `json:"images"`
		Mask         string         `json:"mask"`
		KeepUnmasked bool           `json:"keep_unmasked"`
		Options      options.Values `json:"options"`
	}
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, true); err != nil {
		return in, err
	}
	for _, s := range req.Images {
		b, err := ImageBytes(s, max)
		if err != nil {
			return in, err
		}
		in.Images = append(in.Images, b)
	}
	if req.Mask != "" {
		if in.Mask, err = ImageBytes(req.Mask, max); err != nil {
			return in, err
		}
	}
	in.Prompt, in.KeepUnmasked, in.Options = req.Prompt, req.KeepUnmasked, req.Options
	return in, nil
}

// nativeImages runs a request, in the background if the client prefers that.
func (g *Gateway) nativeImages(w http.ResponseWriter, r *http.Request, p *authz.Principal, m core.Model, start time.Time, in ImageInput) {
	ctx, cancel := g.withTimeout(r.Context())
	defer cancel()
	run, err := g.prepareImages(ctx, m, in)
	if err == nil && wantsAsync(r) {
		g.startImageJob(w, r, p, m, run, start)
		return
	}
	var out *ImageOutput
	if err == nil {
		out, err = run.do(ctx, nil)
	}
	g.record(p, m, start, 0, 0, err)
	if err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		Model     string    `json:"model"`
		CreatedAt time.Time `json:"created_at"`
		imageResult
	}{m.D.Slug, time.Now().UTC(), newImageResult(out)})
}

// ---------------------------------------------------------------- OpenAI API

// openAIImageParams are the parameters both OpenAI image endpoints share.
// quality, style, moderation, user and input_fidelity have no counterpart and
// are ignored like other unknown fields.
type openAIImageParams struct {
	Model             string         `json:"model"`
	Prompt            string         `json:"prompt"`
	N                 *int64         `json:"n"`
	Size              string         `json:"size"`
	ResponseFormat    string         `json:"response_format"`
	OutputFormat      string         `json:"output_format"`
	OutputCompression *int64         `json:"output_compression"`
	Background        string         `json:"background"`
	Stream            bool           `json:"stream"`
	Seed              *int64         `json:"seed"`
	NegativePrompt    string         `json:"negative_prompt"`
	Options           options.Values `json:"options"`
}

// requestOptions translates the parameters to options.
func (q *openAIImageParams) requestOptions() (options.Values, error) {
	switch {
	case q.Stream:
		return nil, apierr.New(apierr.Validation, "streaming images is not supported; use the native API's background jobs to follow the progress")
	case q.ResponseFormat != "" && q.ResponseFormat != "b64_json":
		return nil, apierr.New(apierr.Validation, "response_format %q is not supported; images are returned as b64_json", q.ResponseFormat)
	case q.Background == "transparent":
		return nil, apierr.New(apierr.Validation, "transparent backgrounds are not supported")
	}
	opts := options.Values{}
	if q.Size != "" && q.Size != "auto" {
		ws, hs, _ := strings.Cut(q.Size, "x")
		w, err1 := strconv.Atoi(ws)
		h, err2 := strconv.Atoi(hs)
		if err1 != nil || err2 != nil {
			return nil, apierr.New(apierr.Validation, "size must be \"auto\" or <width>x<height>, e.g. 1024x1024")
		}
		opts["width"], opts["height"] = w, h
	}
	if q.N != nil {
		opts["n"] = *q.N
	}
	if q.OutputFormat != "" {
		opts["output_format"] = q.OutputFormat
	}
	if q.OutputCompression != nil {
		opts["output_compression"] = *q.OutputCompression
	}
	if q.Seed != nil {
		opts["seed"] = *q.Seed
	}
	if q.NegativePrompt != "" {
		opts["negative_prompt"] = q.NegativePrompt
	}
	for k, v := range q.Options {
		opts[k] = v
	}
	return opts, nil
}

// OpenAIImageGenerations serves POST /v1/images/generations.
func (g *Gateway) OpenAIImageGenerations(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	var req openAIImageParams
	if err := httpx.DecodeJSON(w, r, g.Cfg.MaxInferenceBodyBytes, &req, false); err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	g.openAIImages(w, r, p, keyLimit, start, &req, ImageInput{Op: imageapi.OpGenerate})
}

// OpenAIImageEdits serves POST /v1/images/edits (multipart). The transparent
// parts of the mask are redrawn.
func (g *Gateway) OpenAIImageEdits(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int) {
	start := time.Now()
	req, in, err := g.readOpenAIEdit(w, r)
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	g.openAIImages(w, r, p, keyLimit, start, req, in)
}

func (g *Gateway) readOpenAIEdit(w http.ResponseWriter, r *http.Request) (*openAIImageParams, ImageInput, error) {
	in := ImageInput{Op: imageapi.OpEdit, MaskAlpha: true}
	if !isMultipart(r) {
		return nil, in, apierr.New(apierr.UnsupportedMediaType, "send the images as multipart/form-data")
	}
	r.Body = http.MaxBytesReader(w, r.Body, g.Cfg.MaxUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		return nil, in, multipartErr(err)
	}
	defer r.MultipartForm.RemoveAll()
	max := g.Core.Settings().MaxBinaryInputBytes
	var err error
	if in.Images, err = formImages(r, max, "image", "image[]"); err != nil {
		return nil, in, err
	}
	masks, err := formImages(r, max, "mask")
	if err != nil {
		return nil, in, err
	}
	if len(masks) > 0 {
		in.Mask = masks[0]
	}
	q := &openAIImageParams{Model: r.FormValue("model"), Prompt: r.FormValue("prompt"), Size: r.FormValue("size"),
		ResponseFormat: r.FormValue("response_format"), OutputFormat: r.FormValue("output_format"), Background: r.FormValue("background"),
		NegativePrompt: r.FormValue("negative_prompt"), Stream: r.FormValue("stream") == "true"}
	for name, dst := range map[string]**int64{"n": &q.N, "output_compression": &q.OutputCompression, "seed": &q.Seed} {
		if s := r.FormValue(name); s != "" {
			v, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, in, apierr.New(apierr.Validation, "%s must be an integer", name)
			}
			*dst = &v
		}
	}
	if o := r.FormValue("options"); o != "" {
		if err := json.Unmarshal([]byte(o), &q.Options); err != nil {
			return nil, in, apierr.New(apierr.Validation, "options must be a JSON object")
		}
	}
	return q, in, nil
}

func (g *Gateway) openAIImages(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int, start time.Time, q *openAIImageParams, in ImageInput) {
	m, err := g.resolveForInference(r.Context(), p, q.Model, keyLimit)
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	var out *ImageOutput
	if in.Options, err = q.requestOptions(); err == nil {
		in.Prompt = q.Prompt
		ctx, cancel := g.withTimeout(r.Context())
		defer cancel()
		out, err = g.Images(ctx, m, in, nil)
	}
	g.record(p, m, start, 0, 0, err)
	if err != nil {
		httpx.WriteOpenAIError(w, r, g.Log, err)
		return
	}
	type datum struct {
		B64JSON []byte `json:"b64_json"`
	}
	data := make([]datum, len(out.Images))
	for i, b := range out.Images {
		data[i].B64JSON = b
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"created": time.Now().Unix(), "data": data, "output_format": out.Format,
		"size": sizeString(out.Width, out.Height), "background": "opaque", "seed": out.Seed})
}
