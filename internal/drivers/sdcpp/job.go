package sdcpp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/filestore"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

const (
	// lostAfter is how long sd-server may fail to answer during a job.
	lostAfter = 45 * time.Second
	// repeatEvent: an unchanged progress event is sent again after this time,
	// so connections are not considered idle.
	repeatEvent = 10 * time.Second
)

// imgGen is the part of sd-server's native image request modelbox uses.
type imgGen struct {
	Prompt         string   `json:"prompt"`
	NegativePrompt *string  `json:"negative_prompt,omitempty"`
	Width          *int64   `json:"width,omitempty"`
	Height         *int64   `json:"height,omitempty"`
	BatchCount     *int64   `json:"batch_count,omitempty"`
	Seed           *int64   `json:"seed,omitempty"`
	Strength       *float64 `json:"strength,omitempty"`
	InitImage      string   `json:"init_image,omitempty"`
	RefImages      []string `json:"ref_images,omitempty"`
	MaskImage      string   `json:"mask_image,omitempty"`
	Layers         *int64   `json:"qwen_image_layers,omitempty"`
	SampleParams   sample   `json:"sample_params"`
	Tiling         *tiling  `json:"vae_tiling_params,omitempty"`
	OutputFormat   *string  `json:"output_format,omitempty"`
	Compression    *int64   `json:"output_compression,omitempty"`
	// EmbedMetadata would write the prompt and file paths into the image.
	EmbedMetadata bool     `json:"embed_image_metadata"`
	Model         modelSel `json:"model"`
}

type sample struct {
	Scheduler *string  `json:"scheduler,omitempty"`
	Method    *string  `json:"sample_method,omitempty"`
	Steps     *int64   `json:"sample_steps,omitempty"`
	FlowShift *float64 `json:"flow_shift,omitempty"`
	Guidance  guidance `json:"guidance"`
}

type guidance struct {
	TxtCFG    *float64 `json:"txt_cfg,omitempty"`
	Distilled *float64 `json:"distilled_guidance,omitempty"`
}

type tiling struct {
	Enabled bool `json:"enabled"`
}

type modelSel struct {
	Recipe string            `json:"recipe"`
	Models map[string]string `json:"models"`
}

