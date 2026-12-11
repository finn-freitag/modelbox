package ollama

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/finn-freitag/modelbox/internal/drivers"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

const (
	digestA = "sha256:9077fe9d2ae1a4a41a868836b56b8163731a8fe16621397028c2c76f838c6907"
	digestB = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

// fakeOllama is a minimal stateful Ollama API.
type fakeOllama struct {
	mu        sync.Mutex
	models    map[string]string // normalized name -> bare hex digest
	pullTo    string            // digest a pull installs
	pullError string
	pulls     int
	deletes   []string
}

func (f *fakeOllama) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"0.40.21"}`)
	})
	mux.HandleFunc("GET /api/tags", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var ms []map[string]any
		for n, d := range f.models {
			// /api/tags reports bare hex digests.
			ms = append(ms, map[string]any{"name": n, "model": n, "digest": d, "size": 1000, "modified_at": "2026-12-01T10:00:00Z"})
		}
		json.NewEncoder(w).Encode(map[string]any{"models": ms})
	})
	mux.HandleFunc("GET /api/ps", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models":[{"name":"smollm2:135m","model":"smollm2:135m","size":300,"size_vram":100,"expires_at":"2026-12-10T10:00:00Z"},
		{"name":"x:latest","model":"x:latest","size":1,"size_vram":0,"expires_at":"2318-01-01T00:00:00Z"}]}`)
	})
	mux.HandleFunc("POST /api/pull", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Stream {
			t.Errorf("bad pull request: %v %+v", err, req)
		}
		if strings.Contains(req.Model, "@") {
			t.Errorf("must not pull by digest: %s", req.Model)
		}
		f.mu.Lock()
		f.pulls++
		pullErr := f.pullError
		f.mu.Unlock()
		fl := w.(http.Flusher)
		lines := []string{`{"status":"pulling manifest"}`}
		for _, c := range []int{0, 50, 100} {
			lines = append(lines, fmt.Sprintf(`{"status":"pulling aaa","digest":"sha256:aaa","total":100,"completed":%d}`, c))
		}
		lines = append(lines, `{"status":"pulling bbb","digest":"sha256:bbb","total":20,"completed":20}`)
		if pullErr != "" {
			lines = append(lines, fmt.Sprintf(`{"error":%q}`, pullErr))
		} else {
			lines = append(lines, `{"status":"verifying sha256 digest"}`, `{"status":"writing manifest"}`, `{"status":"success"}`)
		}
		for _, l := range lines {
			fmt.Fprintln(w, l)
			fl.Flush()
		}
		if pullErr == "" {
			f.mu.Lock()
			f.models[NormalizeName(req.Model)] = NormalizeDigest(f.pullTo)
			f.mu.Unlock()
		}
	})
	mux.HandleFunc("DELETE /api/delete", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.deletes = append(f.deletes, req.Model)
		n := NormalizeName(req.Model)
		if _, ok := f.models[n]; !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, `{"error":"model '%s' not found"}`, req.Model)
			return
		}
		delete(f.models, n)
	})
	return mux
}

