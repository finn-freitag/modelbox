// Package whispercpp implements the modelbox driver for a whisper.cpp
// server (whisper-server).
//
// Models are ggml/gguf files downloaded by the agent from an allowlisted
// https URL into models_dir (shared volume with the whisper container),
// verified by sha256 and atomically renamed into place. whisper-server holds
// exactly one model in memory; before every proxied inference request the
// node agent calls AcquireInference, which loads the deployment's model via
// POST /load if a different one is active. Model switches are serialized:
// requests for the loaded model run concurrently (whisper-server queues them
// internally), a switch waits until they finished. One whisper server per
// node in v1.
//
// node.yaml section:
//
//	drivers:
//	  whispercpp:
//	    url: http://whisper:8080            # default
//	    models_dir: /models/whisper         # default; where the agent writes files
//	    server_models_dir: /models/whisper  # models_dir as seen by whisper-server (default: models_dir)
//	    max_download_size: 4G               # default
//
// whisper-server cannot start without a model and exits when /load is given
// an invalid file; deploy/node/docker-compose.yml therefore starts it with a
// wrapper that waits for the first model file and uses restart: unless-stopped.
package whispercpp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/filestore"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// Name is the registry name of this driver.
const Name = "whispercpp"

// Defaults.
const (
	DefaultURL             = "http://whisper:8080"
	DefaultModelsDir       = "/models/whisper"
	DefaultMaxDownloadSize = 4 << 30
)

const (
	apiTimeout  = 30 * time.Second
	loadTimeout = 5 * time.Minute
)

var allowedPaths = []string{"/inference"}

func init() { drivers.Register(Name, New) }

// Config is the node.yaml section of the driver.
type Config struct {
	URL             string       `yaml:"url"`
	ModelsDir       string       `yaml:"models_dir"`
	ServerModelsDir string       `yaml:"server_models_dir"`
	MaxDownloadSize catalog.Size `yaml:"max_download_size"`
}

// Driver is the whisper.cpp driver. It is safe for concurrent use.
type Driver struct {
	base      *url.URL
	modelsDir string
	serverDir string
	store     *filestore.Store
	api       *http.Client
	log       *slog.Logger

	gate gate
}

