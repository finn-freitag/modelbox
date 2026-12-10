package node

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/ollama"
	"github.com/finn-freitag/modelbox/internal/drivers/whispercpp"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

type mapLookup map[string]struct {
	spec  *modelboxv1.Deployment
	ready bool
}

func (m mapLookup) Lookup(id string) (*modelboxv1.Deployment, bool, bool) {
	e, ok := m[id]
	return e.spec, e.ready, ok
}

type upstreamRecorder struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
	loads    []string
	canceled chan struct{}
}

func (u *upstreamRecorder) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/load", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.loads = append(u.loads, r.FormValue("model"))
		u.mu.Unlock()
		fmt.Fprint(w, "Load was successful!")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.requests = append(u.requests, r.Clone(context.Background()))
		u.bodies = append(u.bodies, body)
		u.mu.Unlock()
		switch r.Header.Get("X-Test") {
		case "stream":
			w.Header().Set("Content-Type", "application/x-ndjson")
			fl := w.(http.Flusher)
			fmt.Fprintln(w, `{"n":1}`)
			fl.Flush()
			select {
			case <-r.Context().Done():
				close(u.canceled)
				return
			case <-time.After(5 * time.Second):
			}
			fmt.Fprintln(w, `{"n":2}`)
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		default:
			w.Header().Set("Set-Cookie", "x=y")
			fmt.Fprint(w, `{"ok":true}`)
		}
	})
	return mux
}

type proxyHarness struct {
	srv *httptest.Server
	up  *upstreamRecorder
}

func newProxyHarness(t *testing.T, maxBody int64, timeout time.Duration) *proxyHarness {
	t.Helper()
	up := &upstreamRecorder{canceled: make(chan struct{})}
	backend := httptest.NewServer(up.handler())
	t.Cleanup(backend.Close)
	od, err := ollama.NewWithConfig(drivers.Env{}, ollama.Config{URL: backend.URL})
	if err != nil {
		t.Fatal(err)
	}
	wd, err := whispercpp.NewWithConfig(drivers.Env{}, whispercpp.Config{URL: backend.URL, ModelsDir: t.TempDir(), ServerModelsDir: "/models/whisper"})
	if err != nil {
		t.Fatal(err)
	}
	ol := func(id, name string) *modelboxv1.Deployment {
		return &modelboxv1.Deployment{Id: id, Driver: "ollama", ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Ollama{Ollama: &modelboxv1.OllamaModel{Name: name}}}}
	}
	lookup := mapLookup{
		"dep-chat":     {ol("dep-chat", "qwen3:0.6b"), true},
		"dep-pending":  {ol("dep-pending", "qwen3:4b"), false},
		"dep-whisper": {&modelboxv1.Deployment{Id: "dep-whisper", Driver: "whispercpp", ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{
			File: &modelboxv1.FileModel{Url: "https://huggingface.co/x/ggml-tiny.bin", Sha256: strings.Repeat("a", 64), Filename: "ggml-tiny.bin"}}}}, true},
	}
	p := NewProxy(slog.New(slog.NewTextHandler(io.Discard, nil)), lookup,
		map[string]drivers.Driver{"ollama": od, "whispercpp": wd}, maxBody, timeout, nil)
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return &proxyHarness{srv: srv, up: up}
}

