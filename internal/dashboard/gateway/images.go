package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	"github.com/finn-freitag/modelbox/internal/imgproc"
)

// MaxImageInputs is the most pictures an edit takes.
const MaxImageInputs = 4

const (
	maxPromptBytes = 32 << 10
	// maxImageResult bounds the answer of a node.
	maxImageResult = 256 << 20
	defaultSide    = 1024
)

// imageWork limits how many requests decode or encode pictures at once: an
// image takes up to 64 MB of memory.
var imageWork = make(chan struct{}, 2)

// ImageInput is a request to generate or edit images.
type ImageInput struct {
	Op     string // imageapi.OpGenerate or OpEdit
	Prompt string
	// Images of an edit: the one to change, then references.
	Images [][]byte
	// Mask marks what to redraw in the first image: white areas, or with
	// MaskAlpha transparent ones.
	Mask      []byte
	MaskAlpha bool
	// KeepUnmasked copies everything outside the mask from the original, at
	// its full resolution.
	KeepUnmasked bool
	Options      options.Values
}

// ImageOutput is the result.
type ImageOutput struct {
	Images        [][]byte
	Format        string // png, jpeg or webp
	Width, Height int
	Seed          int64
	Elapsed       time.Duration
}

// imageRun is a validated request, ready to be sent.
type imageRun struct {
	g       *Gateway
	m       core.Model
	edit    bool
	routes  []route
	req     imageapi.Request
	out     ImageOutput
	quality int
	// For KeepUnmasked; still encoded, as a job may wait for long and decoded
	// pictures are big.
	original, mask []byte
	maskAlpha      bool
}

// Images generates or edits images. progress may be nil.
func (g *Gateway) Images(ctx context.Context, m core.Model, in ImageInput, progress func(imageapi.Event)) (*ImageOutput, error) {
	run, err := g.prepareImages(ctx, m, in)
	if err != nil {
		return nil, err
	}
	return run.do(ctx, progress)
}

func badImage(what string, err error) error {
	return apierr.New(apierr.Validation, "%s: %v", what, err)
}

// prepareImages validates a request and prepares its pictures.
func (g *Gateway) prepareImages(ctx context.Context, m core.Model, in ImageInput) (*imageRun, error) {
	kind := options.ApplyImageGen
	var err error
	if in.Op == imageapi.OpEdit {
		kind = options.ApplyImageEdit
		err = requireCap(m, "image editing", catalog.CapImageEdit)
	} else {
		err = requireCap(m, "image generation", catalog.CapImageGen)
	}
	if err != nil {
		return nil, err
	}
	if in.Prompt = strings.TrimSpace(in.Prompt); in.Prompt == "" {
		return nil, apierr.New(apierr.Validation, "prompt is required")
	}
	if len(in.Prompt) > maxPromptBytes {
		return nil, apierr.New(apierr.Validation, "prompt longer than %d bytes", maxPromptBytes)
	}
	r := &imageRun{g: g, m: m, edit: in.Op == imageapi.OpEdit, req: imageapi.Request{Op: in.Op, Prompt: in.Prompt}}
	if r.routes, err = g.MergeOptions(m, kind, in.Options); err != nil {
		return nil, err
	}
	opts := r.routes[0].placed[options.PlacementImage]
	r.out.Format = "png"
	if s, ok := opts["output_format"].(string); ok {
		r.out.Format = s
	}
	r.quality = 90
	if q, ok := opts["output_compression"].(int64); ok {
		r.quality = int(q)
	}
	r.out.Seed = -1
	if s, ok := opts["seed"].(int64); ok {
		r.out.Seed = s
	}
	if r.out.Seed < 0 {
		r.out.Seed = rand.Int64N(1 << 31)
	}

	if !r.edit {
		w, h := defaultSide, defaultSide
		if v, ok := opts["width"].(int64); ok {
			w = int(v)
		}
		if v, ok := opts["height"].(int64); ok {
			h = int(v)
		}
		if r.out.Width, r.out.Height, err = explicitSize(w, h, opts); err != nil {
			return nil, err
		}
		return r, g.requireReady(m)
	}
	if err := g.requireReady(m); err != nil {
		return nil, err // before working on the pictures
	}
	if err := r.prepareEdit(ctx, in, opts); err != nil {
		return nil, err
	}
	return r, nil
}

func maxPixels(opts options.Values) float64 {
	mp, ok := opts["max_megapixels"].(float64)
	if !ok {
		mp = 4
	}
	return mp * (1 << 20)
}

