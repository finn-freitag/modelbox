//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/finn-freitag/modelbox/internal/imageapi"
)

func solidPNG(w, h int, at func(x, y int) color.Color) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, at(x, y))
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

var (
	red   = color.NRGBA{255, 0, 0, 255}
	blue  = color.NRGBA{0, 0, 255, 255}
	white = color.NRGBA{255, 255, 255, 255}
	black = color.NRGBA{0, 0, 0, 255}
	clear = color.NRGBA{}
)

func solid(w, h int, c color.Color) []byte {
	return solidPNG(w, h, func(_, _ int) color.Color { return c })
}

// imageNode answers image jobs with blue pictures of the requested size.
type imageNode struct {
	mu       sync.Mutex
	last     imageapi.Request
	hold     chan struct{} // not nil: wait here after the first progress event
	canceled chan struct{}
	fail     string
	raw      []byte // answer with this instead of a picture
}

func (n *imageNode) request() imageapi.Request {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.last
}

func (n *imageNode) serve(w http.ResponseWriter, r *http.Request) {
	var req imageapi.Request
	_ = json.NewDecoder(r.Body).Decode(&req)
	n.mu.Lock()
	n.last = req
	hold, fail, raw := n.hold, n.fail, n.raw
	n.mu.Unlock()
	enc := json.NewEncoder(w)
	send := func(ev imageapi.Event) {
		_ = enc.Encode(ev)
		w.(http.Flusher).Flush()
	}
	send(imageapi.Event{Status: imageapi.StatusRunning, Progress: imageapi.Progress{Stage: "sampling", Completed: 1, Total: 4}})
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			close(n.canceled)
			return
		}
	}
	if fail != "" {
		send(imageapi.Event{Status: imageapi.StatusFailed, Error: fail})
		return
	}
	if raw == nil {
		raw = solid(int(*req.Options.Width), int(*req.Options.Height), blue)
	}
	send(imageapi.Event{Status: imageapi.StatusDone, Format: "png", Images: []string{base64.StdEncoding.EncodeToString(raw)}})
}

type part struct {
	name string
	data []byte
}

