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
	"crypto/sha256"
	"encoding/hex"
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
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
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
	apiTimeout   = 30 * time.Second
	loadTimeout  = 5 * time.Minute
	maxRedirects = 5
	// stallTimeout aborts a download that delivers no data for this long.
	stallTimeout     = 2 * time.Minute
	progressInterval = 500 * time.Millisecond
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
	maxSize   int64
	api       *http.Client
	dl        *http.Client
	log       *slog.Logger

	mu       sync.Mutex
	verified map[string]verifiedFile // file name -> last verified state
	files    map[string]*sync.Mutex  // per file name download lock

	gate gate
}

type verifiedFile struct {
	size    int64
	modTime time.Time
	sha256  string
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
	if err := os.MkdirAll(c.ModelsDir, 0o755); err != nil {
		return nil, fmt.Errorf("whispercpp: models_dir: %w", err)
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
	dlTransport := base
	if dlTransport == nil {
		dlTransport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: time.Minute,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	log := env.Logger
	if log == nil {
		log = slog.Default()
	}
	d := &Driver{
		base:      u,
		modelsDir: filepath.Clean(c.ModelsDir),
		serverDir: path.Clean(c.ServerModelsDir),
		maxSize:   c.MaxDownloadSize.Bytes(),
		api: &http.Client{Transport: apiTransport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		dl:       &http.Client{Transport: dlTransport, CheckRedirect: checkRedirect},
		log:      log,
		verified: map[string]verifiedFile{},
		files:    map[string]*sync.Mutex{},
	}
	d.gate.changed = make(chan struct{})
	d.gate.waiting = map[string]int{}
	d.gate.load = d.load
	return d, nil
}

// checkRedirect allows at most maxRedirects https redirects to Hugging Face
// hosts (huggingface.co, hf.co and its CDN subdomains such as
// us.aws.cdn.hf.co / cdn-lfs.hf.co). The original URL is validated with
// catalog.ValidateDownloadURL before the request; the sha256 check remains
// the integrity guarantee.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return fmt.Errorf("too many redirects (> %d)", maxRedirects)
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("redirect to non-https URL %s://%s refused", req.URL.Scheme, req.URL.Host)
	}
	if !redirectHostAllowed(req.URL.Hostname()) || req.URL.Port() != "" || req.URL.User != nil {
		return fmt.Errorf("redirect to host %q refused", req.URL.Host)
	}
	return nil
}

func redirectHostAllowed(h string) bool {
	h = strings.ToLower(h)
	return h == "huggingface.co" || h == "hf.co" || strings.HasSuffix(h, ".hf.co") || strings.HasSuffix(h, ".huggingface.co")
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// ProxyTarget implements drivers.Driver.
func (d *Driver) ProxyTarget() *url.URL { u := *d.base; return &u }

// AllowedPaths implements drivers.Driver.
func (d *Driver) AllowedPaths() []string { return append([]string(nil), allowedPaths...) }

// PermanentError marks failures that retrying cannot fix (checksum
// mismatch, invalid reference, file too large, HTTP 404/403).
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string   { return e.Err.Error() }
func (e *PermanentError) Unwrap() error   { return e.Err }
func (e *PermanentError) Permanent() bool { return true }

func permanent(format string, args ...any) error {
	return &PermanentError{Err: fmt.Errorf(format, args...)}
}

func fileRef(dep *drivers.Deployment) (*modelboxv1.FileModel, error) {
	ref := dep.GetModelRef().GetFile()
	if ref == nil {
		return nil, permanent("whispercpp: deployment %s has no file model reference", dep.GetId())
	}
	if err := catalog.ValidateFilename(ref.GetFilename()); err != nil {
		return nil, &PermanentError{Err: fmt.Errorf("whispercpp: %w", err)}
	}
	if err := catalog.ValidateDownloadURL(ref.GetUrl()); err != nil {
		return nil, &PermanentError{Err: fmt.Errorf("whispercpp: %w", err)}
	}
	if s := ref.GetSha256(); len(s) != 64 || strings.ToLower(s) != s {
		return nil, permanent("whispercpp: sha256 must be 64 lowercase hex characters")
	}
	if _, err := hex.DecodeString(ref.GetSha256()); err != nil {
		return nil, permanent("whispercpp: invalid sha256")
	}
	return ref, nil
}

func (d *Driver) fileLock(name string) *sync.Mutex {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.files[name]
	if !ok {
		m = &sync.Mutex{}
		d.files[name] = m
	}
	return m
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
		m := drivers.InstalledModel{Model: n, SizeBytes: fi.Size(), ModifiedAt: fi.ModTime()}
		d.mu.Lock()
		if v, ok := d.verified[n]; ok && v.size == fi.Size() && v.modTime.Equal(fi.ModTime()) {
			m.Digest = "sha256:" + v.sha256
		}
		d.mu.Unlock()
		out = append(out, m)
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
// sha256 is kept; otherwise the file is downloaded to a hidden temp file in
// models_dir while hashing, checked against sha256 and the size cap, synced
// and atomically renamed into place.
func (d *Driver) Ensure(ctx context.Context, dep *drivers.Deployment, progress drivers.ProgressFunc) error {
	ref, err := fileRef(dep)
	if err != nil {
		return err
	}
	name := ref.GetFilename()
	lk := d.fileLock(name)
	lk.Lock()
	defer lk.Unlock()

	target := filepath.Join(d.modelsDir, name)
	if ok, err := d.verifyExisting(ctx, target, name, ref.GetSha256()); err != nil {
		return err
	} else if ok {
		if progress != nil {
			if fi, err := os.Stat(target); err == nil {
				progress(fi.Size(), fi.Size())
			}
		}
		return nil
	}
	return d.download(ctx, ref, target, progress)
}

// verifyExisting reports whether target exists with the wanted hash. A
// file with different content is left in place (the download replaces it
// atomically).
func (d *Driver) verifyExisting(ctx context.Context, target, name, want string) (bool, error) {
	fi, err := os.Stat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("whispercpp: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return false, permanent("whispercpp: %s exists and is not a regular file", target)
	}
	d.mu.Lock()
	v, ok := d.verified[name]
	d.mu.Unlock()
	if ok && v.size == fi.Size() && v.modTime.Equal(fi.ModTime()) {
		return v.sha256 == want, nil
	}
	sum, err := hashFile(ctx, target)
	if err != nil {
		return false, fmt.Errorf("whispercpp: hash %s: %w", name, err)
	}
	d.mu.Lock()
	d.verified[name] = verifiedFile{size: fi.Size(), modTime: fi.ModTime(), sha256: sum}
	d.mu.Unlock()
	if sum != want {
		d.log.Warn("existing model file has unexpected sha256; downloading again", "file", name, "have", sum, "want", want)
	}
	return sum == want, nil
}

func hashFile(ctx context.Context, p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (d *Driver) download(ctx context.Context, ref *modelboxv1.FileModel, target string, progress drivers.ProgressFunc) (err error) {
	name := ref.GetFilename()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref.GetUrl(), nil)
	if err != nil {
		return permanent("whispercpp: %v", err)
	}
	req.Header.Set("User-Agent", "modelbox-node")
	resp, err := d.dl.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && strings.Contains(ue.Err.Error(), "refused") {
			return &PermanentError{Err: fmt.Errorf("whispercpp: download %s: %w", name, err)}
		}
		return fmt.Errorf("whispercpp: download %s: %w", name, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden ||
		resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusGone:
		return permanent("whispercpp: download %s: HTTP %d", name, resp.StatusCode)
	default:
		return fmt.Errorf("whispercpp: download %s: HTTP %d", name, resp.StatusCode)
	}
	total := resp.ContentLength
	if total > d.maxSize {
		return permanent("whispercpp: %s is %d bytes, exceeds max_download_size %d", name, total, d.maxSize)
	}
	if total < 0 {
		total = 0
	}

	f, err := os.CreateTemp(d.modelsDir, "."+name+".part-*")
	if err != nil {
		return fmt.Errorf("whispercpp: %w", err)
	}
	tmp := f.Name()
	defer func() {
		if f != nil {
			f.Close()
		}
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o644); err != nil {
		return fmt.Errorf("whispercpp: %w", err)
	}

	// Stall watchdog: cancel when no data arrives for stallTimeout.
	stall := time.AfterFunc(stallTimeout, func() { cancel(fmt.Errorf("no data for %s", stallTimeout)) })
	defer stall.Stop()

	h := sha256.New()
	buf := make([]byte, 256<<10)
	var done int64
	var last time.Time
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(stallTimeout)
			done += int64(n)
			if done > d.maxSize {
				return permanent("whispercpp: %s exceeds max_download_size %d", name, d.maxSize)
			}
			h.Write(buf[:n])
			if _, werr := f.Write(buf[:n]); werr != nil {
				return fmt.Errorf("whispercpp: write %s: %w", name, werr)
			}
			if progress != nil && time.Since(last) >= progressInterval {
				last = time.Now()
				progress(done, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
				return fmt.Errorf("whispercpp: download %s: %w", name, c)
			}
			return fmt.Errorf("whispercpp: download %s: %w", name, rerr)
		}
	}
	if total > 0 && done != total {
		return fmt.Errorf("whispercpp: download %s: got %d of %d bytes", name, done, total)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if sum != ref.GetSha256() {
		return permanent("whispercpp: sha256 mismatch for %s: expected %s, got %s", name, ref.GetSha256(), sum)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("whispercpp: %w", err)
	}
	if err := f.Close(); err != nil {
		f = nil
		return fmt.Errorf("whispercpp: %w", err)
	}
	f = nil
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("whispercpp: %w", err)
	}
	syncDir(d.modelsDir)
	if fi, err := os.Stat(target); err == nil {
		d.mu.Lock()
		d.verified[name] = verifiedFile{size: fi.Size(), modTime: fi.ModTime(), sha256: sum}
		d.mu.Unlock()
	}
	if progress != nil {
		progress(done, done)
	}
	d.log.Info("model downloaded", "file", name, "bytes", done)
	return nil
}

func syncDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		f.Close()
	}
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
		return &PermanentError{Err: fmt.Errorf("whispercpp: %w", err)}
	}
	lk := d.fileLock(name)
	lk.Lock()
	defer lk.Unlock()
	if err := os.Remove(filepath.Join(d.modelsDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("whispercpp: remove %s: %w", name, err)
	}
	d.mu.Lock()
	delete(d.verified, name)
	d.mu.Unlock()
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