// explicitSize rounds a requested size and checks it against the limit.
func explicitSize(w, h int, opts options.Values) (int, int, error) {
	limit := maxPixels(opts)
	if float64(w)*float64(h) > limit {
		return 0, 0, (&apierr.Error{Code: apierr.InvalidOption, Message: "image size " + sizeString(w, h) + " exceeds the limit of this model (" +
			options.FormatValue(limit/(1<<20)) + " megapixels)"}).WithDetails(map[string]any{"option": "width"})
	}
	w, h = imgproc.Fit(w, h, limit, 0, 0)
	return w, h, nil
}

func sizeString(w, h int) string {
	return options.FormatValue(int64(w)) + "x" + options.FormatValue(int64(h))
}

// prepareEdit decides on the size of the result and brings the pictures into
// the form the nodes expect.
func (r *imageRun) prepareEdit(ctx context.Context, in ImageInput, opts options.Values) error {
	switch {
	case len(in.Images) == 0:
		return apierr.New(apierr.Validation, "an image is required")
	case len(in.Images) > MaxImageInputs:
		return apierr.New(apierr.Validation, "at most %d images are allowed", MaxImageInputs)
	case in.KeepUnmasked && in.Mask == nil:
		return apierr.New(apierr.Validation, "keep_unmasked requires a mask")
	case in.KeepUnmasked && r.out.Format == "webp":
		return apierr.New(apierr.Validation, "keep_unmasked supports the output formats png and jpeg")
	}
	limit := r.g.Core.Settings().MaxBinaryInputBytes
	for _, b := range append(in.Images[:len(in.Images):len(in.Images)], in.Mask) {
		if int64(len(b)) > limit {
			return apierr.New(apierr.PayloadTooLarge, "image exceeds %d bytes", limit)
		}
	}
	format, iw, ih, err := imgproc.Size(in.Images[0])
	if err != nil {
		return badImage("image", err)
	}
	for _, b := range in.Images[1:] {
		if _, _, _, err := imgproc.Size(b); err != nil {
			return badImage("reference image", err)
		}
	}

	// The size follows the picture unless the caller asks for another one;
	// template defaults are meant for generating.
	w, hasW := opts["width"].(int64)
	h, hasH := opts["height"].(int64)
	_, askW := in.Options["width"]
	_, askH := in.Options["height"]
	switch {
	case askW && askH && hasW && hasH:
	case askW && hasW:
		h = max(w*int64(ih)/int64(iw), 1)
	case askH && hasH:
		w = max(h*int64(iw)/int64(ih), 1)
	default:
		w, h = 0, 0
	}
	if w > 0 {
		if r.out.Width, r.out.Height, err = explicitSize(int(w), int(h), opts); err != nil {
			return err
		}
	} else {
		bound := options.IntersectLimits(r.m.D.Template.Limits, r.m.D.Limits)
		side := func(name string) int {
			if b := bound[name]; b.Max != nil {
				return int(*b.Max)
			}
			return 0
		}
		r.out.Width, r.out.Height = imgproc.Fit(iw, ih, maxPixels(opts), side("width"), side("height"))
	}

	select {
	case imageWork <- struct{}{}:
		defer func() { <-imageWork }()
	case <-ctx.Done():
		return ctxErr(ctx)
	}
	first := in.Images[0]
	if iw != r.out.Width || ih != r.out.Height || format == "webp" {
		img, err := imgproc.Decode(first)
		if err != nil {
			return badImage("image", err)
		}
		if first, err = imgproc.Encode(imgproc.Resize(img, r.out.Width, r.out.Height), "png", 0); err != nil {
			return err
		}
	}
	r.req.Images = []string{base64.StdEncoding.EncodeToString(first)}
	for _, b := range in.Images[1:] {
		r.req.Images = append(r.req.Images, base64.StdEncoding.EncodeToString(b))
	}
	if in.Mask != nil {
		mask, err := imgproc.Mask(in.Mask, in.MaskAlpha, iw, ih)
		if err != nil {
			return apierr.New(apierr.Validation, "%v", err)
		}
		if in.KeepUnmasked {
			r.original, r.mask, r.maskAlpha = in.Images[0], in.Mask, in.MaskAlpha
		}
		b, err := imgproc.Encode(imgproc.ResizeMask(mask, r.out.Width, r.out.Height), "png", 0)
		if err != nil {
			return err
		}
		r.req.Mask = base64.StdEncoding.EncodeToString(b)
	}
	return nil
}

// inputSize is the memory the pictures of the request take.
func (r *imageRun) inputSize() int {
	n := len(r.req.Mask) + len(r.original) + len(r.mask)
	for _, s := range r.req.Images {
		n += len(s)
	}
	return n
}

