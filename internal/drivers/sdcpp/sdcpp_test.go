package sdcpp

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/filestore"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// fakeSD answers like sd-server (and huggingface.co).
type fakeSD struct {
	mu       sync.Mutex
	down     bool
	stale    bool // does not know new files until refreshed
	states   []string
	polls    int
	lost     bool
	refused  string
	body     map[string]any
	calls    []string
	canceled chan struct{}
	// extraRecipe is appended to the list of recipes.
	extraRecipe string
}

func (f *fakeSD) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "huggingface.co" && f.down {
		return nil, errors.New("connection refused")
	}
	rec := httptest.NewRecorder()
	f.serve(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, r.Context().Err()
}

func (f *fakeSD) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Host == "huggingface.co" {
		io.WriteString(w, r.URL.Path)
		return
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch p := r.URL.Path; {
	case p == "/sdcpp/v1/recipes":
		io.WriteString(w, `{"recipes":[
			{"id":"ref","slots":[{"id":"diffusion_model","required":true},{"id":"llm","required":true},{"id":"vae","required":false}],"effective_features":{"ref_images":true}},
			{"id":"img2img","slots":[{"id":"diffusion_model","required":true},{"id":"llm","required":true}],"effective_features":{"ref_images":false}}`+f.extraRecipe+`]}`)
	case p == "/sdcpp/v1/models/status":
		io.WriteString(w, `{"state":"empty"}`)
	case p == "/sdcpp/v1/models/refresh":
		f.stale = false
		io.WriteString(w, `{"errors":[]}`)
	case p == "/sdcpp/v1/img_gen", p == "/sdcpp/v1/dgl/jobs":
		if f.stale {
			http.Error(w, `{"code":"invalid_model_config","error":"unknown model"}`, http.StatusBadRequest)
			return
		}
		if f.refused != "" {
			http.Error(w, `{"error":"`+f.refused+`"}`, http.StatusBadRequest)
			return
		}
		f.body = nil
		json.NewDecoder(r.Body).Decode(&f.body)
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"j1","status":"queued"}`)
	case p == "/sdcpp/v1/jobs/j1/cancel":
		close(f.canceled)
		io.WriteString(w, `{}`)
	case p == "/sdcpp/v1/jobs/j1":
		if f.lost {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, f.states[min(f.polls, len(f.states)-1)])
		f.polls++
	default:
		http.NotFound(w, r)
	}
}

func newDriver(t *testing.T, f *fakeSD) (*Driver, string) {
	t.Helper()
	f.canceled = make(chan struct{})
	dir := t.TempDir()
	d, err := NewWithConfig(drivers.Env{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), HTTPClient: &http.Client{Transport: f}},
		Config{ModelsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	d.poll = time.Millisecond
	return d, dir
}

func dep(recipe string) *drivers.Deployment {
	file := func(role, name string) *modelboxv1.FileModel {
		p := "/x/resolve/1/" + name
		h := sha256.Sum256([]byte(p))
		return &modelboxv1.FileModel{Role: role, Filename: name, Url: "https://huggingface.co" + p, Sha256: hex.EncodeToString(h[:]), SizeBytes: int64(len(p))}
	}
	return &drivers.Deployment{Id: "d", Driver: Name, ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Files{Files: &modelboxv1.FileSet{
		Recipe: recipe, Files: []*modelboxv1.FileModel{file("diffusion_model", "m.gguf"), file("llm", "enc.gguf")}}}}}
}

func TestEnsureListRemove(t *testing.T) {
	f := &fakeSD{}
	d, dir := newDriver(t, f)
	ctx := context.Background()
	var done, total int64
	if err := d.Ensure(ctx, dep("ref"), func(a, b int64) { done, total = a, b }); err != nil {
		t.Fatal(err)
	}
	if done != total || total != int64(len("/x/resolve/1/m.gguf")+len("/x/resolve/1/enc.gguf")) {
		t.Errorf("progress %d of %d", done, total)
	}
	if _, err := os.Stat(filepath.Join(dir, "text_encoders", "enc.gguf")); err != nil {
		t.Error(err)
	}
	list, err := d.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list %v %v", list, err)
	}
	for _, m := range list {
		if m.Model != "text_encoders/enc.gguf" && m.Model != "diffusion_models/m.gguf" || m.Digest == "" {
			t.Errorf("listed %+v", m)
		}
	}
	part := dep("ref") // the agent leaves out shared files
	part.GetModelRef().GetFiles().Files = part.GetModelRef().GetFiles().Files[:1]
	if err := d.Remove(ctx, part); err != nil {
		t.Fatal(err)
	}
	if list, _ := d.List(ctx); len(list) != 1 || list[0].Model != "text_encoders/enc.gguf" {
		t.Errorf("after remove: %v", list)
	}
}

func TestEnsureChecksRecipeBeforeDownloading(t *testing.T) {
	missing := dep("ref")
	missing.GetModelRef().GetFiles().Files = missing.GetModelRef().GetFiles().Files[:1]
	extra := dep("img2img")
	extra.GetModelRef().GetFiles().Files[1].Role = "vae"
	for want, dp := range map[string]*drivers.Deployment{`no recipe "new"`: dep("new"), `needs a file with role "llm"`: missing, `no slot "vae"`: extra} {
		d, _ := newDriver(t, &fakeSD{})
		err := d.Ensure(context.Background(), dp, nil)
		var pe *filestore.PermanentError
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
		if l, _ := d.List(context.Background()); len(l) != 0 {
			t.Errorf("downloaded %v", l)
		}
	}
	// An unreachable server does not stop the download.
	d, _ := newDriver(t, &fakeSD{down: true})
	if err := d.Ensure(context.Background(), dep("new"), nil); err != nil {
		t.Error(err)
	}
}

const running = `{"id":"j1","status":"generating","progress":{"stage":"sampling","pass":1,"completed":%d,"total":4,"elapsed_ms":10}}`

func serve(t *testing.T, d *Driver, dp *drivers.Deployment, ctx context.Context, body string) (int, []imageapi.Event, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	d.ServeInference(rec, httptest.NewRequestWithContext(ctx, "POST", "/", strings.NewReader(body)), dp)
	if rec.Code != 200 {
		return rec.Code, nil, rec.Body.String()
	}
	var out []imageapi.Event
	sc := bufio.NewScanner(rec.Body)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var ev imageapi.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return 200, out, ""
}

func TestGenerate(t *testing.T) {
	f := &fakeSD{stale: true, states: []string{`{"id":"j1","status":"queued","progress":{"stage":"queued"}}`, fmt.Sprintf(running, 1), fmt.Sprintf(running, 1), fmt.Sprintf(running, 2),
		`{"id":"j1","status":"completed","progress":{"elapsed_ms":99},"result":{"output_format":"png","images":[{"b64_json":"QQ=="}]}}`}}
	d, _ := newDriver(t, f)
	code, evs, body := serve(t, d, dep("ref"), context.Background(), `{"op":"generate","prompt":"a cat","options":{"width":512,"steps":4,"vae_tiling":true}}`)
	if code != 200 || len(evs) != 4 {
		t.Fatalf("%d %s %+v", code, body, evs)
	}
	if evs[0].Status != "queued" || evs[2].Completed != 2 || evs[2].Total != 4 || evs[3].Status != "done" || evs[3].Images[0] != "QQ==" {
		t.Errorf("events %+v", evs)
	}
	b, _ := json.Marshal(f.body)
	for _, want := range []string{`"recipe":"ref"`, `"diffusion_model":"diffusion_models/m.gguf"`, `"llm":"text_encoders/enc.gguf"`, `"sample_steps":4`,
		`"vae_tiling_params":{"enabled":true}`, `"embed_image_metadata":false`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
	if strings.Contains(string(b), "strength") || strings.Contains(string(b), "init_image") {
		t.Errorf("edit parameters in %s", b)
	}
	if l, _ := d.Loaded(context.Background()); len(l) != 1 || l[0].Model != "m.gguf+enc.gguf" || l[0].ExpiresAt.IsZero() {
		t.Errorf("loaded %+v", l)
	}
}

func TestEditInputs(t *testing.T) {
	done := []string{`{"id":"j1","status":"completed","result":{"images":[{"b64_json":"QQ=="}]}}`}
	for _, c := range []struct{ recipe, body, want, not string }{
		{"ref", `{"op":"edit","prompt":"x","images":["A","B"],"options":{}}`, `"ref_images":["A","B"]`, "init_image"},
		{"ref", `{"op":"edit","prompt":"x","images":["A"],"mask":"M","options":{}}`, `"init_image":"A","mask_image":"M"`, "nothing"},
		{"img2img", `{"op":"edit","prompt":"x","images":["A"],"options":{"strength":0.4}}`, `"strength":0.4`, "ref_images"},
	} {
		f := &fakeSD{states: done}
		d, _ := newDriver(t, f)
		if code, _, msg := serve(t, d, dep(c.recipe), context.Background(), c.body); code != 200 {
			t.Errorf("%s: %d %s", c.body, code, msg)
			continue
		}
		b, _ := json.Marshal(f.body)
		if !strings.Contains(strings.ReplaceAll(string(b), `"height":null,`, ""), c.want) || strings.Contains(string(b), c.not) {
			t.Errorf("%s: sent %s", c.body, b)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		name, body string
		f          *fakeSD
		code       int
		want       string
	}{
		{"unknown field", `{"op":"generate","prompt":"x","lora":[],"options":{}}`, &fakeSD{}, 400, "lora"},
		{"unknown option", `{"op":"generate","prompt":"x","options":{"hires":{}}}`, &fakeSD{}, 400, "hires"},
		{"unknown operation", `{"op":"dgl","prompt":"x","options":{}}`, &fakeSD{}, 400, "dgl"},
		{"no prompt", `{"op":"generate","options":{}}`, &fakeSD{}, 400, "prompt"},
		{"no image", `{"op":"edit","prompt":"x","options":{}}`, &fakeSD{}, 400, "image is required"},
		{"two images", `{"op":"edit","prompt":"x","images":["A","B"],"options":{}}`, &fakeSD{}, 200, ""},
		{"refused", `{"op":"generate","prompt":"x","options":{}}`, &fakeSD{refused: "bad size"}, 400, "bad size"},
		{"down", `{"op":"generate","prompt":"x","options":{}}`, &fakeSD{down: true}, 502, "upstream_unavailable"},
		{"edit while down", `{"op":"edit","prompt":"x","images":["A"],"options":{}}`, &fakeSD{down: true}, 502, "upstream_unavailable"},
	} {
		if c.f.states == nil {
			c.f.states = []string{`{"id":"j1","status":"completed","result":{"images":[{"b64_json":"QQ=="}]}}`}
		}
		d, _ := newDriver(t, c.f)
		if code, _, body := serve(t, d, dep("ref"), context.Background(), c.body); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
	}
}

func TestJobEnds(t *testing.T) {
	// The server was restarted (killed) during the job.
	d, _ := newDriver(t, &fakeSD{lost: true})
	_, evs, _ := serve(t, d, dep("ref"), context.Background(), `{"op":"generate","prompt":"x","options":{}}`)
	if len(evs) != 1 || evs[0].Status != "failed" || !strings.Contains(evs[0].Error, "memory") {
		t.Errorf("lost job: %+v", evs)
	}
	d, _ = newDriver(t, &fakeSD{states: []string{`{"id":"j1","status":"failed","error":{"code":"generation_failed","message":"no luck"}}`}})
	if _, evs, _ = serve(t, d, dep("ref"), context.Background(), `{"op":"generate","prompt":"x","options":{}}`); len(evs) != 1 || evs[0].Error != "no luck" {
		t.Errorf("failed job: %+v", evs)
	}
	// The caller disconnects: the job is cancelled.
	f := &fakeSD{states: []string{fmt.Sprintf(running, 1)}}
	d, _ = newDriver(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	serve(t, d, dep("ref"), ctx, `{"op":"generate","prompt":"x","options":{}}`)
	select {
	case <-f.canceled:
	case <-time.After(5 * time.Second):
		t.Error("job not cancelled")
	}
}
