package sdcpp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

func upscaleDep(recipe string, files ...[2]string) *drivers.Deployment {
	set := &modelboxv1.FileSet{Recipe: recipe}
	for _, f := range files {
		set.Files = append(set.Files, &modelboxv1.FileModel{Role: f[0], Filename: f[1], Url: "https://huggingface.co/x/resolve/1/" + f[1], Sha256: strings.Repeat("a", 64)})
	}
	return &drivers.Deployment{Id: "u", Driver: Name, ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Files{Files: set}}}
}

var (
	esrgan    = upscaleDep("upscale-esrgan", [2]string{"upscaler", "RealESRGAN_x4plus.safetensors"})
	kandinsky = upscaleDep("upscale-kandinsky-flash", [2]string{"diffusion_model", "Kandinsky-ImageSR-2.0-Flash-INT8-ConvRot.safetensors"}, [2]string{"vae", "ae.safetensors"})
)

func TestUpscale(t *testing.T) {
	f := &fakeSD{states: []string{`{"id":"j1","status":"completed","result":{"type":"dict","media":[{"name":"result","mime_type":"image/jpeg","b64_json":"QQ=="}]}}`}}
	d, dir := newDriver(t, f)
	code, evs, msg := serve(t, d, kandinsky, context.Background(), `{"op":"upscale","images":["SU1H"],"options":{"scale":4,"creativity":99,"output_format":"jpeg","output_compression":80}}`)
	if code != 200 || len(evs) != 1 || evs[0].Format != "jpeg" || len(evs[0].Images) != 1 {
		t.Fatalf("%d %s %+v", code, msg, evs)
	}
	src := f.body["source"].(string)
	head, _, _ := strings.Cut(src, "\n}\n")
	want := "# version: 0.0.0\n\nvar {\n" +
		`    diffusion_model_path = "` + dir + `/diffusion_models/Kandinsky-ImageSR-2.0-Flash-INT8-ConvRot.safetensors"` + "\n" +
		`    vae_path = "` + dir + `/vae/ae.safetensors"` + "\n" +
		"    scale = 4\n    creativity = 8\n    seed = 42\n    quality = 80\n    format = \"jpeg\""
	if head != want {
		t.Errorf("script starts with\n%s\nwant\n%s", head, want)
	}
	if b, _ := json.Marshal(f.body["inputs"]); string(b) != `{"image":{"type":"bytes","value":"SU1H"}}` {
		t.Errorf("inputs %s", b)
	}
	if strings.Contains(src, "SU1H") {
		t.Error("the image is part of the script")
	}
}

func TestUpscaleRefuses(t *testing.T) {
	for _, c := range []struct {
		dep        *drivers.Deployment
		body, want string
	}{
		{esrgan, `{"op":"upscale","images":["A"],"options":{"scale":1}}`, "possible: 2, 4"},
		{kandinsky, `{"op":"upscale","images":["A"],"options":{"scale":3}}`, "possible: 1, 2, 4"},
		{esrgan, `{"op":"upscale","images":["A"],"options":{"output_format":"\" + x"}}`, "unknown output format"},
		{esrgan, `{"op":"upscale","images":["A","B"],"options":{}}`, "exactly one image"},
		{esrgan, `{"op":"upscale","prompt":"fn main","images":["A"],"options":{}}`, "nothing else"},
		{esrgan, `{"op":"generate","prompt":"x","options":{}}`, "cannot do"},
		{dep("ref"), `{"op":"upscale","images":["A"],"options":{}}`, "cannot do"},
		{dep("ref"), `{"op":"layers","images":["A"],"options":{}}`, "cannot do"},
	} {
		f := &fakeSD{}
		d, _ := newDriver(t, f)
		if code, _, msg := serve(t, d, c.dep, context.Background(), c.body); code != 400 || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %d %s", c.body, code, msg)
		}
		if f.body != nil {
			t.Errorf("%s: sent a job", c.body)
		}
	}
	if _, err := NewWithConfig(drivers.Env{}, Config{ModelsDir: t.TempDir(), ServerModelsDir: `/models" + "`}); err == nil {
		t.Error("quote in server_models_dir accepted")
	}
}

