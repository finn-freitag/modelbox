// Package rembg implements the modelbox driver for the HTTP server of rembg
// (`rembg s`): background removal.
//
// rembg downloads models by itself when it does not find them. modelbox does
// not rely on that: the agent downloads the model (sha256 verified) into
// models_dir, a volume shared with the rembg container, at the place where
// rembg looks first (U2NET_HOME=<models_dir>). The container needs no
// internet access.
//
// rembg's own API is not exposed, as it would also fetch URLs and run other
// models than the deployed one (its default has a non-free licence). The node
// proxy hands requests to ServeInference, which accepts the request format of
// package imageapi.
//
// node.yaml section:
//
//	drivers:
//	  rembg:
//	    url: http://rembg:7000     # default
//	    models_dir: /models/rembg  # default; rembg's U2NET_HOME
//	    max_download_size: 4G      # default
package rembg

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/filestore"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// Name is the registry name of this driver.
const Name = "rembg"

// Defaults.
const (
	DefaultURL             = "http://rembg:7000"
	DefaultModelsDir       = "/models/rembg"
	DefaultMaxDownloadSize = 4 << 30
)

const (
	apiTimeout = 30 * time.Second
	// maxWork bounds the time for one picture.
	maxWork = 10 * time.Minute
	// maxResult bounds the picture rembg returns.
	maxResult = 128 << 20
)

// repeatEvent is how often a running job reports that it is still running.
var repeatEvent = 10 * time.Second

func init() { drivers.Register(Name, New) }

// Config is the node.yaml section of the driver.
type Config struct {
	URL             string       `yaml:"url"`
	ModelsDir       string       `yaml:"models_dir"`
	MaxDownloadSize catalog.Size `yaml:"max_download_size"`
}

// Driver is the rembg driver. It is safe for concurrent use.
type Driver struct {
	base  *url.URL
	store *filestore.Store
	api   *http.Client
	log   *slog.Logger
	// busy is held while a picture is processed: one uses all CPU cores and
	// several GB of memory.
	busy chan struct{}

	mu     sync.Mutex
	loaded string // file name of the model used last; rembg keeps it in memory
}

// New is the drivers.Factory of the driver.
func New(env drivers.Env, cfg *yaml.Node) (drivers.Driver, error) {
	var c Config
	if err := drivers.DecodeConfig(cfg, &c); err != nil {
		return nil, err
	}
	return NewWithConfig(env, c)
}

// NewWithConfig creates a driver from a decoded config.
func NewWithConfig(env drivers.Env, c Config) (*Driver, error) {
	if c.URL == "" {
		c.URL = DefaultURL
	}
	if c.ModelsDir == "" {
		c.ModelsDir = DefaultModelsDir
	}
	if c.MaxDownloadSize <= 0 {
		c.MaxDownloadSize = DefaultMaxDownloadSize
	}
	u, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.User != nil {
		return nil, fmt.Errorf("rembg: invalid url %q", c.URL)
	}
	log := env.Logger
	if log == nil {
		log = slog.Default()
	}
	var transport http.RoundTripper
	if env.HTTPClient != nil {
		transport = env.HTTPClient.Transport
	}
	store, err := filestore.New(Name, c.ModelsDir, c.MaxDownloadSize.Bytes(), transport, log)
	if err != nil {
		return nil, err
	}
	if transport == nil {
		transport = &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     90 * time.Second,
		}
	}
	return &Driver{base: u, store: store, log: log, busy: make(chan struct{}, 1),
		api: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}}, nil
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// ProxyTarget implements drivers.Driver. Requests are not proxied but served
// by ServeInference.
func (d *Driver) ProxyTarget() *url.URL { u := *d.base; return &u }

// AllowedPaths implements drivers.Driver.
func (d *Driver) AllowedPaths() []string { return []string{imageapi.Path} }

// storeName is where rembg looks for a model file: models/<model>/<file>.
func storeName(file string) string {
	return "models/" + strings.TrimSuffix(file, ".onnx") + "/" + file
}

func fileRef(dep *drivers.Deployment) (*modelboxv1.FileModel, error) {
	ref := dep.GetModelRef().GetFile()
	if ref == nil {
		return nil, filestore.Permanent("rembg: deployment %s has no file model reference", dep.GetId())
	}
	if err := catalog.ValidateRembgFilename(ref.GetFilename()); err != nil {
		return nil, filestore.Permanent("rembg: %v", err)
	}
	return ref, nil
}

// Probe implements drivers.Driver.
func (d *Driver) Probe(ctx context.Context) (drivers.DriverInfo, error) {
	info := drivers.DriverInfo{Name: Name, Capabilities: []string{string(catalog.CapImageCutout)}}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base.String()+"/openapi.json", nil)
	if err != nil {
		return info, err
	}
	resp, err := d.api.Do(req)
	if err != nil {
		info.Message = "rembg unreachable: " + err.Error()
		return info, nil
	}
	defer resp.Body.Close()
	var api struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&api) != nil || api.Paths["/api/remove"] == nil {
		info.Message = fmt.Sprintf("no rembg server at this address (HTTP %d)", resp.StatusCode)
		return info, nil
	}
	info.Healthy, info.Version = true, api.Info.Version
	return info, nil
}

