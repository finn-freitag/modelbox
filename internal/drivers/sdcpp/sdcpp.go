// Package sdcpp implements the modelbox driver for stable-diffusion.cpp's
// server (sd-server): image generation, editing, upscaling and splitting into
// layers.
//
// A model consists of several files (diffusion model, text encoder, VAE, ...)
// and the name of the sd-server recipe that says how they work together. The
// agent downloads the files into models_dir, which sd-server reads through a
// shared volume, in the directories sd-server expects (diffusion_models/,
// text_encoders/, vae/, ...). Every job names its model, so sd-server switches
// models by itself; it runs one job at a time.
//
// Nothing of sd-server's own API is exposed. The node proxy hands requests to
// ServeInference, which accepts a small, strictly decoded request (package
// imageapi), submits a native job, reports its progress and cancels it when
// the caller goes away. Upscaling is only available through sd-server's script
// engine; the driver sends its own scripts (scripts/), into which nothing of
// the request goes but the image and checked numbers. This keeps sd-server's script, download and media
// endpoints, and the parameters its OpenAI API reads out of prompts, out of
// reach.
//
// node.yaml section:
//
//	drivers:
//	  sdcpp:
//	    url: http://sdcpp:8368     # default
//	    models_dir: /models/sdcpp  # default; sd-server's --model-dir
//	    server_models_dir: /models/sdcpp  # models_dir as seen by sd-server (default: models_dir)
//	    max_download_size: 48G     # default, per file
//	    unload_after: 10m          # default; sd-server's --weight-residency-ttl
//	    api_key: ""                # if sd-server runs with --api-key
package sdcpp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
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
const Name = "sdcpp"

// Defaults.
const (
	DefaultURL             = "http://sdcpp:8368"
	DefaultModelsDir       = "/models/sdcpp"
	DefaultMaxDownloadSize = 48 << 30
	DefaultUnloadAfter     = 10 * time.Minute
)

const apiTimeout = 30 * time.Second

func init() { drivers.Register(Name, New) }

// Config is the node.yaml section of the driver.
type Config struct {
	URL             string        `yaml:"url"`
	ModelsDir       string        `yaml:"models_dir"`
	ServerModelsDir string        `yaml:"server_models_dir"`
	MaxDownloadSize catalog.Size  `yaml:"max_download_size"`
	UnloadAfter     time.Duration `yaml:"unload_after"`
	APIKey          string        `yaml:"api_key"`
}

// Driver is the stable-diffusion.cpp driver. It is safe for concurrent use.
type Driver struct {
	base        *url.URL
	dir         string
	serverDir   string
	apiKey      string
	unloadAfter time.Duration
	store       *filestore.Store
	api         *http.Client
	log         *slog.Logger
	poll        time.Duration

	mu      sync.Mutex
	recipes map[string]recipe // nil = not read yet
	used    usedModel
}

// usedModel is the model sd-server worked with last.
type usedModel struct {
	key    string
	size   int64
	active int
	at     time.Time
}

