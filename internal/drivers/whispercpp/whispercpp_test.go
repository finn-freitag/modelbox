package whispercpp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// handlerTransport serves every request from h (any host), so tests can
// use real https URLs on allowlisted hosts.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

var modelData = bytes.Repeat([]byte("whisper-model-"), 100000) // 1.4 MB

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type fakeWorld struct {
	mu        sync.Mutex
	downloads int
	loads     []string
	loadDelay time.Duration
	loadFail  bool
	hosts     []string
}

func (f *fakeWorld) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hosts = append(f.hosts, r.URL.Host)
	f.mu.Unlock()
	switch {
	case r.URL.Host == "huggingface.co" && strings.HasSuffix(r.URL.Path, "/redirect.bin"):
		http.Redirect(w, r, "https://us.aws.cdn.hf.co/blob/x", http.StatusFound)
	case r.URL.Host == "huggingface.co" && strings.HasSuffix(r.URL.Path, "/evil.bin"):
		http.Redirect(w, r, "https://evil.example.com/x", http.StatusFound)
	case r.URL.Host == "huggingface.co" && strings.HasSuffix(r.URL.Path, "/http.bin"):
		http.Redirect(w, r, "http://cdn.hf.co/x", http.StatusFound)
	case r.URL.Host == "huggingface.co" && strings.HasSuffix(r.URL.Path, "/loop.bin"):
		http.Redirect(w, r, r.URL.String(), http.StatusFound)
	case r.URL.Host == "huggingface.co" && strings.HasSuffix(r.URL.Path, "/missing.bin"):
		http.NotFound(w, r)
	case r.URL.Host == "huggingface.co" || r.URL.Host == "us.aws.cdn.hf.co":
		f.mu.Lock()
		f.downloads++
		f.mu.Unlock()
		w.Header().Set("Content-Length", fmt.Sprint(len(modelData)))
		w.Write(modelData)
	case r.URL.Host == "whisper:8080" && r.URL.Path == "/health":
		fmt.Fprint(w, `{"status":"ok"}`)
	case r.URL.Host == "whisper:8080" && r.URL.Path == "/load":
		m := r.FormValue("model")
		if d := f.loadDelay; d > 0 {
			time.Sleep(d)
		}
		f.mu.Lock()
		f.loads = append(f.loads, m)
		fail := f.loadFail
		f.mu.Unlock()
		if fail {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, "Load was successful!")
	default:
		http.Error(w, "unexpected "+r.URL.String(), http.StatusTeapot)
	}
}