func newTest(t *testing.T, f *fakeOllama) *Driver {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	d, err := NewWithConfig(drivers.Env{}, Config{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func dep(name, digest string) *drivers.Deployment {
	return &modelboxv1.Deployment{Id: "d1", Driver: Name, ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Ollama{
		Ollama: &modelboxv1.OllamaModel{Name: name, Digest: digest}}}}
}

func TestEnsurePullsWithProgressAndVerifies(t *testing.T) {
	f := &fakeOllama{models: map[string]string{}, pullTo: digestA}
	d := newTest(t, f)
	var last [2]int64
	calls := 0
	err := d.Ensure(context.Background(), dep("smollm2:135m", digestA), func(done, total int64) {
		calls++
		last = [2]int64{done, total}
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.pulls != 1 || calls == 0 {
		t.Fatalf("pulls=%d progress calls=%d", f.pulls, calls)
	}
	if last[0] != last[1] || last[1] == 0 {
		t.Fatalf("final progress %v", last)
	}
	// Idempotent: present with matching digest -> no pull.
	if err := d.Ensure(context.Background(), dep("smollm2:135m", digestA), nil); err != nil {
		t.Fatal(err)
	}
	if f.pulls != 1 {
		t.Fatalf("second Ensure pulled again (%d)", f.pulls)
	}
}

func TestEnsureAggregatesLayerProgress(t *testing.T) {
	f := &fakeOllama{models: map[string]string{}, pullTo: digestA}
	d := newTest(t, f)
	var max int64
	var total int64
	err := d.Ensure(context.Background(), dep("smollm2:135m", ""), func(done, tot int64) {
		if done > max {
			max = done
		}
		total = tot
	})
	if err != nil {
		t.Fatal(err)
	}
	// Last pull report covers both layers (120); then Ensure reports size.
	if max < 120 && total != 1000 {
		t.Fatalf("progress max=%d total=%d", max, total)
	}
}

func TestEnsureDigestMismatchIsPermanent(t *testing.T) {
	f := &fakeOllama{models: map[string]string{}, pullTo: digestB}
	d := newTest(t, f)
	err := d.Ensure(context.Background(), dep("smollm2:135m", digestA), nil)
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("err = %v", err)
	}
	var p interface{ Permanent() bool }
	if !errors.As(err, &p) || !p.Permanent() {
		t.Fatalf("mismatch must be permanent: %T", err)
	}
}

func TestEnsureRepullsOnStaleDigest(t *testing.T) {
	f := &fakeOllama{models: map[string]string{"smollm2:135m": NormalizeDigest(digestB)}, pullTo: digestA}
	d := newTest(t, f)
	if err := d.Ensure(context.Background(), dep("smollm2:135m", digestA), nil); err != nil {
		t.Fatal(err)
	}
	if f.pulls != 1 {
		t.Fatalf("pulls = %d", f.pulls)
	}
}

func TestEnsurePullErrors(t *testing.T) {
	f := &fakeOllama{models: map[string]string{}, pullError: "pull model manifest: file does not exist"}
	d := newTest(t, f)
	err := d.Ensure(context.Background(), dep("nope:1b", ""), nil)
	var p interface{ Permanent() bool }
	if err == nil || !errors.As(err, &p) {
		t.Fatalf("want permanent error, got %v", err)
	}
	f.pullError = "connection reset"
	err = d.Ensure(context.Background(), dep("nope:1b", ""), nil)
	if err == nil || errors.As(err, &p) {
		t.Fatalf("want transient error, got %v", err)
	}
	if err := d.Ensure(context.Background(), dep("Bad Name", ""), nil); !errors.As(err, &p) {
		t.Fatalf("invalid name must be permanent: %v", err)
	}
}

func TestRemoveAndListLoaded(t *testing.T) {
	f := &fakeOllama{models: map[string]string{"nomic-embed-text:latest": NormalizeDigest(digestA)}}
	d := newTest(t, f)
	list, err := d.List(context.Background())
	if err != nil || len(list) != 1 || list[0].Digest != digestA {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := d.Remove(context.Background(), dep("nomic-embed-text", "")); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(context.Background(), dep("nomic-embed-text", "")); err != nil {
		t.Fatalf("missing model must not be an error: %v", err)
	}
	loaded, err := d.Loaded(context.Background())
	if err != nil || len(loaded) != 2 || loaded[0].VRAMBytes != 100 || loaded[0].ExpiresAt.IsZero() || !loaded[1].ExpiresAt.IsZero() {
		t.Fatalf("loaded = %+v, %v", loaded, err)
	}
	info, err := d.Probe(context.Background())
	if err != nil || !info.Healthy || info.Version != "0.40.21" {
		t.Fatalf("probe = %+v, %v", info, err)
	}
}

func TestProbeUnreachable(t *testing.T) {
	d, _ := NewWithConfig(drivers.Env{}, Config{URL: "http://127.0.0.1:1"})
	info, err := d.Probe(context.Background())
	if err != nil || info.Healthy || info.Message == "" {
		t.Fatalf("probe = %+v, %v", info, err)
	}
}

func TestAllowedPathsExcludeManagement(t *testing.T) {
	d, _ := NewWithConfig(drivers.Env{}, Config{})
	for _, p := range d.AllowedPaths() {
		for _, bad := range []string{"pull", "delete", "create", "copy", "push", "blobs"} {
			if strings.Contains(p, bad) {
				t.Fatalf("management path %s allowed", p)
			}
		}
	}
	if len(d.AllowedPaths()) != 3 {
		t.Fatalf("paths = %v", d.AllowedPaths())
	}
}

func TestNormalizeName(t *testing.T) {
	cases := map[string]string{
		"qwen3":                              "qwen3:latest",
		"qwen3:0.6b":                         "qwen3:0.6b",
		"library/qwen3:0.6b":                 "qwen3:0.6b",
		"registry.ollama.ai/library/qwen3":   "qwen3:latest",
		"user/m":                             "user/m:latest",
		"hf.co/Unsloth/Qwen3-4B-GGUF:Q4_K_M": "hf.co/unsloth/qwen3-4b-gguf:q4_k_m",
		"hf.co/u/r":                          "hf.co/u/r:latest",
	}
	for in, want := range cases {
		if got := NormalizeName(in); got != want {
			t.Errorf("NormalizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateRequestBody(t *testing.T) {
	d, _ := NewWithConfig(drivers.Env{}, Config{})
	dp := dep("qwen3:0.6b", "")
	ok := []string{
		`{"model":"qwen3:0.6b","messages":[]}`,
		`{"model":"library/qwen3:0.6b","prompt":"x","options":{"model":"ignored-nested"}}`,
		`{"messages":[{"role":"user","content":"{\"model\":\"x\"}"}],"model":"qwen3:0.6b"}`,
		`{"model":"qwen3:0.6b","name":"qwen3:0.6b"}`,
		` {"model":"qwen3:0.6b"} ` + "\n",
		`{"model":"qwen3:0.6b"}`,
	}
	for _, b := range ok {
		if err := d.ValidateRequestBody(dp, "/api/chat", []byte(b)); err != nil {
			t.Errorf("%s: unexpected error %v", b, err)
		}
	}
	bad := []string{
		``,
		`[]`,
		`{"model":"other:1b"}`,
		`{"prompt":"no model"}`,
		`{"model":"qwen3:0.6b","model":"other"}`,
		`{"model":"qwen3:0.6b","Model":"other"}`,
		`{"MODEL":"qwen3:0.6b"}`,
		`{"model":"qwen3:0.6b","name":"other"}`,
		`{"model":"qwen3:0.6b","NAME":"x"}`,
		`{"model":123}`,
		`{"model":"qwen3:0.6b"}{"model":"other"}`,
		`{"model":"qwen3:0.6b"`,
		`{"model":"qwen3"}`, // qwen3:latest != qwen3:0.6b
	}
	for _, b := range bad {
		if err := d.ValidateRequestBody(dp, "/api/chat", []byte(b)); err == nil {
			t.Errorf("%s: expected error", b)
		}
	}
	if err := d.ValidateRequestBody(dp, "/api/chat", []byte(`{"model":"other"}`)); !errors.Is(err, ErrModelMismatch) {
		t.Errorf("want ErrModelMismatch, got %v", err)
	}
}

func TestWarmUpWithoutLoadParams(t *testing.T) {
	f := &fakeOllama{models: map[string]string{}, pullTo: digestA}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	d, _ := NewWithConfig(drivers.Env{}, Config{URL: srv.URL, WarmUp: true})
	// /api/generate is unknown to the fake (404): warm-up errors are only logged.
	if err := d.Ensure(context.Background(), dep("smollm2:135m", digestA), nil); err != nil {
		t.Fatal(err)
	}
}