// recipe is what the driver needs to know about an sd-server recipe.
type recipe struct {
	slots    []string
	required []string
	// refImages: edits take the input as a reference image. Otherwise the
	// image is redrawn from a noisy version of itself (strength).
	refImages bool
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
	if c.ServerModelsDir == "" {
		c.ServerModelsDir = c.ModelsDir
	}
	if strings.ContainsFunc(c.ServerModelsDir, func(r rune) bool { return r < 32 || r == '"' || r == '\\' }) {
		return nil, fmt.Errorf("sdcpp: invalid server_models_dir %q", c.ServerModelsDir)
	}
	if c.MaxDownloadSize <= 0 {
		c.MaxDownloadSize = DefaultMaxDownloadSize
	}
	if c.UnloadAfter <= 0 {
		c.UnloadAfter = DefaultUnloadAfter
	}
	u, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.User != nil {
		return nil, fmt.Errorf("sdcpp: invalid url %q", c.URL)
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
	// sd-server logs missing directories as errors.
	for _, dir := range catalog.SDCPPRoles {
		if err := os.MkdirAll(filepath.Join(c.ModelsDir, dir), 0o755); err != nil {
			return nil, fmt.Errorf("sdcpp: models_dir: %w", err)
		}
	}
	if transport == nil {
		transport = &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     90 * time.Second,
		}
	}
	return &Driver{base: u, dir: filepath.Clean(c.ModelsDir), serverDir: path.Clean(c.ServerModelsDir), apiKey: c.APIKey, unloadAfter: c.UnloadAfter, store: store, log: log,
		poll: 500 * time.Millisecond,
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

// ---------------------------------------------------------------------------
// Backend API
// ---------------------------------------------------------------------------

// apiErr is an error response of sd-server.
type apiErr struct {
	status  int
	code    string
	message string
}

func (e *apiErr) Error() string {
	return fmt.Sprintf("sd-server: %s (HTTP %d)", e.message, e.status)
}

// call sends a JSON request and decodes the JSON answer into out (may be nil).
func (d *Driver) call(ctx context.Context, method, p string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.base.String()+p, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if d.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiKey)
	}
	resp, err := d.api.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		e := &apiErr{status: resp.StatusCode, message: http.StatusText(resp.StatusCode)}
		var v struct {
			Error   json.RawMessage `json:"error"`
			Code    string          `json:"code"`
			Message string          `json:"message"`
		}
		if json.Unmarshal(b, &v) == nil {
			e.code = v.Code
			var s string
			if json.Unmarshal(v.Error, &s) == nil && s != "" {
				e.message = s
			} else if v.Message != "" {
				e.message = v.Message
			}
		}
		return e
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// recipe returns a recipe of sd-server or of this driver; ok is false if there
// is none.
func (d *Driver) recipe(ctx context.Context, id string) (r recipe, ok bool, err error) {
	if s, ok := scripts[id]; ok {
		return recipe{slots: s.roles, required: s.roles}, true, nil
	}
	d.mu.Lock()
	r, ok = d.recipes[id]
	d.mu.Unlock()
	if ok {
		return r, true, nil
	}
	// Not known: read the list (again, sd-server may have been updated).
	var list struct {
		Recipes []struct {
			ID    string `json:"id"`
			Slots []struct {
				ID       string `json:"id"`
				Required bool   `json:"required"`
			} `json:"slots"`
			Features map[string]bool `json:"effective_features"`
		} `json:"recipes"`
	}
	if err := d.call(ctx, http.MethodGet, "/sdcpp/v1/recipes", nil, &list); err != nil {
		return r, false, err
	}
	all := make(map[string]recipe, len(list.Recipes))
	for _, x := range list.Recipes {
		rc := recipe{refImages: x.Features["ref_images"]}
		for _, s := range x.Slots {
			rc.slots = append(rc.slots, s.ID)
			if s.Required {
				rc.required = append(rc.required, s.ID)
			}
		}
		all[x.ID] = rc
	}
	d.mu.Lock()
	d.recipes = all
	d.mu.Unlock()
	r, ok = all[id]
	return r, ok, nil
}

// checkRecipe reports (permanently) a model this sd-server cannot run.
func (d *Driver) checkRecipe(ctx context.Context, set *modelboxv1.FileSet) error {
	r, ok, err := d.recipe(ctx, set.GetRecipe())
	if err != nil {
		return err
	}
	if !ok {
		return filestore.Permanent("sdcpp: this stable-diffusion.cpp version has no recipe %q", set.GetRecipe())
	}
	have := map[string]bool{}
	for _, f := range set.GetFiles() {
		have[f.GetRole()] = true
		if !slices.Contains(r.slots, f.GetRole()) {
			return filestore.Permanent("sdcpp: recipe %s has no slot %q (slots: %s)", set.GetRecipe(), f.GetRole(), strings.Join(r.slots, ", "))
		}
	}
	for _, s := range r.required {
		if !have[s] {
			return filestore.Permanent("sdcpp: recipe %s needs a file with role %q", set.GetRecipe(), s)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Probe / List / Loaded
// ---------------------------------------------------------------------------

// Probe implements drivers.Driver. sd-server starts without a model.
func (d *Driver) Probe(ctx context.Context) (drivers.DriverInfo, error) {
	info := drivers.DriverInfo{Name: Name, Capabilities: []string{string(catalog.CapImageGen), string(catalog.CapImageEdit),
		string(catalog.CapImageUpscale), string(catalog.CapImageLayers)}}
	if err := d.call(ctx, http.MethodGet, "/sdcpp/v1/models/status", nil, nil); err != nil {
		info.Message = "sd-server unreachable: " + err.Error()
		if strings.Contains(err.Error(), "origin is not allowed") {
			// Its protection against DNS rebinding refuses unknown host names.
			info.Message = "sd-server refuses this host name; start it with --cors-origins " + d.base.Scheme + "://" + d.base.Host
		}
		return info, nil
	}
	info.Healthy = true
	return info, nil
}

// List implements drivers.Driver: every model file as "<directory>/<name>"
// (see drivers.ArtifactKeys).
func (d *Driver) List(context.Context) ([]drivers.InstalledModel, error) {
	dirs := map[string]bool{}
	for _, dir := range catalog.SDCPPRoles {
		dirs[dir] = true
	}
	var out []drivers.InstalledModel
	for dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(d.dir, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("sdcpp: list: %w", err)
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			n := path.Join(dir, e.Name())
			out = append(out, drivers.InstalledModel{Model: n, SizeBytes: fi.Size(), ModifiedAt: fi.ModTime(), Digest: d.store.Digest(n, fi)})
		}
	}
	return out, nil
}

// Loaded implements drivers.Driver: the model of the last job until sd-server
// releases its memory.
func (d *Driver) Loaded(context.Context) ([]drivers.LoadedModel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.used
	if u.key == "" || (u.active == 0 && time.Since(u.at) > d.unloadAfter) {
		return nil, nil
	}
	m := drivers.LoadedModel{Model: u.key, SizeBytes: u.size}
	if u.active == 0 {
		m.ExpiresAt = u.at.Add(d.unloadAfter)
	}
	return []drivers.LoadedModel{m}, nil
}

// use marks the model of dep as the one in memory until release is called.
func (d *Driver) use(dep *drivers.Deployment) (release func()) {
	key := drivers.ModelKey(dep)
	var size int64
	for _, f := range dep.GetModelRef().GetFiles().GetFiles() {
		size += f.GetSizeBytes()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used.key != key {
		d.used = usedModel{key: key, size: size, active: d.used.active}
	}
	d.used.active++
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.used.active--
		d.used.at = time.Now()
	}
}

// ---------------------------------------------------------------------------
// Ensure / Remove
// ---------------------------------------------------------------------------

// fileSet returns the validated files of a deployment.
func fileSet(dep *drivers.Deployment) (*modelboxv1.FileSet, error) {
	set := dep.GetModelRef().GetFiles()
	if set == nil || len(set.GetFiles()) == 0 {
		return nil, filestore.Permanent("sdcpp: deployment %s has no model files", dep.GetId())
	}
	if err := catalog.ValidateRecipe(set.GetRecipe()); err != nil {
		return nil, filestore.Permanent("sdcpp: %v", err)
	}
	for _, f := range set.GetFiles() {
		if err := catalog.ValidateModelFile(catalog.ModelFile{Role: f.GetRole(), URL: f.GetUrl(), SHA256: f.GetSha256(),
			Filename: f.GetFilename(), Size: f.GetSizeBytes()}); err != nil {
			return nil, filestore.Permanent("sdcpp: %v", err)
		}
	}
	return set, nil
}

// Ensure implements drivers.Driver: it downloads the files that are missing,
// one after the other.
func (d *Driver) Ensure(ctx context.Context, dep *drivers.Deployment, progress drivers.ProgressFunc) error {
	set, err := fileSet(dep)
	if err != nil {
		return err
	}
	// Find out before downloading gigabytes. An sd-server that does not
	// answer at the moment does not stop the download.
	var perm *filestore.PermanentError
	if err := d.checkRecipe(ctx, set); errors.As(err, &perm) {
		return err
	}
	var total, before int64
	for _, f := range set.GetFiles() {
		if f.GetSizeBytes() == 0 {
			total = 0 // unknown
			break
		}
		total += f.GetSizeBytes()
	}
	for _, f := range set.GetFiles() {
		var last int64
		err := d.store.Ensure(ctx, filestore.File{Name: drivers.SDCPPFile(f), URL: f.GetUrl(), SHA256: f.GetSha256(), Size: f.GetSizeBytes()},
			func(done, _ int64) {
				last = done
				if progress != nil {
					progress(before+done, total)
				}
			})
		if err != nil {
			return err
		}
		before += last
	}
	if err := d.refresh(ctx); err != nil {
		d.log.Debug("sd-server did not rescan its models", "err", err) // submit does it when needed
	}
	return nil
}

// refresh makes sd-server look for new and deleted files.
func (d *Driver) refresh(ctx context.Context) error {
	return d.call(ctx, http.MethodPost, "/sdcpp/v1/models/refresh", nil, nil)
}

// Remove implements drivers.Driver: it deletes the files named by dep. The
// agent leaves out those that other deployments use.
func (d *Driver) Remove(ctx context.Context, dep *drivers.Deployment) error {
	for _, f := range dep.GetModelRef().GetFiles().GetFiles() {
		if catalog.SDCPPRoles[f.GetRole()] == "" || catalog.ValidatePartFilename(f.GetRole(), f.GetFilename()) != nil {
			return filestore.Permanent("sdcpp: invalid file %q", f.GetFilename())
		}
		if err := d.store.Remove(drivers.SDCPPFile(f)); err != nil {
			return err
		}
	}
	_ = d.refresh(ctx)
	return nil
}
