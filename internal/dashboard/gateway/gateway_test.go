package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

func f(v float64) *float64 { return &v }

func testDeployment() *store.Deployment {
	return &store.Deployment{ID: "d", Slug: "m", Driver: "ollama",
		Template: catalog.Template{Driver: "ollama", Capabilities: []catalog.Capability{catalog.CapChat},
			Defaults: options.Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": "30m"},
			Limits:   options.Limits{"num_ctx": {Max: f(32768)}}},
		Defaults: options.Values{"temperature": 0.2},
		Limits:   options.Limits{"num_ctx": {Max: f(16384)}, "seed": {Fixed: true}},
	}
}

func TestMergeOptions(t *testing.T) {
	d := testDeployment()
	node := &store.Node{Limits: store.Limits{CPUThreads: 4}}

	placed, err := mergeFor(d, node, options.ApplyChat, options.Values{"top_k": 20})
	if err != nil {
		t.Fatal(err)
	}
	o := placed[options.PlacementOptions]
	if o["temperature"] != 0.2 || o["num_ctx"] != int64(8192) || o["top_k"] != int64(20) {
		t.Errorf("merge result %v", o)
	}
	if o["num_thread"] != int64(4) {
		t.Errorf("node ceiling not injected: num_thread=%v", o["num_thread"])
	}
	if placed[options.PlacementRequest]["keep_alive"] == nil {
		t.Error("keep_alive must be a top-level request field")
	}

	cases := []struct {
		name   string
		kind   string
		req    options.Values
		option string
	}{
		{"deployment-level option", options.ApplyChat, options.Values{"num_ctx": 4096}, "num_ctx"},
		{"above schema bound", options.ApplyChat, options.Values{"temperature": 9, "num_ctx": 8192}, "temperature"},
		{"above node ceiling", options.ApplyChat, options.Values{"num_thread": 8}, "num_thread"},
		{"fixed option", options.ApplyChat, options.Values{"seed": 3}, "seed"},
		{"unknown option", options.ApplyChat, options.Values{"bogus": 1}, "bogus"},
		{"wrong type", options.ApplyChat, options.Values{"temperature": "hot"}, "temperature"},
		{"not applicable to endpoint", options.ApplyChat, options.Values{"dimensions": 64}, "dimensions"},
	}
	for _, c := range cases {
		_, err := mergeFor(d, node, c.kind, c.req)
		var e *apierr.Error
		if !errors.As(err, &e) || e.Code != apierr.InvalidOption {
			t.Errorf("%s: want invalid_option, got %v", c.name, err)
			continue
		}
		if e.Details["option"] != c.option {
			t.Errorf("%s: option detail %v, want %s", c.name, e.Details["option"], c.option)
		}
	}
	// M4: deployment-level options per request only where adjustable, and
	// then within the node-derived num_ctx ceiling.
	if _, err := mergeFor(d, node, options.ApplyChat, options.Values{"num_ctx": 4096}); err == nil {
		t.Error("num_ctx accepted per request without adjustable")
	}
	if _, err := mergeFor(d, node, options.ApplyChat, options.Values{"keep_alive": -1}); err == nil {
		t.Error("keep_alive -1 accepted per request")
	}
	adj := testDeployment()
	adj.Limits = options.Limits{"num_ctx": {Max: f(32768), Adjustable: true}, "keep_alive": {Adjustable: true}}
	adj.Template.Requirements.RAM = 1 << 30
	small := &store.Node{Hardware: store.Hardware{RAMBytes: 4 << 30}}
	ceiling := (3 << 30) / core.BytesPerContextToken // 24576
	if _, err := mergeFor(adj, small, options.ApplyChat, options.Values{"num_ctx": ceiling}); err != nil {
		t.Errorf("num_ctx at the node ceiling: %v", err)
	}
	if _, err := mergeFor(adj, small, options.ApplyChat, options.Values{"num_ctx": ceiling + 1}); err == nil {
		t.Error("num_ctx above the node-derived ceiling accepted")
	}
	if _, err := mergeFor(adj, small, options.ApplyChat, options.Values{"keep_alive": "-1s"}); err == nil {
		t.Error("negative keep_alive accepted on an adjustable deployment")
	}
	if p, err := mergeFor(adj, small, options.ApplyChat, options.Values{"keep_alive": "1m"}); err != nil || p[options.PlacementRequest]["keep_alive"] != "1m" {
		t.Errorf("adjustable keep_alive: %v %v", p, err)
	}

	// Unknown option lists allowed ones.
	_, err = mergeFor(d, node, options.ApplyChat, options.Values{"bogus": 1})
	var e *apierr.Error
	errors.As(err, &e)
	if _, ok := e.Details["allowed"]; !ok {
		t.Error("unknown option error must list allowed options")
	}
	// Embed endpoint drops chat-only defaults (temperature).
	placed, err = mergeFor(d, node, options.ApplyEmbed, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := placed[options.PlacementOptions]["temperature"]; ok {
		t.Error("temperature must not be sent to /api/embed")
	}
}

func TestTranslateMessages(t *testing.T) {
	raw := `[
	 {"role":"developer","content":"be brief"},
	 {"role":"user","content":[{"type":"text","text":"what is"},{"type":"text","text":"this?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]},
	 {"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}}]},
	 {"role":"tool","tool_call_id":"call_1","content":"42"}]`
	var in []openAIMessage
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	out, images, err := translateMessages(in, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !images || out[0].Role != "system" || out[1].Content != "what is\nthis?" || len(out[1].Images) != 1 {
		t.Fatalf("bad translation %+v", out)
	}
	if string(out[2].ToolCalls[0].Function.Arguments) != `{"q":"x"}` || out[3].ToolName != "lookup" {
		t.Fatalf("tool call translation %+v %+v", out[2], out[3])
	}
	for _, bad := range []string{
		`[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]`,
		`[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:text/plain;base64,aGk="}}]}]`,
		`[{"role":"wizard","content":"x"}]`,
	} {
		var in []openAIMessage
		_ = json.Unmarshal([]byte(bad), &in)
		if _, _, err := translateMessages(in, 1<<20); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// Size limit.
	in = []openAIMessage{{Role: "user", Content: json.RawMessage(`[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + strings.Repeat("A", 4000) + `"}}]`)}}
	if _, _, err := translateMessages(in, 1000); err == nil {
		t.Error("image size limit not enforced")
	}
}

func TestRequestOptions(t *testing.T) {
	var r OpenAIChatRequest
	_ = json.Unmarshal([]byte(`{"temperature":0.1,"max_tokens":50,"max_completion_tokens":60,"stop":"END","reasoning_effort":"low",
		"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":{"type":"object"}}},"options":{"temperature":0.3,"num_ctx":2048}}`), &r)
	o, err := r.requestOptions()
	if err != nil {
		t.Fatal(err)
	}
	if o["temperature"] != 0.3 || o["num_predict"] != int64(60) || o["think"] != "low" || o["num_ctx"] != float64(2048) {
		t.Errorf("options %v", o)
	}
	if fm, ok := o["format"].(map[string]any); !ok || fm["type"] != "object" {
		t.Errorf("format %v", o["format"])
	}
	if s, _ := o["stop"].([]any); len(s) != 1 || s[0] != "END" {
		t.Errorf("stop %v", o["stop"])
	}
}

// ---------------------------------------------------------------- streaming

func ndjson(lines ...string) io.Reader { return strings.NewReader(strings.Join(lines, "\n") + "\n") }

func sseEvents(body string) []string {
	var out []string
	for _, ev := range strings.Split(body, "\n\n") {
		if ev = strings.TrimSpace(ev); ev != "" {
			out = append(out, ev)
		}
	}
	return out
}

func TestStreamOpenAIChat(t *testing.T) {
	src := ndjson(
		`{"model":"x","message":{"role":"assistant","content":"Hel"},"done":false}`,
		`{"model":"x","message":{"role":"assistant","content":"lo","thinking":"hmm"},"done":false}`,
		`{"model":"x","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"f","arguments":{"a":1}}}]},"done":false}`,
		`{"model":"x","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":7,"eval_count":3}`,
	)
	rec := httptest.NewRecorder()
	pt, ct, err := streamOpenAIChat(context.Background(), rec, src, openAIStreamMeta{ID: "chatcmpl-1", Model: "m", Created: 1, IncludeUsage: true}, 0)
	if err != nil || pt != 7 || ct != 3 {
		t.Fatalf("err=%v pt=%d ct=%d", err, pt, ct)
	}
	if rec.Header().Get("Content-Type") != "text/event-stream" || rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Error("SSE headers missing")
	}
	evs := sseEvents(rec.Body.String())
	if evs[len(evs)-1] != "data: [DONE]" {
		t.Fatalf("no [DONE]: %v", evs)
	}
	var chunks []map[string]any
	for _, e := range evs[:len(evs)-1] {
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(e, "data: ")), &m); err != nil {
			t.Fatalf("bad event %q", e)
		}
		chunks = append(chunks, m)
	}
	delta := func(i int) map[string]any {
		return chunks[i]["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	}
	if delta(0)["role"] != "assistant" || delta(1)["content"] != "Hel" || delta(2)["reasoning"] != "hmm" {
		t.Errorf("deltas wrong: %v", chunks[:3])
	}
	tc := delta(3)["tool_calls"].([]any)[0].(map[string]any)
	if tc["function"].(map[string]any)["arguments"] != `{"a":1}` || tc["index"].(float64) != 0 {
		t.Errorf("tool call %v", tc)
	}
	fin := chunks[4]["choices"].([]any)[0].(map[string]any)
	if fin["finish_reason"] != "tool_calls" {
		t.Errorf("finish_reason %v", fin["finish_reason"])
	}
	u := chunks[5]["usage"].(map[string]any)
	if u["total_tokens"].(float64) != 10 || len(chunks[5]["choices"].([]any)) != 0 {
		t.Errorf("usage chunk %v", chunks[5])
	}
}

func TestStreamOpenAIChatErrors(t *testing.T) {
	cases := []struct {
		name string
		src  io.Reader
		want string
	}{
		{"error mid-stream", ndjson(`{"message":{"content":"a"},"done":false}`, `{"error":"model runner crashed"}`), "model runner crashed"},
		{"truncated", ndjson(`{"message":{"content":"a"},"done":false}`), "before completion"},
		{"garbage", ndjson(`{"message":{"content":"a"},"done":false}`, `not json`), "stream failed"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		_, _, err := streamOpenAIChat(context.Background(), rec, c.src, openAIStreamMeta{ID: "x", Model: "m"}, 0)
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		evs := sseEvents(rec.Body.String())
		last := evs[len(evs)-1]
		if !strings.Contains(last, `"error"`) || !strings.Contains(last, c.want) || strings.Contains(rec.Body.String(), "[DONE]") {
			t.Errorf("%s: last event %q", c.name, last)
		}
		// Content before the error was delivered.
		if !strings.Contains(rec.Body.String(), `"content":"a"`) {
			t.Errorf("%s: partial content lost", c.name)
		}
	}
}

// blockingReader blocks until closed, like an upstream body waiting for tokens.
type blockingReader struct{ closed chan struct{} }

func (b *blockingReader) Read(p []byte) (int, error) { <-b.closed; return 0, io.ErrClosedPipe }

func TestStreamClientCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	br := &blockingReader{closed: make(chan struct{})}
	rec := httptest.NewRecorder()
	done := make(chan error, 1)
	go func() {
		_, _, err := streamOpenAIChat(ctx, rec, br, openAIStreamMeta{ID: "x", Model: "m"}, 10*time.Millisecond)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("want context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not stop after client cancel")
	}
	close(br.closed) // in production the cancelled upstream request closes the body
	if !strings.Contains(rec.Body.String(), ": ping") {
		t.Error("no keep-alive comment sent while waiting")
	}
	if strings.Contains(rec.Body.String(), `"error"`) {
		t.Error("no error event should be written to a client that went away")
	}
}

func TestStreamNative(t *testing.T) {
	rec := httptest.NewRecorder()
	pt, ct, err := streamNative(context.Background(), rec, ndjson(
		`{"message":{"role":"assistant","content":"hi"},"done":false}`,
		`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"length","prompt_eval_count":2,"eval_count":5,"total_duration":1000000}`,
	), "m", true)
	if err != nil || pt != 2 || ct != 5 {
		t.Fatalf("err=%v", err)
	}
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	var last map[string]any
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
	if last["done"] != true || last["done_reason"] != "length" || last["usage"].(map[string]any)["total_tokens"].(float64) != 7 {
		t.Errorf("final line %v", last)
	}
	rec = httptest.NewRecorder()
	_, _, err = streamNative(context.Background(), rec, ndjson(`{"error":"boom"}`), "m", false)
	if err == nil || !strings.Contains(rec.Body.String(), `"code":"upstream_error"`) {
		t.Errorf("native error line missing: %q", rec.Body.String())
	}
}

func TestOCRPrompt(t *testing.T) {
	m := coreModel(testDeployment())
	m.D.Template.SystemPrompt = "Text Recognition:"
	if p, err := OCRPrompt(m, ""); err != nil || p != "Text Recognition:" {
		t.Errorf("fixed prompt: %q %v", p, err)
	}
	if _, err := OCRPrompt(m, "translate it"); err == nil {
		t.Error("custom prompt must be rejected for fixed-prompt templates")
	}
	m.D.Template.SystemPrompt = ""
	if p, _ := OCRPrompt(m, ""); p != DefaultOCRPrompt {
		t.Errorf("default prompt %q", p)
	}
	if p, _ := OCRPrompt(m, "only numbers"); p != "only numbers" {
		t.Errorf("custom prompt %q", p)
	}
}

func coreModel(d *store.Deployment) core.Model { return core.Model{D: d} }

// Info: node-supplied transcription content types are allowlisted.
func TestTranscriptContentType(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "application/json",
		"application/json":            "application/json",
		"text/plain; charset=utf-8":   "text/plain; charset=utf-8",
		"text/vtt":                    "text/vtt; charset=utf-8",
		"application/x-subrip":        "application/x-subrip; charset=utf-8",
		"text/html":                   "text/plain; charset=utf-8",
		"image/svg+xml":               "text/plain; charset=utf-8",
		"text/html; charset=\"broken": "text/plain; charset=utf-8",
	} {
		if got := transcriptContentType(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestErrorCode(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{apierr.New(apierr.UpstreamError, "x"), "upstream_error"},
		{fmt.Errorf("wrapped: %w", apierr.New(apierr.Unavailable, "x")), "unavailable"},
		{context.DeadlineExceeded, "upstream_timeout"},
		{fmt.Errorf("read: %w", context.Canceled), ClientCanceled},
		{errors.New("boom"), "internal"},
	}
	for _, c := range cases {
		if got := ErrorCode(c.err); got != c.want {
			t.Errorf("ErrorCode(%v) = %q, want %q", c.err, got, c.want)
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if got := ErrorCode(ctxErr(ctx)); got != "upstream_timeout" {
		t.Errorf("ctxErr(deadline) code = %q", got)
	}
	if ctxErr(context.Background()) != nil {
		t.Error("ctxErr(live) != nil")
	}
}