func (h *proxyHarness) do(t *testing.T, method, path, dep, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	if dep != "" {
		req.Header.Set(DeploymentHeader, dep)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

const chatBody = `{"model":"qwen3:0.6b","messages":[{"role":"user","content":"hi"}]}`

func TestProxyForwardsAllowedRequest(t *testing.T) {
	h := newProxyHarness(t, 1<<20, time.Minute)
	resp, body := h.do(t, "POST", "/d/ollama/api/chat?evil=1", "dep-chat", chatBody, map[string]string{
		"Authorization": "Bearer mbx_secret", "Cookie": "s=1", "X-Api-Key": "k", "X-Modelbox-Other": "x", "Content-Type": "application/json",
	})
	if resp.StatusCode != 200 || body != `{"ok":true}` {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Error("Set-Cookie forwarded to client")
	}
	if len(h.up.requests) != 1 {
		t.Fatalf("upstream requests = %d", len(h.up.requests))
	}
	r := h.up.requests[0]
	if r.URL.Path != "/api/chat" || r.URL.RawQuery != "" {
		t.Errorf("upstream URL = %s", r.URL)
	}
	for _, k := range []string{"Authorization", "Cookie", "X-Api-Key", DeploymentHeader, "X-Modelbox-Other"} {
		if r.Header.Get(k) != "" {
			t.Errorf("header %s forwarded", k)
		}
	}
	if string(h.up.bodies[0]) != chatBody || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("body/content type altered: %q %q", h.up.bodies[0], r.Header.Get("Content-Type"))
	}
}

func TestProxyRejections(t *testing.T) {
	h := newProxyHarness(t, 1<<10, time.Minute)
	cases := []struct {
		name, method, path, dep, body string
		status                        int
		code                          string
		hdr                           map[string]string
	}{
		{"get", "GET", "/d/ollama/api/chat", "dep-chat", "", 405, "method_not_allowed", nil},
		{"root", "POST", "/", "dep-chat", chatBody, 404, "not_found", nil},
		{"no driver path", "POST", "/d/ollama", "dep-chat", chatBody, 404, "not_found", nil},
		{"unknown driver", "POST", "/d/vllm/v1/chat/completions", "dep-chat", chatBody, 404, "unknown_driver", nil},
		{"pull", "POST", "/d/ollama/api/pull", "dep-chat", chatBody, 404, "path_not_allowed", nil},
		{"delete", "POST", "/d/ollama/api/delete", "dep-chat", chatBody, 404, "path_not_allowed", nil},
		{"tags", "POST", "/d/ollama/api/tags", "dep-chat", chatBody, 404, "path_not_allowed", nil},
		{"traversal", "POST", "/d/ollama/api/chat/../pull", "dep-chat", chatBody, 404, "path_not_allowed", nil},
		{"encoded traversal", "POST", "/d/ollama/api/chat/%2e%2e/pull", "dep-chat", chatBody, 404, "path_not_allowed", nil},
		{"trailing slash", "POST", "/d/ollama/api/chat/", "dep-chat", chatBody, 404, "path_not_allowed", nil},
		{"whisper load", "POST", "/d/whispercpp/load", "dep-whisper", "", 404, "path_not_allowed", nil},
		{"no header", "POST", "/d/ollama/api/chat", "", chatBody, 400, "deployment_header_missing", nil},
		{"bad header", "POST", "/d/ollama/api/chat", "../x", chatBody, 400, "deployment_header_missing", nil},
		{"unknown deployment", "POST", "/d/ollama/api/chat", "nope", chatBody, 404, "deployment_not_found", nil},
		{"driver mismatch", "POST", "/d/whispercpp/inference", "dep-chat", chatBody, 400, "driver_mismatch", nil},
		{"not ready", "POST", "/d/ollama/api/chat", "dep-pending", `{"model":"qwen3:4b"}`, 503, "deployment_not_ready", nil},
		{"other model", "POST", "/d/ollama/api/chat", "dep-chat", `{"model":"llama3.2:3b"}`, 403, "model_not_allowed", nil},
		{"smuggled model", "POST", "/d/ollama/api/generate", "dep-chat", `{"model":"qwen3:0.6b","Model":"llama3.2:3b"}`, 400, "invalid_request", nil},
		{"no model", "POST", "/d/ollama/api/embed", "dep-chat", `{"input":"x"}`, 400, "invalid_request", nil},
		{"too large", "POST", "/d/ollama/api/chat", "dep-chat", `{"model":"qwen3:0.6b","p":"` + strings.Repeat("x", 2000) + `"}`, 413, "body_too_large", nil},
		{"gzip", "POST", "/d/ollama/api/chat", "dep-chat", chatBody, 415, "unsupported_encoding", map[string]string{"Content-Encoding": "gzip"}},
		{"upgrade", "POST", "/d/ollama/api/chat", "dep-chat", chatBody, 400, "upgrade_not_allowed", map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}},
	}
	for _, c := range cases {
		resp, body := h.do(t, c.method, c.path, c.dep, c.body, c.hdr)
		if resp.StatusCode != c.status || !strings.Contains(body, `"code":"`+c.code+`"`) {
			t.Errorf("%s: status %d body %s, want %d %s", c.name, resp.StatusCode, body, c.status, c.code)
		}
	}
	if n := len(h.up.requests); n != 0 {
		t.Fatalf("%d rejected requests reached upstream: %v", n, h.up.requests[0].URL)
	}
}