// job is the state sd-server reports.
type job struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Progress struct {
		Stage     string `json:"stage"`
		Pass      int64  `json:"pass"`
		Completed *int64 `json:"completed"`
		Total     *int64 `json:"total"`
		ElapsedMS int64  `json:"elapsed_ms"`
	} `json:"progress"`
	Result *struct {
		OutputFormat string `json:"output_format"`
		Images       []struct {
			B64 string `json:"b64_json"`
		} `json:"images"`
		// Media are the results of a script.
		Media []struct {
			MimeType string `json:"mime_type"`
			B64      string `json:"b64_json"`
		} `json:"media"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (j *job) event() imageapi.Event {
	ev := imageapi.Event{Status: imageapi.StatusRunning, Progress: imageapi.Progress{Stage: j.Progress.Stage, Image: j.Progress.Pass,
		ElapsedMS: j.Progress.ElapsedMS}}
	if j.Status == "queued" {
		ev.Status = imageapi.StatusQueued
	}
	if c, t := j.Progress.Completed, j.Progress.Total; c != nil && t != nil {
		ev.Completed, ev.Total = *c, *t
	}
	return ev
}

// images returns the results and their format.
func (j *job) images() (out []string, format string) {
	if j.Result == nil {
		return nil, ""
	}
	format = j.Result.OutputFormat
	for _, im := range j.Result.Images {
		out = append(out, im.B64)
	}
	for _, m := range j.Result.Media {
		if m.B64 != "" { // empty if larger than sd-server hands over
			out, format = append(out, m.B64), strings.TrimPrefix(m.MimeType, "image/")
		}
	}
	return out, format
}

// run is a request translated for sd-server.
type run struct {
	path string
	body any
	// skip is the number of leading images of the result that are not wanted.
	skip int
}

// prepare translates a request for dep.
func (d *Driver) prepare(ctx context.Context, dep *drivers.Deployment, r *imageapi.Request) (*run, error) {
	set, err := fileSet(dep)
	if err != nil {
		return nil, err
	}
	_, script := scripts[set.GetRecipe()]
	if script != (r.Op == imageapi.OpUpscale) || (r.Op == imageapi.OpLayers) != (set.GetRecipe() == catalog.RecipeLayers) {
		return nil, fmt.Errorf("this model cannot do %q", r.Op)
	}
	if script {
		s, err := d.script(set, r)
		if err != nil {
			return nil, err
		}
		return &run{path: "/sdcpp/v1/dgl/jobs", body: s}, nil
	}
	g, err := d.build(ctx, set, r)
	if err != nil {
		return nil, err
	}
	out := &run{path: "/sdcpp/v1/img_gen", body: g}
	if r.Op == imageapi.OpLayers {
		out.skip = 1 // the whole picture
	}
	return out, nil
}

// build translates everything but upscaling.
func (d *Driver) build(ctx context.Context, set *modelboxv1.FileSet, r *imageapi.Request) (*imgGen, error) {
	if r.Prompt == "" && r.Op != imageapi.OpLayers {
		return nil, errors.New("prompt is required")
	}
	o := r.Options
	g := &imgGen{Prompt: r.Prompt, NegativePrompt: o.NegativePrompt, Width: o.Width, Height: o.Height, BatchCount: o.N, Seed: o.Seed,
		SampleParams: sample{Scheduler: o.Scheduler, Method: o.Sampler, Steps: o.Steps, FlowShift: o.FlowShift,
			Guidance: guidance{TxtCFG: o.CFGScale, Distilled: o.DistilledGuidance}},
		OutputFormat: o.OutputFormat, Compression: o.OutputCompression,
		Model: modelSel{Recipe: set.GetRecipe(), Models: map[string]string{}}}
	for _, f := range set.GetFiles() {
		g.Model.Models[f.GetRole()] = drivers.SDCPPFile(f)
	}
	if o.VAETiling != nil && *o.VAETiling {
		g.Tiling = &tiling{Enabled: true}
	}
	switch r.Op {
	case imageapi.OpGenerate:
		if len(r.Images) > 0 || r.Mask != "" {
			return nil, errors.New("generate takes no images")
		}
	case imageapi.OpEdit:
		if len(r.Images) == 0 {
			return nil, errors.New("an image is required")
		}
		rc, ok, err := d.recipe(ctx, set.GetRecipe())
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, filestore.Permanent("sdcpp: unknown recipe %q", set.GetRecipe())
		}
		if rc.refImages {
			g.RefImages = r.Images
		} else if len(r.Images) > 1 {
			return nil, errors.New("this model takes only one image")
		}
		if r.Mask != "" || !rc.refImages {
			// With a mask the model starts from the image itself, so that
			// everything outside the mask stays as it is.
			strength := 1.0
			if o.Strength != nil {
				strength = *o.Strength
			}
			g.InitImage, g.MaskImage, g.Strength = r.Images[0], r.Mask, &strength
		}
	case imageapi.OpLayers:
		if len(r.Images) != 1 || r.Mask != "" {
			return nil, errors.New("exactly one image is required")
		}
		png := "png" // for the transparency
		g.RefImages, g.Layers, g.OutputFormat = r.Images, o.Layers, &png
	default:
		return nil, fmt.Errorf("unknown operation %q", r.Op)
	}
	return g, nil
}

// submit starts a job. sd-server learns about new files by rescanning, which
// it may have missed while it was restarting.
func (d *Driver) submit(ctx context.Context, r *run) (*job, error) {
	var j job
	err := d.call(ctx, http.MethodPost, r.path, r.body, &j)
	var ae *apiErr
	if errors.As(err, &ae) && ae.code == "invalid_model_config" {
		if d.refresh(ctx) == nil {
			err = d.call(ctx, http.MethodPost, r.path, r.body, &j)
		}
	}
	if err != nil {
		return nil, err
	}
	if j.ID == "" {
		return nil, errors.New("sd-server returned no job id")
	}
	return &j, nil
}

// ServeInference runs an image job for dep: the response is a stream of
// imageapi.Events. Problems found before the job started are reported as an
// HTTP error. The job is cancelled when the request ends early.
func (d *Driver) ServeInference(w http.ResponseWriter, r *http.Request, dep *drivers.Deployment) {
	ctx := r.Context()
	var req imageapi.Request
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			drivers.WriteError(w, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("request body exceeds %d bytes", mbe.Limit))
			return
		}
		drivers.WriteError(w, http.StatusBadRequest, "invalid_request", "invalid image request: "+err.Error())
		return
	}
	g, err := d.prepare(ctx, dep, &req)
	req.Images, req.Mask = nil, "" // g holds what is needed
	skip := 0
	var j *job
	if err == nil {
		release := d.use(dep)
		defer release()
		j, err = d.submit(ctx, g)
		skip, g = g.skip, nil
	} else if ae := (*apiErr)(nil); !errors.As(err, &ae) && !isNetErr(err) {
		drivers.WriteError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err != nil {
		var ae *apiErr
		switch {
		case ctx.Err() != nil:
			drivers.WriteError(w, 499, "canceled", "request canceled")
		case errors.As(err, &ae) && ae.status == http.StatusTooManyRequests:
			drivers.WriteError(w, http.StatusTooManyRequests, "busy", "the image backend's queue is full")
		case errors.As(err, &ae) && ae.code == "invalid_model_config":
			d.log.Warn("sd-server cannot use the model", "deployment", dep.GetId(), "err", err)
			drivers.WriteError(w, http.StatusServiceUnavailable, "model_load_failed", ae.message)
		case errors.As(err, &ae) && ae.status == http.StatusBadRequest:
			drivers.WriteError(w, http.StatusBadRequest, "invalid_request", ae.message)
		default:
			d.log.Warn("sd-server did not accept a job", "deployment", dep.GetId(), "err", err)
			drivers.WriteError(w, http.StatusBadGateway, "upstream_unavailable", "image backend unavailable")
		}
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	rc := http.NewResponseController(w)
	d.follow(ctx, j.ID, skip, func(ev imageapi.Event) error {
		if err := enc.Encode(ev); err != nil {
			return err
		}
		return rc.Flush()
	})
}

func isNetErr(err error) bool {
	var ne interface{ Timeout() bool }
	return errors.As(err, &ne)
}

// follow polls a job until it ends and sends its events; the first skip images
// of the result are left out.
func (d *Driver) follow(ctx context.Context, id string, skip int, send func(imageapi.Event) error) {
	finished := false
	defer func() {
		if finished {
			return
		}
		// The caller is gone or gave up: free the backend.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := d.call(cctx, http.MethodPost, "/sdcpp/v1/jobs/"+id+"/cancel", nil, nil); err != nil {
			d.log.Debug("cannot cancel image job", "job", id, "err", err)
		}
	}()
	var last imageapi.Event
	var sentAt time.Time
	answered := time.Now()
	tick := time.NewTicker(d.poll)
	defer tick.Stop()
	for {
		var j job
		err := d.call(ctx, http.MethodGet, "/sdcpp/v1/jobs/"+id, nil, &j)
		var ae *apiErr
		switch {
		case ctx.Err() != nil:
			return
		case errors.As(err, &ae) && (ae.status == http.StatusNotFound || ae.status == http.StatusGone),
			err != nil && time.Since(answered) > lostAfter:
			finished = true
			d.log.Warn("sd-server lost a job", "job", id, "err", err)
			_ = send(imageapi.Event{Status: imageapi.StatusFailed,
				Error: "the image backend stopped while it was working on the image, most likely because it ran out of memory"})
			return
		case err != nil: // busy or restarting
		default:
			answered = time.Now()
			switch j.Status {
			case "completed":
				finished = true
				ev := imageapi.Event{Status: imageapi.StatusDone, Progress: imageapi.Progress{ElapsedMS: j.Progress.ElapsedMS}}
				ev.Images, ev.Format = j.images()
				if len(ev.Images) > skip {
					ev.Images = ev.Images[skip:]
				} else {
					ev = imageapi.Event{Status: imageapi.StatusFailed, Error: "the image backend returned no image"}
				}
				_ = send(ev)
				return
			case "failed", "cancelled":
				finished = true
				ev := imageapi.Event{Status: imageapi.StatusFailed, Error: "image generation " + j.Status}
				if j.Error != nil && j.Error.Message != "" {
					ev.Error = j.Error.Message
				}
				_ = send(ev)
				return
			}
			ev := j.event()
			cmp := ev
			cmp.ElapsedMS = last.ElapsedMS
			if !sameEvent(cmp, last) || time.Since(sentAt) >= repeatEvent {
				if send(ev) != nil {
					return
				}
				last, sentAt = ev, time.Now()
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

func sameEvent(a, b imageapi.Event) bool { return a.Status == b.Status && a.Progress == b.Progress }
