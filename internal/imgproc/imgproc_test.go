package imgproc

import (
	"bytes"
	"image"
	"image/color"
	"strings"
	"testing"
)

func fill(w, h int, f func(x, y int) color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, f(x, y))
		}
	}
	return img
}

func enc(t *testing.T, img image.Image, format string) []byte {
	t.Helper()
	b, err := Encode(img, format, 90)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFit(t *testing.T) {
	for _, c := range []struct {
		w, h   int
		max    float64
		mw, mh int
		ow, oh int
	}{
		{512, 512, 1 << 20, 0, 0, 512, 512},
		{1000, 750, 1 << 20, 0, 0, 1008, 752},
		{4000, 3000, 1 << 20, 0, 0, 1184, 880},
		{4000, 3000, 0, 1024, 0, 1024, 768},
		{10, 2000, 1 << 20, 0, 0, 64, 2000},
		{3000, 3000, 1000000, 0, 0, 992, 1008},
	} {
		w, h := Fit(c.w, c.h, c.max, c.mw, c.mh)
		if w != c.ow || h != c.oh {
			t.Errorf("Fit(%+v) = %d x %d", c, w, h)
		}
	}
}

func TestMask(t *testing.T) {
	white, black, clear := color.NRGBA{255, 255, 255, 255}, color.NRGBA{0, 0, 0, 255}, color.NRGBA{}
	left := func(a, b color.NRGBA) []byte {
		return enc(t, fill(32, 16, func(x, _ int) color.NRGBA {
			if x < 8 {
				return a
			}
			return b
		}), "png")
	}
	for name, c := range map[string]struct {
		data  []byte
		alpha bool
	}{"white": {left(white, black), false}, "transparent": {left(clear, white), true}} {
		m, err := Mask(c.data, c.alpha, 32, 16)
		if err != nil {
			t.Fatal(err)
		}
		if m.GrayAt(7, 5).Y != 255 || m.GrayAt(8, 5).Y != 0 {
			t.Errorf("%s: wrong side", name)
		}
	}
	for want, f := range map[string]func() error{
		"must match":     func() error { _, err := Mask(left(white, black), false, 16, 16); return err },
		"no transparent": func() error { _, err := Mask(left(white, black), true, 32, 16); return err },
		"no white":       func() error { _, err := Mask(left(black, black), false, 32, 16); return err },
		"not a readable": func() error { _, err := Mask([]byte("x"), false, 32, 16); return err },
	} {
		if err := f(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	dot := image.NewGray(image.Rect(0, 0, 100, 100))
	dot.SetGray(50, 50, color.Gray{255})
	if s := ResizeMask(dot, 10, 10); s.GrayAt(5, 5).Y != 255 || bytes.Count(s.Pix, []byte{255}) != 1 {
		t.Error("small mark lost")
	}
	if b := ResizeMask(dot, 200, 200); bytes.Count(b.Pix, []byte{255}) != 4 {
		t.Error("enlarged mark has the wrong size")
	}
}

func TestKeepUnmasked(t *testing.T) {
	noise := fill(300, 200, func(x, y int) color.NRGBA {
		return color.NRGBA{uint8(x * 7), uint8(y * 13), uint8(x * y), uint8(200 + x%50)}
	})
	red := fill(150, 100, func(int, int) color.NRGBA { return color.NRGBA{255, 0, 0, 255} })
	mask := image.NewGray(image.Rect(0, 0, 300, 200))
	for y := 50; y < 150; y++ {
		for x := 100; x < 200; x++ {
			mask.SetGray(x, y, color.Gray{255})
		}
	}
	out := KeepUnmasked(noise, red, mask)
	if out.Rect.Dx() != 300 {
		t.Fatalf("size %v", out.Rect)
	}
	for y := range 200 {
		for x := range 300 {
			if mask.GrayAt(x, y).Y == 0 && out.NRGBAAt(x, y) != noise.NRGBAAt(x, y) {
				t.Fatalf("pixel %d,%d outside the mask changed", x, y)
			}
		}
	}
	if out.NRGBAAt(150, 100) != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("center is %v", out.NRGBAAt(150, 100))
	}
}

func TestMarkAI(t *testing.T) {
	img := fill(40, 30, func(x, y int) color.NRGBA { return color.NRGBA{uint8(x), uint8(y), 9, 255} })
	for _, format := range []string{"png", "jpeg"} {
		plain := enc(t, img, format)
		marked := MarkAI(plain, format == "jpeg")
		if !bytes.Contains(marked, []byte("rainedAlgorithmicMedia")) {
			t.Errorf("%s: no mark", format)
		}
		a, err := Decode(plain)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Decode(marked)
		if err != nil || !bytes.Equal(a.Pix, b.Pix) {
			t.Errorf("%s: picture changed (%v)", format, err)
		}
	}
	if got := MarkAI([]byte("RIFF"), false); string(got) != "RIFF" {
		t.Error("unknown format changed")
	}
}
