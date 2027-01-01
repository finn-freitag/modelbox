package rembg

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/filestore"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// fakeRembg answers like `rembg s` (and huggingface.co).
type fakeRembg struct {
	down   bool
	status int
	body   string
	block  chan struct{}
	form   map[string][]string
	file   string
}

func (f *fakeRembg) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "huggingface.co" && f.down {
		return nil, errors.New("connection refused")
	}
	rec := httptest.NewRecorder()
	switch {
	case r.URL.Host == "huggingface.co":
		io.WriteString(rec, r.URL.Path)
	case r.URL.Path == "/openapi.json":
		io.WriteString(rec, `{"info":{"title":"Rembg","version":"2.0.100"},"paths":{"/api/remove":{}}}`)
	case r.URL.Path == "/api/remove" && r.Method == "POST":
		if f.block != nil {
			select {
			case <-f.block:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			return nil, err
		}
		f.form = r.MultipartForm.Value
		fh, _ := r.MultipartForm.File["file"][0].Open()
		b, _ := io.ReadAll(fh)
		f.file = string(b)
		if f.status != 0 {
			rec.WriteHeader(f.status)
		}
		io.WriteString(rec, f.body)
	default:
		http.NotFound(rec, r)
	}
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

func newDriver(t *testing.T, f *fakeRembg) (*Driver, string) {
	t.Helper()
	dir := t.TempDir()
	d, err := NewWithConfig(drivers.Env{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), HTTPClient: &http.Client{Transport: f}}, Config{ModelsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return d, dir
}

func dep(file string) *drivers.Deployment {
	p := "/x/resolve/1/model.onnx"
	h := sha256.Sum256([]byte(p))
	return &drivers.Deployment{Id: "d", Driver: Name, ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{
		File: &modelboxv1.FileModel{Url: "https://huggingface.co" + p, Sha256: hex.EncodeToString(h[:]), Filename: file}}}}
}

func serve(t *testing.T, d *Driver, ctx context.Context, body string) (int, []imageapi.Event, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	d.ServeInference(rec, httptest.NewRequestWithContext(ctx, "POST", "/", strings.NewReader(body)), dep("birefnet-general.onnx"))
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

func TestModelFiles(t *testing.T) {
	d, dir := newDriver(t, &fakeRembg{})
	ctx := context.Background()
	if err := d.Ensure(ctx, dep("birefnet-general.onnx"), nil); err != nil {
		t.Fatal(err)
	}
	// Where rembg looks with U2NET_HOME=dir.
	if _, err := os.Stat(filepath.Join(dir, "models", "birefnet-general", "birefnet-general.onnx")); err != nil {
		t.Error(err)
	}
	if l, err := d.List(ctx); err != nil || len(l) != 1 || l[0].Model != "birefnet-general.onnx" || l[0].Digest == "" {
		t.Errorf("list %+v %v", l, err)
	}
	if err := d.Remove(ctx, dep("birefnet-general.onnx")); err != nil {
		t.Error(err)
	}
	if l, _ := d.List(ctx); len(l) != 0 {
		t.Errorf("after remove %+v", l)
	}
	for _, name := range []string{"bria-rmbg.onnx", "../u2net.onnx", "sam.onnx", "atlascloud.onnx"} {
		var pe *filestore.PermanentError
		if err := d.Ensure(ctx, dep(name), nil); !errors.As(err, &pe) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestProbe(t *testing.T) {
	d, _ := newDriver(t, &fakeRembg{})
	if i, err := d.Probe(context.Background()); err != nil || !i.Healthy || i.Version != "2.0.100" {
		t.Errorf("%+v %v", i, err)
	}
	d, _ = newDriver(t, &fakeRembg{down: true})
	if i, err := d.Probe(context.Background()); err != nil || i.Healthy || i.Message == "" {
		t.Errorf("down: %+v %v", i, err)
	}
}

func TestCutout(t *testing.T) {
	f := &fakeRembg{body: "PNG"}
	d, _ := newDriver(t, f)
	const req = `{"op":"cutout","images":["SU1H"],"options":{"clean_edges":true}}`
	if code, _, msg := serve(t, d, context.Background(), req); code != 503 || f.form != nil {
		t.Errorf("without the file: %d %s", code, msg) // rembg would download it
	}
	if err := d.Ensure(context.Background(), dep("birefnet-general.onnx"), nil); err != nil {
		t.Fatal(err)
	}
	code, evs, msg := serve(t, d, context.Background(), req)
	if code != 200 || evs[len(evs)-1].Status != "done" || evs[len(evs)-1].Images[0] != base64.StdEncoding.EncodeToString([]byte("PNG")) {
		t.Fatalf("%d %s %+v", code, msg, evs)
	}
	if f.file != "IMG" || f.form["model"][0] != "birefnet-general" || f.form["dc"][0] != "true" || f.form["om"][0] != "false" {
		t.Errorf("sent %q %v", f.file, f.form)
	}
	if l, _ := d.Loaded(context.Background()); len(l) != 1 || l[0].Model != "birefnet-general.onnx" {
		t.Errorf("loaded %+v", l)
	}
	for _, bad := range []string{`{"op":"edit","prompt":"x","images":["SU1H"],"options":{}}`, `{"op":"cutout","options":{}}`,
		`{"op":"cutout","images":["SU1H","SU1H"],"options":{}}`, `{"op":"cutout","images":["%"],"options":{}}`, `{"op":"cutout","url":"http://x","options":{}}`} {
		if code, _, _ := serve(t, d, context.Background(), bad); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	f.status, f.body = 400, `{"detail":"not an image"}`
	if _, evs, _ := serve(t, d, context.Background(), req); evs[len(evs)-1].Status != "failed" || evs[len(evs)-1].Error != "not an image" {
		t.Errorf("error %+v", evs)
	}
}

// One picture at a time, also when a caller leaves early.
func TestQueueAndCancel(t *testing.T) {
	defer func(d time.Duration) { repeatEvent = d }(repeatEvent)
	repeatEvent = 5 * time.Millisecond
	f := &fakeRembg{body: "PNG", block: make(chan struct{})}
	d, _ := newDriver(t, f)
	if err := d.Ensure(context.Background(), dep("birefnet-general.onnx"), nil); err != nil {
		t.Fatal(err)
	}
	const req = `{"op":"cutout","images":["SU1H"],"options":{}}`
	d.busy <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	_, evs, _ := serve(t, d, ctx, req)
	cancel()
	if len(evs) < 2 || evs[len(evs)-1].Status != "queued" {
		t.Errorf("while busy: %+v", evs)
	}
	<-d.busy
	ctx, cancel = context.WithTimeout(context.Background(), 40*time.Millisecond)
	_, evs, _ = serve(t, d, ctx, req)
	cancel()
	if evs[len(evs)-1].Status != "running" {
		t.Errorf("cancelled: %+v", evs)
	}
	// rembg still works on the picture, so the next one has to wait.
	ctx, cancel = context.WithTimeout(context.Background(), 40*time.Millisecond)
	_, evs, _ = serve(t, d, ctx, req)
	cancel()
	if evs[len(evs)-1].Status != "queued" {
		t.Errorf("while rembg is still working: %+v", evs)
	}
	close(f.block)
	if _, evs, _ = serve(t, d, context.Background(), req); evs[len(evs)-1].Status != "done" {
		t.Errorf("afterwards: %+v", evs)
	}
}

// TestLiveRembg uses a real server when MODELBOX_TEST_REMBG_URL is set;
// MODELBOX_TEST_REMBG_DIR is its U2NET_HOME and has to contain
// isnet-general-use.
func TestLiveRembg(t *testing.T) {
	u, dir := os.Getenv("MODELBOX_TEST_REMBG_URL"), os.Getenv("MODELBOX_TEST_REMBG_DIR")
	if u == "" || dir == "" {
		t.Skip("MODELBOX_TEST_REMBG_URL and MODELBOX_TEST_REMBG_DIR not set")
	}
	d, err := NewWithConfig(drivers.Env{}, Config{URL: u, ModelsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if i, _ := d.Probe(context.Background()); !i.Healthy {
		t.Fatalf("%+v", i)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 320, 240)) // a red disc on gray
	for y := range 240 {
		for x := range 320 {
			c := color.NRGBA{200, 200, 205, 255}
			if (x-160)*(x-160)+(y-120)*(y-120) < 70*70 {
				c = color.NRGBA{200, 20, uint8(20 + y/4), 255}
			}
			img.Set(x, y, c)
		}
	}
	var in bytes.Buffer
	if err := png.Encode(&in, img); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(imageapi.Request{Op: imageapi.OpCutout, Images: []string{base64.StdEncoding.EncodeToString(in.Bytes())}})
	rec := httptest.NewRecorder()
	start := time.Now()
	d.ServeInference(rec, httptest.NewRequest("POST", "/", bytes.NewReader(body)), dep("isnet-general-use.onnx"))
	lines := bytes.Split(bytes.TrimSpace(rec.Body.Bytes()), []byte("\n"))
	var ev imageapi.Event
	if err := json.Unmarshal(lines[len(lines)-1], &ev); err != nil || ev.Status != imageapi.StatusDone {
		t.Fatalf("%v %s", err, ev.Error)
	}
	b, _ := base64.StdEncoding.DecodeString(ev.Images[0])
	out, err := png.Decode(bytes.NewReader(b))
	if err != nil || out.Bounds() != img.Bounds() {
		t.Fatalf("%v %v", err, out.Bounds())
	}
	_, _, _, in1 := out.At(160, 120).RGBA()
	_, _, _, out1 := out.At(10, 10).RGBA()
	if in1>>8 < 200 || out1>>8 > 50 {
		t.Errorf("alpha: disc %d, background %d", in1>>8, out1>>8)
	}
	t.Logf("done in %s", time.Since(start).Round(time.Millisecond))
}