// New is the drivers.Factory of the whisper.cpp driver.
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
	if c.MaxDownloadSize <= 0 {
		c.MaxDownloadSize = DefaultMaxDownloadSize
	}
	u, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.User != nil {
		return nil, fmt.Errorf("whispercpp: invalid url %q", c.URL)
	}
	if !filepath.IsAbs(c.ModelsDir) || !path.IsAbs(c.ServerModelsDir) {
		return nil, errors.New("whispercpp: models_dir and server_models_dir must be absolute paths")
	}
	var base http.RoundTripper
	if env.HTTPClient != nil && env.HTTPClient.Transport != nil {
		base = env.HTTPClient.Transport
	}
	apiTransport := base
	if apiTransport == nil {
		apiTransport = &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     90 * time.Second,
		}
	}
	log := env.Logger
	if log == nil {
		log = slog.Default()
	}
	store, err := filestore.New(Name, c.ModelsDir, c.MaxDownloadSize.Bytes(), base, log)
	if err != nil {
		return nil, err
	}
	d := &Driver{
		base:      u,
		modelsDir: filepath.Clean(c.ModelsDir),
		serverDir: path.Clean(c.ServerModelsDir),
		store:     store,
		api: &http.Client{Transport: apiTransport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		log: log,
	}
	d.gate.changed = make(chan struct{})
	d.gate.waiting = map[string]int{}
	d.gate.load = d.load
	return d, nil
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// ProxyTarget implements drivers.Driver.
func (d *Driver) ProxyTarget() *url.URL { u := *d.base; return &u }

// AllowedPaths implements drivers.Driver.
func (d *Driver) AllowedPaths() []string { return append([]string(nil), allowedPaths...) }

func fileRef(dep *drivers.Deployment) (*modelboxv1.FileModel, error) {
	ref := dep.GetModelRef().GetFile()
	if ref == nil {
		return nil, filestore.Permanent("whispercpp: deployment %s has no file model reference", dep.GetId())
	}
	if err := catalog.ValidateFilename(ref.GetFilename()); err != nil {
		return nil, &filestore.PermanentError{Err: fmt.Errorf("whispercpp: %w", err)}
	}
	if err := filestore.CheckFile("whispercpp", ref.GetUrl(), ref.GetSha256()); err != nil {
		return nil, err
	}
	return ref, nil
}

// ---------------------------------------------------------------------------
// Probe / List / Loaded
// ---------------------------------------------------------------------------

// Probe implements drivers.Driver via GET /health. whisper-server has no
// version endpoint.
func (d *Driver) Probe(ctx context.Context) (drivers.DriverInfo, error) {
	info := drivers.DriverInfo{Name: Name, Capabilities: []string{"stt"}}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base.String()+"/health", nil)
	if err != nil {
		return info, err
	}
	resp, err := d.api.Do(req)
	if err != nil {
		// whisper-server cannot start without a model file: the compose service
		// waits until the agent downloaded the first one. With no model on disk
		// an unreachable server is the expected idle state, and the driver must
		// report healthy, otherwise the dashboard never schedules the first
		// whisper deployment (chicken-and-egg).
		if models, lerr := d.List(ctx); lerr == nil && len(models) == 0 {
			info.Healthy = true
			info.Message = "idle: whisper-server starts once the first model is downloaded"
			return info, nil
		}
		info.Message = "whisper-server unreachable: " + err.Error()
		return info, nil
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusOK:
		info.Healthy = true
	case http.StatusServiceUnavailable:
		info.Message = "whisper-server is loading a model"
	default:
		info.Message = fmt.Sprintf("whisper-server /health: HTTP %d", resp.StatusCode)
	}
	return info, nil
}

// List implements drivers.Driver by scanning models_dir for *.bin / *.gguf
// files (hidden temp files are skipped). Digest is set for files verified in
// this process.
func (d *Driver) List(ctx context.Context) ([]drivers.InstalledModel, error) {
	entries, err := os.ReadDir(d.modelsDir)
	if err != nil {
		return nil, fmt.Errorf("whispercpp: list: %w", err)
	}
	var out []drivers.InstalledModel
	for _, e := range entries {
		n := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(n, ".") || catalog.ValidateFilename(n) != nil {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, drivers.InstalledModel{Model: n, SizeBytes: fi.Size(), ModifiedAt: fi.ModTime(), Digest: d.store.Digest(n, fi)})
	}
	return out, nil
}

// Loaded implements drivers.Driver: the model the agent last loaded into
// whisper-server (unknown after an agent or server restart until the next
// request).
func (d *Driver) Loaded(ctx context.Context) ([]drivers.LoadedModel, error) {
	cur := d.gate.Current()
	if cur == "" {
		return nil, nil
	}
	lm := drivers.LoadedModel{Model: cur}
	if fi, err := os.Stat(filepath.Join(d.modelsDir, cur)); err == nil {
		lm.SizeBytes = fi.Size()
	}
	return []drivers.LoadedModel{lm}, nil
}

// ---------------------------------------------------------------------------
// Ensure / Remove
// ---------------------------------------------------------------------------

// Ensure implements drivers.Driver: an existing file with the expected
// sha256 is kept; otherwise it is downloaded (see package filestore).
func (d *Driver) Ensure(ctx context.Context, dep *drivers.Deployment, progress drivers.ProgressFunc) error {
	ref, err := fileRef(dep)
	if err != nil {
		return err
	}
	return d.store.Ensure(ctx, filestore.File{Name: ref.GetFilename(), URL: ref.GetUrl(), SHA256: ref.GetSha256()}, progress)
}

