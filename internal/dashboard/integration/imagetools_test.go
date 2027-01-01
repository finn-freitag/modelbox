//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestImageTools(t *testing.T) {
	e := newEnv(t)
	a, up := readyDeployment(t, e, "real-esrgan-x4plus")
	cut, lay := deployReady(t, e, a, "birefnet"), deployReady(t, e, a, "qwen-image-layered")
	n := &imageNode{}
	a.images = n.serve
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference", "mcp"}, "all_models": true})
	k := &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}
	b64 := base64.StdEncoding.EncodeToString
	path := func(slug, op string) string { return "/api/v1/models/" + slug + "/images/" + op }
	result := func(m map[string]any) string { s, _ := firstImage(m, "images").(string); return s }

	t.Run("upscale", func(t *testing.T) {
		st, m, _ := k.do("POST", path(up.Slug, "upscale"), map[string]any{"image": b64(solid(100, 50, red)), "options": map[string]any{"scale": 2}})
		if st != 200 || m["width"] != float64(200) || m["height"] != float64(100) {
			t.Fatalf("%d %v", st, m)
		}
		r := n.request()
		if r.Op != "upscale" || *r.Options.Scale != 2 || r.Options.Steps != nil || decodePNG(t, r.Images[0]).Bounds().Dx() != 100 {
			t.Fatalf("%+v", r)
		}
		if raw, _ := base64.StdEncoding.DecodeString(result(m)); !bytes.Contains(raw, []byte("compositeWithTrainedAlgorithmicMedia")) {
			t.Error("not marked")
		}
		// The template's default scale, sent as a file.
		if st, m = k.multipart(path(up.Slug, "upscale"), []part{{"image", solid(100, 50, red)}}, nil); st != 200 || m["width"] != float64(400) {
			t.Fatalf("%d %v", st, m)
		}
	})

	// The models only know RGB: transparency is taken off and put back.
	t.Run("upscale keeps transparency", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 60, 40))
		for y := range 40 {
			for x := range 30 {
				img.SetNRGBA(x, y, color.NRGBA{200, 10, 10, 255})
			}
		}
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		st, m, _ := k.do("POST", path(up.Slug, "upscale"), map[string]any{"image": b64(b.Bytes()), "options": map[string]any{"scale": 2}})
		if st != 200 {
			t.Fatalf("%d %v", st, m)
		}
		raw, _ := base64.StdEncoding.DecodeString(n.request().Images[0])
		if raw[25] != 2 { // colour type of the PNG
			t.Errorf("colour type %d was sent, want 2 (RGB)", raw[25])
		}
		out := decodePNG(t, result(m))
		_, _, _, in := out.At(20, 40).RGBA()
		if _, _, _, outside := out.At(100, 40).RGBA(); out.Bounds().Dx() != 120 || in != 0xffff || outside != 0 {
			t.Errorf("%v alpha %x %x", out.Bounds(), in, outside)
		}
		if st, m, _ = k.do("POST", path(up.Slug, "upscale"), map[string]any{"image": b64(b.Bytes()), "options": map[string]any{"output_format": "webp"}}); st != 400 {
			t.Errorf("webp: %d %v", st, m)
		}
	})

	t.Run("cutout", func(t *testing.T) {
		st, m, _ := k.do("POST", path(cut.Slug, "cutout"), map[string]any{"image": b64(solid(101, 53, red)), "options": map[string]any{"clean_edges": true}})
		if st != 200 || m["width"] != float64(101) || m["height"] != float64(53) {
			t.Fatalf("%d %v", st, m)
		}
		if _, ok := m["seed"]; ok {
			t.Error("a cut-out has no seed")
		}
		if r := n.request(); r.Op != "cutout" || r.Options.CleanEdges == nil || !*r.Options.CleanEdges {
			t.Fatalf("%+v", r)
		}
		if raw, _ := base64.StdEncoding.DecodeString(result(m)); bytes.Contains(raw, []byte("AlgorithmicMedia")) {
			t.Error("a cut-out is not made by AI")
		}
	})

	t.Run("layers", func(t *testing.T) {
		st, m, _ := k.do("POST", path(lay.Slug, "layers"), map[string]any{"image": b64(solid(1200, 600, red)), "options": map[string]any{"layers": 4}})
		if st != 200 {
			t.Fatalf("%d %v", st, m)
		}
		r := n.request()
		in := decodePNG(t, r.Images[0]).Bounds()
		if r.Op != "layers" || *r.Options.Layers != 4 || *r.Options.Steps != 20 || in.Dx() != int(*r.Options.Width) || in.Dx()%16 != 0 || in.Dx()*in.Dy() > 420000 {
			t.Fatalf("%v %+v", in, r.Options)
		}
	})

	t.Run("photo is turned upright", func(t *testing.T) {
		img, _ := png.Decode(bytes.NewReader(solid(80, 40, red)))
		var j bytes.Buffer
		_ = jpeg.Encode(&j, img, nil)
		exif := append([]byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01"), 1, 0x12, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0)
		photo := append([]byte{0xff, 0xd8, 0xff, 0xe1}, binary.BigEndian.AppendUint16(nil, uint16(len(exif)+2))...)
		photo = append(append(photo, exif...), j.Bytes()[2:]...)
		st, m, _ := k.do("POST", path(cut.Slug, "cutout"), map[string]any{"image": b64(photo)})
		if st != 200 || m["width"] != float64(40) || m["height"] != float64(80) {
			t.Fatalf("%d %v", st, m)
		}
	})

	t.Run("validation", func(t *testing.T) {
		img := b64(solid(64, 64, red))
		for name, c := range map[string]struct {
			path string
			body map[string]any
			want string
		}{
			"other operation":    {path(up.Slug, "cutout"), map[string]any{"image": img}, "background removal"},
			"edit an upscaler":   {path(up.Slug, "edit"), map[string]any{"images": []string{img}, "prompt": "x"}, "image editing"},
			"generate":           {path(cut.Slug, "generate"), map[string]any{"prompt": "x"}, "image generation"},
			"no image":           {path(up.Slug, "upscale"), map[string]any{}, "image is required"},
			"no picture":         {path(up.Slug, "upscale"), map[string]any{"image": b64([]byte("nope"))}, "not a readable"},
			"prompt":             {path(up.Slug, "upscale"), map[string]any{"image": img, "prompt": "fn main"}, "takes no prompt"},
			"scale 3":            {path(up.Slug, "upscale"), map[string]any{"image": img, "options": map[string]any{"scale": 3}}, "1, 2 or 4"},
			"scale not possible": {path(up.Slug, "upscale"), map[string]any{"image": img, "options": map[string]any{"scale": 1}}, "scale"},
			"result too large":   {path(up.Slug, "upscale"), map[string]any{"image": b64(solid(1200, 1200, red)), "options": map[string]any{"scale": 4}}, "4800x4800"},
			"option of another":  {path(cut.Slug, "cutout"), map[string]any{"image": img, "options": map[string]any{"scale": 2}}, "scale"},
			"steps":              {path(up.Slug, "upscale"), map[string]any{"image": img, "options": map[string]any{"steps": 2}}, "steps"},
		} {
			st, m, _ := k.do("POST", c.path, c.body)
			if msg, _ := m["error"].(string); st != 400 || !strings.Contains(msg, c.want) {
				t.Errorf("%s: %d %v", name, st, m)
			}
		}
	})

	t.Run("schema has only usable options", func(t *testing.T) {
		for slug, want := range map[string]string{up.Slug: "scale", cut.Slug: "mask_only", lay.Slug: "layers"} {
			_, m, _ := k.do("GET", "/api/v1/models/"+slug+"/schema", nil)
			props, _ := m["properties"].(map[string]any)
			if props[want] == nil || props["width"] != nil || props["strength"] != nil {
				t.Errorf("%s: %v", slug, props)
			}
		}
	})

	t.Run("background job", func(t *testing.T) {
		resp, m := k.async(path(cut.Slug, "cutout"), map[string]any{"image": b64(solid(64, 64, red))})
		if resp.StatusCode != 202 || m["operation"] != "cutout" {
			t.Fatalf("%d %v", resp.StatusCode, m)
		}
		eventually(t, "done", func() bool { _, j, _ := k.do("GET", resp.Header.Get("Location"), nil); return j["status"] == "done" })
	})

	t.Run("mcp", func(t *testing.T) {
		ctx := context.Background()
		sess, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: e.http.URL + "/mcp", HTTPClient: &http.Client{Transport: authRT{k.bearer}}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close()
		for tool, slug := range map[string]string{"upscale_image": up.Slug, "remove_background": cut.Slug, "split_layers": lay.Slug} {
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"model": slug, "image": b64(solid(64, 64, red))}})
			if err != nil || res.IsError {
				t.Fatalf("%s: %v %+v", tool, err, res)
			}
			if img, ok := res.Content[1].(*mcp.ImageContent); !ok || img.MIMEType != "image/png" {
				t.Fatalf("%s: %+v", tool, res.Content)
			}
		}
	})
}