// body builds the request for a route.
func (r *imageRun) body(rt route) (io.ReadCloser, string, error) {
	req := r.req
	vals := rt.placed[options.PlacementImage]
	b, err := json.Marshal(vals)
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(b, &req.Options); err != nil { // the names are the same
		return nil, "", err
	}
	w, h, seed := int64(r.out.Width), int64(r.out.Height), r.out.Seed
	req.Options.Width, req.Options.Height, req.Options.Seed = &w, &h, &seed
	if r.original != nil { // encoded after compositing
		png := "png"
		req.Options.OutputFormat, req.Options.OutputCompression = &png, nil
	}
	if b, err = json.Marshal(req); err != nil {
		return nil, "", err
	}
	return io.NopCloser(bytes.NewReader(b)), "application/json", nil
}

// do sends the job to a node and follows it until it is finished.
func (r *imageRun) do(ctx context.Context, progress func(imageapi.Event)) (*ImageOutput, error) {
	start := time.Now()
	resp, err := r.g.post(ctx, r.m, imageapi.Path, r.routes, r.body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxImageResult))
	var ev imageapi.Event
	for {
		ev = imageapi.Event{}
		if err := dec.Decode(&ev); err != nil {
			if cerr := ctxErr(ctx); cerr != nil {
				return nil, cerr
			}
			return nil, apierr.New(apierr.UpstreamError, "the node stopped answering while it was working on the image")
		}
		switch ev.Status {
		case imageapi.StatusDone:
		case imageapi.StatusFailed:
			return nil, apierr.New(apierr.UpstreamError, "%s", store.TruncateUTF8(strings.TrimSpace(ev.Error), 500))
		default:
			if progress != nil {
				progress(ev)
			}
			continue
		}
		break
	}
	for _, s := range ev.Images {
		b, err := base64.StdEncoding.DecodeString(s)
		if err == nil {
			b, err = r.finish(ctx, b)
		}
		if err != nil {
			if cerr := ctxErr(ctx); cerr != nil {
				return nil, cerr
			}
			r.g.Log.Warn("unusable image from node", "deployment", r.m.D.ID, "err", err)
			return nil, apierr.New(apierr.UpstreamError, "the node returned an unusable image")
		}
		r.out.Images = append(r.out.Images, b)
	}
	if len(r.out.Images) == 0 {
		return nil, apierr.New(apierr.UpstreamError, "the node returned no image")
	}
	r.out.Elapsed = time.Since(start)
	return &r.out, nil
}

// finish checks a result of a node, puts it into the original if wanted and
// marks it as made by AI.
func (r *imageRun) finish(ctx context.Context, b []byte) ([]byte, error) {
	// Nodes are not trusted to send what they say.
	format, w, h, err := imgproc.Size(b)
	if err != nil {
		return nil, err
	}
	if r.original == nil {
		if format != r.out.Format {
			return nil, errors.New("got " + format + " instead of " + r.out.Format)
		}
		r.out.Width, r.out.Height = w, h
		return imgproc.MarkAI(b, r.edit), nil
	}
	select {
	case imageWork <- struct{}{}:
		defer func() { <-imageWork }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	edited, err := imgproc.Decode(b)
	if err != nil {
		return nil, err
	}
	original, err := imgproc.Decode(r.original)
	if err != nil {
		return nil, err
	}
	mask, err := imgproc.Mask(r.mask, r.maskAlpha, original.Rect.Dx(), original.Rect.Dy())
	if err != nil {
		return nil, err
	}
	img := imgproc.KeepUnmasked(original, edited, mask)
	r.out.Width, r.out.Height = img.Rect.Dx(), img.Rect.Dy()
	if b, err = imgproc.Encode(img, r.out.Format, r.quality); err != nil {
		return nil, err
	}
	return imgproc.MarkAI(b, r.edit), nil
}

// ImageBytes decodes a base64 image or data URL of a JSON request.
func ImageBytes(s string, max int64) ([]byte, error) {
	b64, err := decodeImageData(s, max)
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(b64)
}

// formImages reads the files of multipart fields.
func formImages(r *http.Request, max int64, fields ...string) ([][]byte, error) {
	var out [][]byte
	for _, name := range fields {
		for _, hdr := range r.MultipartForm.File[name] {
			if len(out) >= MaxImageInputs {
				return nil, apierr.New(apierr.Validation, "at most %d images are allowed", MaxImageInputs)
			}
			if hdr.Size > max {
				return nil, apierr.New(apierr.PayloadTooLarge, "image exceeds %d bytes", max)
			}
			f, err := hdr.Open()
			if err != nil {
				return nil, err
			}
			b, err := io.ReadAll(f)
			f.Close()
			if err != nil {
				return nil, err
			}
			out = append(out, b)
		}
	}
	return out, nil
}
