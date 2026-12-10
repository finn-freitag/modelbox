// Package ollama implements the modelbox driver for an Ollama server.
//
// The driver only talks to the Ollama management API (/api/pull,
// /api/delete, /api/tags, /api/ps, /api/version); inference requests are
// proxied by the node agent to ProxyTarget, restricted to AllowedPaths.
//
// node.yaml section:
//
//	drivers:
//	  ollama:
//	    url: http://ollama:11434   # default
//	    warm_up: false             # load the model once after Ensure
//
// Digest verification: when the deployment carries a digest, it is compared
// with the digest /api/tags reports for the model after the pull. For
// manifest lists (e.g. gemma4) this is the digest of the platform child
// manifest Ollama actually stored, which is what templates record. The
// model is never pulled as name@digest.
package ollama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
	"gopkg.in/yaml.v3"
)

// Name is the registry name of this driver.
const Name = "ollama"

// DefaultURL is the backend URL used when the config does not set one.
const DefaultURL = "http://ollama:11434"

// apiTimeout bounds every non-streaming management call.
const apiTimeout = 30 * time.Second

// maxAPIResponse caps JSON responses of management calls.
const maxAPIResponse = 16 << 20

// allowedPaths are the inference endpoints reachable through the node proxy
// (ARCHITECTURE.md section 1). Management endpoints are never listed.
var allowedPaths = []string{
	"/api/chat",
	"/api/generate",
	"/api/embed",
	"/api/show",
	"/v1/chat/completions",
	"/v1/completions",
	"/v1/embeddings",
}

// Capabilities served by an Ollama backend.
var capabilities = []string{"chat", "completion", "vision", "embeddings", "ocr", "tools"}

func init() { drivers.Register(Name, New) }

// Config is the node.yaml section of the driver.
type Config struct {
	// URL of the Ollama server (default DefaultURL).
	URL string `yaml:"url"`
	// WarmUp loads the model into memory once after a successful Ensure
	// (with the deployment's load params). Failures are only logged.
	WarmUp bool `yaml:"warm_up"`
}

// Driver is the Ollama driver. It is safe for concurrent use.
type Driver struct {
	base   *url.URL
	hc     *http.Client
	log    *slog.Logger
	warmUp bool

	// pulls serializes concurrent pulls of the same model.
	mu    sync.Mutex
	pulls map[string]*sync.Mutex
}

// New is the drivers.Factory of the Ollama driver.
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
	u, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("ollama: invalid url %q", c.URL)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("ollama: url %q must not contain credentials, query or fragment", c.URL)
	}
	hc := env.HTTPClient
	if hc == nil {
		hc = &http.Client{Transport: defaultTransport()}
	}
	// Never follow redirects from the backend: it has no reason to send
	// any, and following them could leave the internal network.
	hc = &http.Client{Transport: hc.Transport, Jar: nil, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	log := env.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Driver{base: u, hc: hc, log: log, warmUp: c.WarmUp, pulls: map[string]*sync.Mutex{}}, nil
}

func defaultTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 nil, // backends are on the internal network
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// ProxyTarget implements drivers.Driver.
func (d *Driver) ProxyTarget() *url.URL { u := *d.base; return &u }

// AllowedPaths implements drivers.Driver.
func (d *Driver) AllowedPaths() []string { return append([]string(nil), allowedPaths...) }

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

// PermanentError marks failures that retrying cannot fix (digest
// mismatch, invalid model name, model not found in the registry). The node
// agent detects it through the Permanent method.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string   { return e.Err.Error() }
func (e *PermanentError) Unwrap() error   { return e.Err }
func (e *PermanentError) Permanent() bool { return true }

func permanent(format string, args ...any) error {
	return &PermanentError{Err: fmt.Errorf(format, args...)}
}

// apiError is a non-2xx answer of the Ollama API.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("ollama: HTTP %d", e.Status)
	}
	return fmt.Sprintf("ollama: HTTP %d: %s", e.Status, e.Message)
}

// ---------------------------------------------------------------------------
// Names and digests
// ---------------------------------------------------------------------------