// Remove implements drivers.Driver: deletes the model file (the agent only
// calls it when no other deployment references the file).
func (d *Driver) Remove(ctx context.Context, dep *drivers.Deployment) error {
	ref := dep.GetModelRef().GetFile()
	if ref == nil {
		return nil
	}
	name := ref.GetFilename()
	if err := catalog.ValidateFilename(name); err != nil {
		return &filestore.PermanentError{Err: fmt.Errorf("whispercpp: %w", err)}
	}
	if err := d.store.Remove(name); err != nil {
		return err
	}
	d.gate.Forget(name)
	return nil
}

// ---------------------------------------------------------------------------
// Inference gate
// ---------------------------------------------------------------------------

// AcquireInference makes sure whisper-server has the deployment's model
// loaded and keeps it loaded until release is called. The node proxy calls
// it for every inference request and calls release when the response is
// finished.
func (d *Driver) AcquireInference(ctx context.Context, dep *drivers.Deployment) (release func(), err error) {
	ref := dep.GetModelRef().GetFile()
	if ref == nil || catalog.ValidateFilename(ref.GetFilename()) != nil {
		return nil, errors.New("deployment has no valid whisper model file")
	}
	return d.gate.Acquire(ctx, ref.GetFilename())
}

// load calls POST /load with the model path as seen by whisper-server.
func (d *Driver) load(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("model", path.Join(d.serverDir, name)); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base.String()+"/load", &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := d.api.Do(req)
	if err != nil {
		return fmt.Errorf("whispercpp: load %s: %w", name, err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("whispercpp: load %s: HTTP %d: %s", name, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	d.log.Info("model loaded into whisper-server", "file", name)
	return nil
}

// gate serializes model switches of the single whisper-server.
//
// Invariants (under mu): while loading is true no request runs; active
// counts running requests, all for current. A request for current may start
// unless requests for another model are waiting (so a steady stream for one
// model cannot starve a switch); a switch starts when nothing is active.
type gate struct {
	mu      sync.Mutex
	current string
	active  int
	loading bool
	waiting map[string]int
	nwait   int
	changed chan struct{} // closed and replaced on every state change
	load    func(ctx context.Context, name string) error
}

func (g *gate) notifyLocked() {
	close(g.changed)
	g.changed = make(chan struct{})
}

// Current returns the loaded model ("" if unknown).
func (g *gate) Current() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.current
}

// Forget marks name as not loaded (after its file was removed).
func (g *gate) Forget(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.current == name && g.active == 0 && !g.loading {
		g.current = ""
	}
}

// Acquire waits until name is loaded and registers an active request.
func (g *gate) Acquire(ctx context.Context, name string) (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	registered := false
	unregister := func() {
		if registered {
			g.waiting[name]--
			g.nwait--
			registered = false
		}
	}
	defer unregister()
	for {
		others := g.nwait - g.waiting[name] // waiters for other models
		if !g.loading && g.current == name && others == 0 {
			return g.enterLocked(), nil
		}
		if !g.loading && g.active == 0 && g.current != name {
			g.loading = true
			g.mu.Unlock()
			err := g.load(ctx, name)
			g.mu.Lock()
			g.loading = false
			g.current = name
			if err != nil {
				g.current = "" // unknown (whisper-server may have exited)
			}
			g.notifyLocked()
			if err != nil {
				return nil, err
			}
			// Take the slot right away: the model was loaded for this request.
			return g.enterLocked(), nil
		}
		if !registered {
			g.waiting[name]++
			g.nwait++
			registered = true
		}
		ch := g.changed
		g.mu.Unlock()
		select {
		case <-ch:
			g.mu.Lock()
		case <-ctx.Done():
			g.mu.Lock()
			unregister()
			g.notifyLocked() // our waiting count no longer blocks others
			return nil, ctx.Err()
		}
	}
}

// enterLocked registers an active request and returns its release func.
func (g *gate) enterLocked() func() {
	g.active++
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.active--
			if g.active == 0 {
				g.notifyLocked()
			}
		})
	}
}