// List implements drivers.Driver.
func (d *Driver) List(context.Context) ([]drivers.InstalledModel, error) {
	var out []drivers.InstalledModel
	for _, m := range catalog.RembgModels {
		name := storeName(m + ".onnx")
		fi, err := os.Stat(d.store.Path(name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("rembg: list: %w", err)
		}
		out = append(out, drivers.InstalledModel{Model: m + ".onnx", SizeBytes: fi.Size(), ModifiedAt: fi.ModTime(), Digest: d.store.Digest(name, fi)})
	}
	return out, nil
}

// Loaded implements drivers.Driver: the model used last, which rembg keeps in
// memory.
func (d *Driver) Loaded(context.Context) ([]drivers.LoadedModel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.loaded == "" {
		return nil, nil
	}
	m := drivers.LoadedModel{Model: d.loaded}
	if fi, err := os.Stat(d.store.Path(storeName(d.loaded))); err == nil {
		m.SizeBytes = fi.Size()
	}
	return []drivers.LoadedModel{m}, nil
}

// Ensure implements drivers.Driver.
func (d *Driver) Ensure(ctx context.Context, dep *drivers.Deployment, progress drivers.ProgressFunc) error {
	ref, err := fileRef(dep)
	if err != nil {
		return err
	}
	if err := filestore.CheckFile(Name, ref.GetUrl(), ref.GetSha256()); err != nil {
		return err
	}
	return d.store.Ensure(ctx, filestore.File{Name: storeName(ref.GetFilename()), URL: ref.GetUrl(), SHA256: ref.GetSha256()}, progress)
}

// Remove implements drivers.Driver.
func (d *Driver) Remove(_ context.Context, dep *drivers.Deployment) error {
	if dep.GetModelRef().GetFile() == nil {
		return nil
	}
	ref, err := fileRef(dep)
	if err != nil {
		return err
	}
	return d.store.Remove(storeName(ref.GetFilename()))
}

// ServeInference removes the background of a picture; the response is a stream
// of imageapi.Events.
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
	if req.Op != imageapi.OpCutout || len(req.Images) != 1 || req.Mask != "" || req.Prompt != "" {
		drivers.WriteError(w, http.StatusBadRequest, "invalid_request", "this model takes exactly one image and removes its background")
		return
	}
	img, err := base64.StdEncoding.DecodeString(req.Images[0])
	if err != nil {
		drivers.WriteError(w, http.StatusBadRequest, "invalid_request", "invalid base64 image")
		return
	}
	req.Images = nil
	ref, err := fileRef(dep)
	if err == nil {
		// Without the file rembg would try to download it.
		_, err = os.Stat(d.store.Path(storeName(ref.GetFilename())))
	}
	if err != nil {
		d.log.Warn("background removal model is missing", "deployment", dep.GetId(), "err", err)
		drivers.WriteError(w, http.StatusServiceUnavailable, "model_load_failed", "the model file is missing")
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	enc, rc := json.NewEncoder(w), http.NewResponseController(w)
	start := time.Now()
	send := func(ev imageapi.Event) bool {
		ev.ElapsedMS = time.Since(start).Milliseconds()
		return enc.Encode(ev) == nil && rc.Flush() == nil
	}
	tick := time.NewTicker(repeatEvent)
	defer tick.Stop()
	for queued := true; queued; {
		if !send(imageapi.Event{Status: imageapi.StatusQueued}) {
			return
		}
		select {
		case d.busy <- struct{}{}:
			queued = false
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
	d.mu.Lock()
	d.loaded = ref.GetFilename()
	d.mu.Unlock()
	type result struct {
		img []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-d.busy }()
		// rembg cannot be interrupted. Wait for it even if nobody wants the
		// result anymore: two pictures at once may not fit into memory.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxWork)
		defer cancel()
		b, err := d.remove(ctx, strings.TrimSuffix(ref.GetFilename(), ".onnx"), img, req.Options)
		done <- result{b, err}
	}()
	for {
		if !send(imageapi.Event{Status: imageapi.StatusRunning, Progress: imageapi.Progress{Stage: "processing"}}) {
			return
		}
		select {
		case res := <-done:
			if res.err != nil {
				if ctx.Err() == nil {
					d.log.Warn("background removal failed", "deployment", dep.GetId(), "err", res.err)
					send(imageapi.Event{Status: imageapi.StatusFailed, Error: res.err.Error()})
				}
				return
			}
			send(imageapi.Event{Status: imageapi.StatusDone, Images: []string{base64.StdEncoding.EncodeToString(res.img)}, Format: "png"})
			return
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

// remove sends a picture to rembg and returns the PNG it answers.
func (d *Driver) remove(ctx context.Context, model string, img []byte, o imageapi.Options) ([]byte, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	flag := func(p *bool) string {
		if p != nil && *p {
			return "true"
		}
		return "false"
	}
	for _, f := range [][2]string{{"model", model}, {"om", flag(o.MaskOnly)}, {"dc", flag(o.CleanEdges)}} {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return nil, err
		}
	}
	fw, err := mw.CreateFormFile("file", "image")
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(img); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base.String()+"/api/remove", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := d.api.Do(req)
	if err != nil {
		return nil, errors.New("the background removal backend stopped while it was working on the image, most likely because it ran out of memory")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		var v struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(b, &v) == nil && v.Detail != "" {
			return nil, errors.New(v.Detail)
		}
		return nil, fmt.Errorf("the background removal backend answered with HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResult+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxResult {
		return nil, errors.New("the result is too large")
	}
	return b, nil
}