// NormalizeName returns the canonical short form Ollama uses in /api/tags:
// lowercase, without "registry.ollama.ai/" and "library/" prefixes, with
// ":latest" appended when no tag is given. Two names refer to the same
// model iff their normalized forms are equal.
func NormalizeName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "registry.ollama.ai/")
	n = strings.TrimPrefix(n, "library/")
	slash := strings.LastIndexByte(n, '/')
	if !strings.Contains(n[slash+1:], ":") {
		n += ":latest"
	}
	return n
}

// NormalizeDigest returns the lowercase hex part of a digest given as
// "sha256:<hex>" or bare hex ("" stays "").
func NormalizeDigest(digest string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(digest)), "sha256:")
}

func ollamaRef(dep *drivers.Deployment) (*modelboxv1.OllamaModel, error) {
	ref := dep.GetModelRef().GetOllama()
	if ref == nil {
		return nil, permanent("ollama: deployment %s has no ollama model reference", dep.GetId())
	}
	if err := catalog.ValidateOllamaName(ref.GetName()); err != nil {
		return nil, &PermanentError{Err: fmt.Errorf("ollama: %w", err)}
	}
	if dg := ref.GetDigest(); dg != "" && len(NormalizeDigest(dg)) != 64 {
		return nil, permanent("ollama: invalid digest %q", dg)
	}
	return ref, nil
}

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

func (d *Driver) endpoint(path string) string { return d.base.String() + path }