func (c *client) multipart(path string, files []part, fields map[string]string) (int, map[string]any) {
	c.t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for _, f := range files {
		w, _ := mw.CreateFormFile(f.name, "x.png")
		_, _ = w.Write(f.data)
	}
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	mw.Close()
	req, _ := http.NewRequest("POST", c.base+path, &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.bearer)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func (c *client) async(path string, body any) (*http.Response, map[string]any) {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", c.base+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.bearer)
	req.Header.Set("Prefer", "respond-async")
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

func decodePNG(t *testing.T, s any) image.Image {
	t.Helper()
	str, _ := s.(string)
	b, err := base64.StdEncoding.DecodeString(str)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func firstImage(m map[string]any, field string) any {
	l, _ := m[field].([]any)
	if len(l) == 0 {
		return ""
	}
	return l[0].(map[string]any)["b64_json"]
}

func isColor(img image.Image, x, y int, c color.NRGBA) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	near := func(a uint32, b uint8) bool { d := int(a>>8) - int(b); return d > -4 && d < 4 }
	return near(r, c.R) && near(g, c.G) && near(b, c.B)
}

func TestImages(t *testing.T) {
	e := newEnv(t)
	a, d := readyDeployment(t, e, "flux2-klein-4b")
	n := &imageNode{}
	a.images = n.serve
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	newKey := func(scopes ...string) *client {
		_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": scopes, "all_models": true})
		return &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}
	}
	k := newKey("inference", "mcp")
	native := "/api/v1/models/" + d.Slug + "/images/"

	t.Run("native generate", func(t *testing.T) {
		st, m, _ := k.do("POST", native+"generate", map[string]any{"prompt": "a fox", "options": map[string]any{"width": 500, "height": 300, "seed": 7}})
		if st != 200 || m["seed"] != float64(7) || m["width"] != float64(496) || m["height"] != float64(304) {
			t.Fatalf("%d %v", st, m)
		}
		if b := decodePNG(t, firstImage(m, "images")).Bounds(); b.Dx() != 496 || b.Dy() != 304 {
			t.Fatal(b)
		}
		r := n.request()
		if r.Op != "generate" || r.Prompt != "a fox" || *r.Options.Steps != 4 || *r.Options.Seed != 7 {
			t.Fatalf("%+v", r)
		}
		raw, _ := base64.StdEncoding.DecodeString(firstImage(m, "images").(string))
		if !bytes.Contains(raw, []byte("trainedAlgorithmicMedia")) {
			t.Error("result is not marked as AI-generated")
		}
	})

	t.Run("validation", func(t *testing.T) {
		for name, body := range map[string]map[string]any{
			"no prompt": {"prompt": " "},
			"too large": {"prompt": "x", "options": map[string]any{"width": 2048, "height": 2048}},
			"steps":     {"prompt": "x", "options": map[string]any{"steps": 50}},
			"strength":  {"prompt": "x", "options": map[string]any{"strength": 0.5}},
		} {
			if st, m, _ := k.do("POST", native+"generate", body); st != 400 {
				t.Errorf("%s: %d %v", name, st, m)
			}
		}
		if st, m := k.multipart(native+"edit", []part{{"image", []byte("nope")}}, map[string]string{"prompt": "x"}); st != 400 {
			t.Errorf("not an image: %d %v", st, m)
		}
		if st, m := k.multipart(native+"edit", []part{{"image", solid(64, 64, red)}}, map[string]string{"prompt": "x", "keep_unmasked": "true"}); st != 400 {
			t.Errorf("keep_unmasked without mask: %d %v", st, m)
		}
		if st, m, _ := k.do("POST", "/api/v1/models/"+d.Slug+"/chat", chatBody()); st != 400 {
			t.Errorf("chat with an image model: %d %v", st, m)
		}
	})

	t.Run("openai generate", func(t *testing.T) {
		st, m, _ := k.do("POST", "/v1/images/generations", map[string]any{"model": d.Slug, "prompt": "a fox", "size": "512x256", "quality": "high", "n": 1})
		if st != 200 || m["size"] != "512x256" {
			t.Fatalf("%d %v", st, m)
		}
		decodePNG(t, firstImage(m, "data"))
		for _, extra := range []map[string]any{{"stream": true}, {"response_format": "url"}, {"background": "transparent"}, {"size": "big"}} {
			body := map[string]any{"model": d.Slug, "prompt": "x"}
			for f, v := range extra {
				body[f] = v
			}
			if st, m, _ := k.do("POST", "/v1/images/generations", body); st != 400 || m["error"] == nil {
				t.Errorf("%v: %d %v", extra, st, m)
			}
		}
	})

	// The left half is redrawn: white in the native API, transparent in OpenAI's.
	left := func(in, out color.Color) []byte {
		return solidPNG(200, 100, func(x, _ int) color.Color {
			if x < 100 {
				return in
			}
			return out
		})
	}
	t.Run("edit with mask", func(t *testing.T) {
		st, m := k.multipart(native+"edit", []part{{"image", solid(200, 100, red)}, {"mask", left(white, black)}},
			map[string]string{"prompt": "blue", "keep_unmasked": "true"})
		if st != 200 {
			t.Fatalf("%d %v", st, m)
		}
		img := decodePNG(t, firstImage(m, "images"))
		if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 100 { // original size
			t.Fatal(img.Bounds())
		}
		if !isColor(img, 10, 50, blue) || !isColor(img, 190, 50, red) {
			t.Fatalf("composite: %v %v", img.At(10, 50), img.At(190, 50))
		}
		r := n.request()
		if r.Op != "edit" || *r.Options.Width != 208 || *r.Options.Height != 96 {
			t.Fatalf("size %d×%d", *r.Options.Width, *r.Options.Height)
		}
		in, mask := decodePNG(t, r.Images[0]), decodePNG(t, r.Mask)
		if in.Bounds() != mask.Bounds() || in.Bounds().Dx() != 208 || !isColor(mask, 10, 50, white) || !isColor(mask, 200, 50, black) {
			t.Fatalf("node got %v %v", in.Bounds(), mask.Bounds())
		}

		st, m = k.multipart("/v1/images/edits", []part{{"image[]", solid(200, 100, red)}, {"image[]", solid(64, 64, red)}, {"mask", left(clear, black)}},
			map[string]string{"model": d.Slug, "prompt": "blue", "size": "auto"})
		if st != 200 {
			t.Fatalf("%d %v", st, m)
		}
		r = n.request()
		mask = decodePNG(t, r.Mask)
		if len(r.Images) != 2 || !isColor(mask, 10, 50, white) || !isColor(mask, 200, 50, black) {
			t.Fatal("OpenAI mask not converted")
		}
	})

	t.Run("node errors", func(t *testing.T) {
		n.fail = "out of memory"
		st, m, _ := k.do("POST", native+"generate", map[string]any{"prompt": "x"})
		if st != 502 || !strings.Contains(fmt.Sprint(m["error"]), "out of memory") {
			t.Errorf("%d %v", st, m)
		}
		n.fail, n.raw = "", []byte("<script>")
		if st, m, _ = k.do("POST", native+"generate", map[string]any{"prompt": "x"}); st != 502 {
			t.Errorf("%d %v", st, m)
		}
		n.raw = nil
	})

	t.Run("background job", func(t *testing.T) {
		n.hold, n.canceled = make(chan struct{}), make(chan struct{})
		defer func() { n.hold = nil }()
		resp, m := k.async(native+"generate", map[string]any{"prompt": "x"})
		if resp.StatusCode != 202 || m["status"] != "queued" || resp.Header.Get("Preference-Applied") != "respond-async" {
			t.Fatalf("%d %v", resp.StatusCode, m)
		}
		loc := resp.Header.Get("Location")
		if loc != "/api/v1/jobs/"+m["id"].(string) {
			t.Fatal(loc)
		}
		var job map[string]any
		get := func() int { st, b, _ := k.do("GET", loc, nil); job = b; return st }
		eventually(t, "progress", func() bool { get(); return job["status"] == "running" })
		if p := job["progress"].(map[string]any); p["completed"] != float64(1) || p["total"] != float64(4) {
			t.Fatal(p)
		}
		if st, _, _ := newKey("inference").do("GET", loc, nil); st != 404 {
			t.Errorf("another key sees the job: %d", st)
		}
		if st, _, _ := newKey("inference").do("DELETE", loc, nil); st != 404 {
			t.Errorf("another key deletes the job: %d", st)
		}
		close(n.hold)
		eventually(t, "done", func() bool { get(); return job["status"] == "done" })
		decodePNG(t, firstImage(job["result"].(map[string]any), "images"))
		if st, _, _ := k.do("DELETE", loc, nil); st != 204 || get() != 404 {
			t.Errorf("delete: %d", st)
		}
	})

	t.Run("cancel a job", func(t *testing.T) {
		n.hold, n.canceled = make(chan struct{}), make(chan struct{})
		defer func() { n.hold = nil }()
		_, set, _ := admin.do("GET", "/api/v1/settings", nil)
		set["default_concurrency_per_key"] = 1
		st, b, _ := admin.do("PUT", "/api/v1/settings", set)
		if st != 200 {
			t.Fatal(st, b)
		}
		resp, _ := k.async(native+"generate", map[string]any{"prompt": "x"})
		loc := resp.Header.Get("Location")
		eventually(t, "running", func() bool { _, b, _ := k.do("GET", loc, nil); return b["status"] == "running" })
		// The job holds the concurrency slot of its key.
		if resp, m := k.async(native+"generate", map[string]any{"prompt": "x"}); resp.StatusCode != 429 {
			t.Fatalf("%d %v", resp.StatusCode, m)
		}
		if st, _, _ := k.do("DELETE", loc, nil); st != 204 {
			t.Fatal(st)
		}
		select {
		case <-n.canceled:
		case <-time.After(5 * time.Second):
			t.Fatal("the node was not told")
		}
		n.hold = nil
		eventually(t, "slot free", func() bool {
			st, _, _ := k.do("POST", native+"generate", map[string]any{"prompt": "x"})
			return st == 200
		})
	})

	t.Run("mcp", func(t *testing.T) {
		ctx := context.Background()
		sess, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: e.http.URL + "/mcp", HTTPClient: &http.Client{Transport: authRT{k.bearer}}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close()
		for tool, args := range map[string]map[string]any{
			"generate_image": {"model": d.Slug, "prompt": "a fox", "options": map[string]any{"width": 256, "height": 256}},
			"edit_image": {"model": d.Slug, "prompt": "blue", "images": []string{base64.StdEncoding.EncodeToString(solid(200, 100, red))},
				"mask": base64.StdEncoding.EncodeToString(left(white, black))},
		} {
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil || res.IsError {
				t.Fatalf("%s: %v %+v", tool, err, res)
			}
			img, ok := res.Content[1].(*mcp.ImageContent)
			if !ok || img.MIMEType != "image/png" {
				t.Fatalf("%s: %+v", tool, res.Content)
			}
			if tool == "edit_image" {
				if p, err := png.Decode(bytes.NewReader(img.Data)); err != nil || !isColor(p, 190, 50, red) {
					t.Errorf("edit_image did not keep the unmasked part: %v", err)
				}
			}
		}
	})
}