func TestProxyDuplicateDeploymentHeader(t *testing.T) {
	h := newProxyHarness(t, 1<<20, time.Minute)
	req, _ := http.NewRequest("POST", h.srv.URL+"/d/ollama/api/chat", strings.NewReader(chatBody))
	req.Header.Add(DeploymentHeader, "dep-chat")
	req.Header.Add(DeploymentHeader, "dep-pending")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestProxyStreamsAndCancelsOnDisconnect(t *testing.T) {
	h := newProxyHarness(t, 1<<20, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", h.srv.URL+"/d/ollama/api/chat", strings.NewReader(chatBody))
	req.Header.Set(DeploymentHeader, "dep-chat")
	req.Header.Set("X-Test", "stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "{\"n\":1}\n" {
		t.Fatalf("first chunk not streamed: %q %v", line, err)
	}
	cancel() // client disconnects mid-stream
	select {
	case <-h.up.canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request not cancelled after client disconnect")
	}
}

func TestProxyTimeout(t *testing.T) {
	h := newProxyHarness(t, 1<<20, 100*time.Millisecond)
	resp, body := h.do(t, "POST", "/d/ollama/api/chat", "dep-chat", chatBody, map[string]string{"X-Test": "slow"})
	if resp.StatusCode != 504 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

func TestProxyWhisperLoadsModelAndStreamsBody(t *testing.T) {
	h := newProxyHarness(t, 64<<10, time.Minute)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "a.wav")
	fw.Write(bytes.Repeat([]byte{1}, 1000))
	mw.WriteField("response_format", "json")
	mw.Close()
	resp, body := h.do(t, "POST", "/d/whispercpp/inference", "dep-whisper", buf.String(), map[string]string{"Content-Type": mw.FormDataContentType()})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if len(h.up.loads) != 1 || h.up.loads[0] != "/models/whisper/ggml-tiny.bin" {
		t.Fatalf("loads = %v", h.up.loads)
	}
	if h.up.requests[0].URL.Path != "/inference" || !bytes.Equal(h.up.bodies[0], buf.Bytes()) {
		t.Fatal("inference request altered")
	}
	// Second request: model already loaded.
	h.do(t, "POST", "/d/whispercpp/inference", "dep-whisper", buf.String(), map[string]string{"Content-Type": mw.FormDataContentType()})
	if len(h.up.loads) != 1 {
		t.Fatalf("model reloaded: %v", h.up.loads)
	}
	// Streamed body over the limit (chunked, no Content-Length).
	pr, pw := io.Pipe()
	go func() {
		pw.Write(bytes.Repeat([]byte("x"), 100<<10))
		pw.Close()
	}()
	req, _ := http.NewRequest("POST", h.srv.URL+"/d/whispercpp/inference", pr)
	req.Header.Set(DeploymentHeader, "dep-whisper")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 413 {
		t.Fatalf("oversized streamed body: status %d", r2.StatusCode)
	}
}