// call performs a JSON request (body may be nil) and decodes the JSON
// answer into out (may be nil). It applies apiTimeout.
func (d *Driver) call(ctx context.Context, method, path string, body, out any) error {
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
	req, err := http.NewRequestWithContext(ctx, method, d.endpoint(path), rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.hc.Do(req)
	if err != nil {
		return fmt.Errorf("ollama: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return readAPIError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIResponse))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIResponse)).Decode(out); err != nil {
		return fmt.Errorf("ollama: %s %s: decode: %w", method, path, err)
	}
	return nil
}

func readAPIError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var e struct {
		Error string `json:"error"`
	}
	msg := strings.TrimSpace(string(b))
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	if len(msg) > 512 {
		msg = msg[:512]
	}
	return &apiError{Status: resp.StatusCode, Message: msg}
}

// ---------------------------------------------------------------------------
// Probe / List / Loaded
// ---------------------------------------------------------------------------

// Probe implements drivers.Driver: /api/version for the version, /api/tags
// as health check (it touches the model store).
func (d *Driver) Probe(ctx context.Context) (drivers.DriverInfo, error) {
	info := drivers.DriverInfo{Name: Name, Capabilities: append([]string(nil), capabilities...)}
	var v struct {
		Version string `json:"version"`
	}
	if err := d.call(ctx, http.MethodGet, "/api/version", nil, &v); err != nil {
		info.Message = err.Error()
		return info, nil
	}
	info.Version = v.Version
	if _, err := d.List(ctx); err != nil {
		info.Message = err.Error()
		return info, nil
	}
	info.Healthy = true
	return info, nil
}

type tagsResponse struct {
	Models []struct {
		Name       string    `json:"name"`
		Model      string    `json:"model"`
		ModifiedAt time.Time `json:"modified_at"`
		Size       int64     `json:"size"`
		Digest     string    `json:"digest"`
	} `json:"models"`
}

// List implements drivers.Driver (GET /api/tags). Digests are returned as
// "sha256:<hex>".
func (d *Driver) List(ctx context.Context) ([]drivers.InstalledModel, error) {
	var r tagsResponse
	if err := d.call(ctx, http.MethodGet, "/api/tags", nil, &r); err != nil {
		return nil, err
	}
	out := make([]drivers.InstalledModel, 0, len(r.Models))
	for _, m := range r.Models {
		name := m.Model
		if name == "" {
			name = m.Name
		}
		dg := NormalizeDigest(m.Digest)
		if dg != "" {
			dg = "sha256:" + dg
		}
		out = append(out, drivers.InstalledModel{Model: name, Digest: dg, SizeBytes: m.Size, ModifiedAt: m.ModifiedAt})
	}
	return out, nil
}

// Loaded implements drivers.Driver (GET /api/ps).
func (d *Driver) Loaded(ctx context.Context) ([]drivers.LoadedModel, error) {
	var r struct {
		Models []struct {
			Name      string    `json:"name"`
			Model     string    `json:"model"`
			Size      int64     `json:"size"`
			SizeVRAM  int64     `json:"size_vram"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"models"`
	}
	if err := d.call(ctx, http.MethodGet, "/api/ps", nil, &r); err != nil {
		return nil, err
	}
	out := make([]drivers.LoadedModel, 0, len(r.Models))
	for _, m := range r.Models {
		name := m.Model
		if name == "" {
			name = m.Name
		}
		lm := drivers.LoadedModel{Model: name, SizeBytes: m.Size, VRAMBytes: m.SizeVRAM}
		// Ollama reports far-future dates for keep_alive -1.
		if !m.ExpiresAt.IsZero() && m.ExpiresAt.Before(time.Now().AddDate(50, 0, 0)) {
			lm.ExpiresAt = m.ExpiresAt
		}
		out = append(out, lm)
	}
	return out, nil
}

// find returns the installed model matching name.
func (d *Driver) find(ctx context.Context, name string) (*drivers.InstalledModel, error) {
	list, err := d.List(ctx)
	if err != nil {
		return nil, err
	}
	want := NormalizeName(name)
	for i := range list {
		if NormalizeName(list[i].Model) == want {
			return &list[i], nil
		}
	}
	return nil, nil
}

// ---------------------------------------------------------------------------
// Ensure / Remove
// ---------------------------------------------------------------------------

func (d *Driver) pullLock(name string) *sync.Mutex {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.pulls[name]
	if !ok {
		m = &sync.Mutex{}
		d.pulls[name] = m
	}
	return m
}

// Ensure implements drivers.Driver: if the model is present with the
// expected digest nothing is downloaded; otherwise it is pulled via the
// streaming /api/pull endpoint and verified afterwards.
func (d *Driver) Ensure(ctx context.Context, dep *drivers.Deployment, progress drivers.ProgressFunc) error {
	ref, err := ollamaRef(dep)
	if err != nil {
		return err
	}
	name := NormalizeName(ref.GetName())
	lk := d.pullLock(name)
	lk.Lock()
	defer lk.Unlock()

	want := NormalizeDigest(ref.GetDigest())
	have, err := d.find(ctx, name)
	if err != nil {
		return err
	}
	if have == nil || (want != "" && NormalizeDigest(have.Digest) != want) {
		if err := d.pull(ctx, ref.GetName(), progress); err != nil {
			return err
		}
		if have, err = d.find(ctx, name); err != nil {
			return err
		}
		if have == nil {
			return fmt.Errorf("ollama: model %s not listed after successful pull", ref.GetName())
		}
		if want != "" && NormalizeDigest(have.Digest) != want {
			return permanent("ollama: digest mismatch for %s: expected sha256:%s, registry delivered %s (tag changed upstream? update the template digest)",
				ref.GetName(), want, have.Digest)
		}
	}
	if progress != nil && have.SizeBytes > 0 {
		progress(have.SizeBytes, have.SizeBytes)
	}
	if d.warmUp {
		if err := d.warm(ctx, dep); err != nil {
			d.log.Warn("warm-up failed", "model", ref.GetName(), "err", err)
		}
	}
	return nil
}

// pullEvent is one NDJSON line of /api/pull.
type pullEvent struct {
	Status    string `json:"status"`
	Digest    string `json:"digest"`
	Total     int64  `json:"total"`
	Completed int64  `json:"completed"`
	Error     string `json:"error"`
}

// progressInterval throttles progress callbacks.
const progressInterval = 500 * time.Millisecond

// pull streams /api/pull. The stream body has no timeout; ctx cancels it.
func (d *Driver) pull(ctx context.Context, name string, progress drivers.ProgressFunc) error {
	body, _ := json.Marshal(map[string]any{"model": name, "stream": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint("/api/pull"), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.hc.Do(req)
	if err != nil {
		return fmt.Errorf("ollama: pull %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		err := readAPIError(resp)
		var ae *apiError
		if errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Status == http.StatusBadRequest) {
			return &PermanentError{Err: fmt.Errorf("ollama: pull %s: %w", name, err)}
		}
		return fmt.Errorf("ollama: pull %s: %w", name, err)
	}

	type layer struct{ total, completed int64 }
	layers := map[string]*layer{}
	var order []string
	var last time.Time
	report := func(force bool) {
		if progress == nil {
			return
		}
		if !force && time.Since(last) < progressInterval {
			return
		}
		last = time.Now()
		var done, total int64
		for _, k := range order {
			done += layers[k].completed
			total += layers[k].total
		}
		progress(done, total)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	success := false
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev pullEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("ollama: pull %s: bad progress line: %w", name, err)
		}
		if ev.Error != "" {
			if isPermanentPullError(ev.Error) {
				return permanent("ollama: pull %s: %s", name, ev.Error)
			}
			return fmt.Errorf("ollama: pull %s: %s", name, ev.Error)
		}
		if ev.Digest != "" && ev.Total > 0 {
			l, ok := layers[ev.Digest]
			if !ok {
				l = &layer{}
				layers[ev.Digest] = l
				order = append(order, ev.Digest)
			}
			l.total = ev.Total
			if ev.Completed > l.completed {
				l.completed = min(ev.Completed, ev.Total)
			}
			report(false)
		}
		if ev.Status == "success" {
			success = true
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ollama: pull %s: %w", name, err)
	}
	if !success {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ollama: pull %s: stream ended without success", name)
	}
	report(true)
	return nil
}

// isPermanentPullError recognizes registry answers retrying cannot fix.
func isPermanentPullError(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "file does not exist") || strings.Contains(m, "not found") ||
		strings.Contains(m, "invalid model name") || strings.Contains(m, "requires a newer version")
}

// Remove implements drivers.Driver (DELETE /api/delete). A missing model is
// not an error.
func (d *Driver) Remove(ctx context.Context, dep *drivers.Deployment) error {
	ref, err := ollamaRef(dep)
	if err != nil {
		return err
	}
	lk := d.pullLock(NormalizeName(ref.GetName()))
	lk.Lock()
	defer lk.Unlock()
	err = d.call(ctx, http.MethodDelete, "/api/delete", map[string]string{"model": ref.GetName()}, nil)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// warm loads the model with the deployment's load params (an empty
// /api/generate or /api/embed request).
func (d *Driver) warm(ctx context.Context, dep *drivers.Deployment) error {
	ref := dep.GetModelRef().GetOllama()
	req := map[string]any{"model": ref.GetName()}
	lp := dep.GetLoadParams()
	if lp == nil {
		lp = &modelboxv1.LoadParams{}
	}
	opts := map[string]any{}
	if lp.NumCtx != nil {
		opts["num_ctx"] = lp.GetNumCtx()
	}
	if lp.NumGpu != nil {
		opts["num_gpu"] = lp.GetNumGpu()
	}
	if lp.NumThread != nil {
		opts["num_thread"] = lp.GetNumThread()
	}
	if lp.NumBatch != nil {
		opts["num_batch"] = lp.GetNumBatch()
	}
	if lp.UseMmap != nil {
		opts["use_mmap"] = lp.GetUseMmap()
	}
	if lp.MainGpu != nil {
		opts["main_gpu"] = lp.GetMainGpu()
	}
	if len(opts) > 0 {
		req["options"] = opts
	}
	if lp.KeepAlive != nil {
		req["keep_alive"] = lp.GetKeepAlive()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	b, _ := json.Marshal(req)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint("/api/generate"), bytes.NewReader(b))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := d.hc.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		err := readAPIError(resp)
		// Embedding-only models do not support generate; load via embed.
		if strings.Contains(strings.ToLower(err.Error()), "does not support generate") {
			delete(req, "options")
			req["input"] = []string{}
			if e := d.call(ctx, http.MethodPost, "/api/embed", req, nil); e != nil {
				return e
			}
			return nil
		}
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIResponse))
	return nil
}