func newTest(t *testing.T, f *fakeWorld) (*Driver, string) {
	t.Helper()
	dir := t.TempDir()
	d, err := NewWithConfig(drivers.Env{HTTPClient: &http.Client{Transport: handlerTransport{f}}},
		Config{ModelsDir: dir, ServerModelsDir: "/srv/models", MaxDownloadSize: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return d, dir
}

func dep(id, file, sha string) *drivers.Deployment {
	return &modelboxv1.Deployment{Id: id, Driver: Name, ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{
		File: &modelboxv1.FileModel{Url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/abc/" + file, Sha256: sha, Filename: file}}}}
}

func isPermanent(err error) bool {
	var p interface{ Permanent() bool }
	return errors.As(err, &p) && p.Permanent()
}

func TestEnsureDownloadsVerifiesAndIsIdempotent(t *testing.T) {
	f := &fakeWorld{}
	d, dir := newTest(t, f)
	var last [2]int64
	if err := d.Ensure(context.Background(), dep("a", "ggml-tiny.bin", sum(modelData)), func(done, total int64) { last = [2]int64{done, total} }); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "ggml-tiny.bin"))
	if err != nil || !bytes.Equal(got, modelData) {
		t.Fatalf("file content wrong: %v", err)
	}
	if last[0] != int64(len(modelData)) || last[1] != int64(len(modelData)) {
		t.Fatalf("progress %v", last)
	}
	if err := d.Ensure(context.Background(), dep("b", "ggml-tiny.bin", sum(modelData)), nil); err != nil {
		t.Fatal(err)
	}
	if f.downloads != 1 {
		t.Fatalf("downloads = %d", f.downloads)
	}
	// A fresh driver re-hashes the existing file instead of downloading.
	d2, err := NewWithConfig(drivers.Env{HTTPClient: &http.Client{Transport: handlerTransport{f}}}, Config{ModelsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := d2.Ensure(context.Background(), dep("b", "ggml-tiny.bin", sum(modelData)), nil); err != nil || f.downloads != 1 {
		t.Fatalf("err=%v downloads=%d", err, f.downloads)
	}
	list, err := d2.List(context.Background())
	if err != nil || len(list) != 1 || list[0].Digest != "sha256:"+sum(modelData) {
		t.Fatalf("list = %+v %v", list, err)
	}
}

func TestEnsureChecksumMismatch(t *testing.T) {
	f := &fakeWorld{}
	d, dir := newTest(t, f)
	err := d.Ensure(context.Background(), dep("a", "ggml-x.bin", strings.Repeat("0", 64)), nil)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") || !isPermanent(err) {
		t.Fatalf("err = %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("temp file left behind: %v", entries)
	}
}

func TestEnsureReplacesCorruptFile(t *testing.T) {
	f := &fakeWorld{}
	d, dir := newTest(t, f)
	os.WriteFile(filepath.Join(dir, "ggml-tiny.bin"), []byte("corrupt"), 0o644)
	if err := d.Ensure(context.Background(), dep("a", "ggml-tiny.bin", sum(modelData)), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "ggml-tiny.bin")); !bytes.Equal(got, modelData) {
		t.Fatal("file not replaced")
	}
}

func TestEnsureRedirects(t *testing.T) {
	f := &fakeWorld{}
	d, _ := newTest(t, f)
	if err := d.Ensure(context.Background(), dep("a", "redirect.bin", sum(modelData)), nil); err != nil {
		t.Fatalf("CDN redirect must work: %v", err)
	}
	for _, file := range []string{"evil.bin", "http.bin", "loop.bin"} {
		err := d.Ensure(context.Background(), dep("a", file, sum(modelData)), nil)
		if err == nil {
			t.Fatalf("%s: redirect must be refused", file)
		}
	}
	if err := d.Ensure(context.Background(), dep("a", "missing.bin", sum(modelData)), nil); !isPermanent(err) {
		t.Fatalf("404 must be permanent: %v", err)
	}
	for _, h := range f.hosts {
		if h == "evil.example.com" || h == "cdn.hf.co" {
			t.Fatalf("contacted %s", h)
		}
	}
}

func TestEnsureRejectsBadRefs(t *testing.T) {
	d, _ := newTest(t, &fakeWorld{})
	bad := []*drivers.Deployment{
		dep("a", "../x.bin", sum(modelData)),
		dep("a", "x.txt", sum(modelData)),
		dep("a", "x.bin", "abc"),
	}
	u := dep("a", "x.bin", sum(modelData))
	u.GetModelRef().GetFile().Url = "https://example.com/x.bin"
	bad = append(bad, u)
	for _, b := range bad {
		if err := d.Ensure(context.Background(), b, nil); !isPermanent(err) {
			t.Errorf("%v: want permanent error, got %v", b.GetModelRef(), err)
		}
	}
}

func TestEnsureSizeCap(t *testing.T) {
	f := &fakeWorld{}
	dir := t.TempDir()
	d, err := NewWithConfig(drivers.Env{HTTPClient: &http.Client{Transport: handlerTransport{f}}}, Config{ModelsDir: dir, MaxDownloadSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Ensure(context.Background(), dep("a", "big.bin", sum(modelData)), nil); !isPermanent(err) || !strings.Contains(err.Error(), "max_download_size") {
		t.Fatalf("err = %v", err)
	}
}

func TestRemoveAndLoadGate(t *testing.T) {
	f := &fakeWorld{}
	d, dir := newTest(t, f)
	a := dep("a", "ggml-a.bin", sum(modelData))
	b := dep("b", "ggml-b.bin", sum(modelData))
	for _, x := range []*drivers.Deployment{a, b} {
		if err := d.Ensure(context.Background(), x, nil); err != nil {
			t.Fatal(err)
		}
	}
	rel, err := d.AcquireInference(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	rel2, err := d.AcquireInference(context.Background(), a) // same model: no reload, concurrent
	if err != nil {
		t.Fatal(err)
	}
	if len(f.loads) != 1 || f.loads[0] != "/srv/models/ggml-a.bin" {
		t.Fatalf("loads = %v", f.loads)
	}
	// Switch to b must wait for both a requests.
	got := make(chan error, 1)
	go func() {
		r, err := d.AcquireInference(context.Background(), b)
		if r != nil {
			defer r()
		}
		got <- err
	}()
	select {
	case <-got:
		t.Fatal("switch did not wait for active requests")
	case <-time.After(50 * time.Millisecond):
	}
	// A new request for a waits behind the pending switch (no starvation).
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	if _, err := d.AcquireInference(ctx, a); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("new request for a should wait for the switch: %v", err)
	}
	cancel()
	rel()
	rel()
	rel2()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if len(f.loads) != 2 || f.loads[1] != "/srv/models/ggml-b.bin" {
		t.Fatalf("loads = %v", f.loads)
	}
	loaded, _ := d.Loaded(context.Background())
	if len(loaded) != 1 || loaded[0].Model != "ggml-b.bin" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if err := d.Remove(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(context.Background(), a); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ggml-a.bin")); !os.IsNotExist(err) {
		t.Fatal("file not removed")
	}
	info, _ := d.Probe(context.Background())
	if !info.Healthy {
		t.Fatalf("probe = %+v", info)
	}
}

func TestGateConcurrentSwitching(t *testing.T) {
	f := &fakeWorld{loadDelay: time.Millisecond}
	d, _ := newTest(t, f)
	deps := []*drivers.Deployment{dep("a", "ggml-a.bin", sum(modelData)), dep("b", "ggml-b.bin", sum(modelData)), dep("c", "ggml-c.bin", sum(modelData))}
	var inUse sync.Map // model -> count
	var bad atomic.Bool
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := deps[i%3]
			rel, err := d.AcquireInference(context.Background(), x)
			if err != nil {
				t.Error(err)
				return
			}
			name := x.GetModelRef().GetFile().GetFilename()
			if d.gate.Current() != name {
				bad.Store(true)
			}
			v, _ := inUse.LoadOrStore("n", new(atomic.Int32))
			v.(*atomic.Int32).Add(1)
			time.Sleep(time.Millisecond)
			if d.gate.Current() != name {
				bad.Store(true)
			}
			v.(*atomic.Int32).Add(-1)
			rel()
		}()
	}
	wg.Wait()
	if bad.Load() {
		t.Fatal("model switched while a request was active")
	}
}

func TestGateLoadFailure(t *testing.T) {
	f := &fakeWorld{loadFail: true}
	d, _ := newTest(t, f)
	if _, err := d.AcquireInference(context.Background(), dep("a", "ggml-a.bin", sum(modelData))); err == nil {
		t.Fatal("want error")
	}
	if d.gate.Current() != "" {
		t.Fatal("current must be unknown after failed load")
	}
	f.loadFail = false
	rel, err := d.AcquireInference(context.Background(), dep("a", "ggml-a.bin", sum(modelData)))
	if err != nil {
		t.Fatal(err)
	}
	rel()

}

// whisper-server only starts after the first model file exists, so an
// unreachable server with an empty models dir must count as healthy (the
// dashboard schedules nothing on unhealthy drivers), but not once models exist.
func TestProbeIdleWithoutModels(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens there now
	dir := t.TempDir()
	d, err := NewWithConfig(drivers.Env{}, Config{URL: "http://" + addr, ModelsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	info, _ := d.Probe(context.Background())
	if !info.Healthy || !strings.Contains(info.Message, "idle") {
		t.Fatalf("empty models dir: probe = %+v", info)
	}
	if err := os.WriteFile(filepath.Join(dir, "ggml-tiny.bin"), modelData, 0o600); err != nil {
		t.Fatal(err)
	}
	info, _ = d.Probe(context.Background())
	if info.Healthy {
		t.Fatalf("model present, server down: probe = %+v", info)
	}
}