func TestLayers(t *testing.T) {
	f := &fakeSD{states: []string{`{"id":"j1","status":"completed","result":{"output_format":"png","images":[{"b64_json":"all"},{"b64_json":"back"},{"b64_json":"front"}]}}`}}
	f.extraRecipe = `,{"id":"qwen-image-layered","slots":[{"id":"diffusion_model","required":true},{"id":"llm","required":true}],"effective_features":{"ref_images":true}}`
	d, _ := newDriver(t, f)
	code, evs, msg := serve(t, d, dep("qwen-image-layered"), context.Background(), `{"op":"layers","images":["A"],"options":{"layers":2,"output_format":"jpeg"}}`)
	if code != 200 || len(evs) != 1 || strings.Join(evs[0].Images, ",") != "back,front" {
		t.Fatalf("%d %s %+v", code, msg, evs)
	}
	b, _ := json.Marshal(f.body)
	for _, want := range []string{`"qwen_image_layers":2`, `"ref_images":["A"]`, `"output_format":"png"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
}

// TestLiveUpscale runs the scripts on a real sd-server when
// MODELBOX_TEST_SDCPP_URL is set; MODELBOX_TEST_SDCPP_DIR is the server's
// --model-dir with the files named above. Models that are missing are skipped.
func TestLiveUpscale(t *testing.T) {
	u, dir := os.Getenv("MODELBOX_TEST_SDCPP_URL"), os.Getenv("MODELBOX_TEST_SDCPP_DIR")
	if u == "" || dir == "" {
		t.Skip("MODELBOX_TEST_SDCPP_URL and MODELBOX_TEST_SDCPP_DIR not set")
	}
	d, err := NewWithConfig(drivers.Env{}, Config{URL: u, ModelsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 130, 97)) // not a multiple of 16
	for y := range 97 {
		for x := range 130 {
			img.Set(x, y, color.NRGBA{uint8(x * 2), uint8(y * 2), 90, 255})
		}
	}
	var in bytes.Buffer
	if err := png.Encode(&in, img); err != nil {
		t.Fatal(err)
	}
	for name, dp := range map[string]*drivers.Deployment{"esrgan": esrgan, "kandinsky": kandinsky} {
		t.Run(name, func(t *testing.T) {
			for _, f := range dp.GetModelRef().GetFiles().GetFiles() {
				if _, err := os.Stat(d.store.Path(drivers.SDCPPFile(f))); err != nil {
					t.Skip(err)
				}
			}
			two := int64(2)
			req, _ := json.Marshal(imageapi.Request{Op: imageapi.OpUpscale, Images: []string{base64.StdEncoding.EncodeToString(in.Bytes())}, Options: imageapi.Options{Scale: &two}})
			start := time.Now()
			code, evs, msg := serve(t, d, dp, context.Background(), string(req))
			if code != 200 || evs[len(evs)-1].Status != imageapi.StatusDone {
				t.Fatalf("%d %s %+v", code, msg, evs)
			}
			b, _ := base64.StdEncoding.DecodeString(evs[len(evs)-1].Images[0])
			if bytes.Contains(b, []byte("upscaler_path")) || bytes.Contains(b, []byte("vae_path")) {
				t.Error("the script is embedded in the image")
			}
			got, err := png.Decode(bytes.NewReader(b))
			if err != nil || got.Bounds().Dx() != 260 || got.Bounds().Dy() != 194 {
				t.Fatalf("%v %v", err, got.Bounds())
			}
			r, g, _, _ := got.At(200, 40).RGBA() // (100, 20) before
			if r>>8 < 180 || r>>8 > 220 || g>>8 < 20 || g>>8 > 60 {
				t.Errorf("colour %d %d, want about 200 40", r>>8, g>>8)
			}
			t.Logf("%s in %s", got.Bounds().Size(), time.Since(start).Round(time.Millisecond))
		})
	}
}
