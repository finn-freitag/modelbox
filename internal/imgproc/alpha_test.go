package imgproc

import (
	"image"
	"image/color"
	"testing"
)

func TestAlpha(t *testing.T) {
	// A red disc; the hidden colour around it is black, its edge half transparent.
	disc := func() *image.NRGBA {
		img := image.NewNRGBA(image.Rect(0, 0, 200, 120))
		for y := range 120 {
			for x := range 200 {
				switch d := (x-60)*(x-60) + (y-60)*(y-60); {
				case d < 38*38:
					img.SetNRGBA(x, y, color.NRGBA{220, 20, 30, 255})
				case d < 40*40:
					img.SetNRGBA(x, y, color.NRGBA{220, 20, 30, 128})
				}
			}
		}
		return img
	}
	img := disc()
	alpha := SplitAlpha(img)
	if alpha == nil || !img.Opaque() || alpha.GrayAt(60, 60).Y != 255 || alpha.GrayAt(60, 21).Y != 128 || alpha.GrayAt(190, 60).Y != 0 {
		t.Fatal("wrong transparency")
	}
	if c := img.NRGBAAt(60, 17); c.R < 200 || c.G > 40 {
		t.Errorf("next to the disc: %v, want its red", c)
	}
	if c := img.NRGBAAt(190, 60); c != (color.NRGBA{255, 255, 255, 255}) {
		t.Errorf("far away: %v", c)
	}
	big := Resize(img, 400, 240)
	JoinAlpha(big, alpha)
	if in, out := big.NRGBAAt(120, 120), big.NRGBAAt(380, 120); in.A != 255 || in.R < 200 || out.A != 0 {
		t.Errorf("joined: %v %v", in, out)
	}
	if SplitAlpha(Resize(img, 10, 10)) != nil {
		t.Error("an opaque image has no transparency")
	}

	img = disc()
	Flatten(img)
	if c := img.NRGBAAt(190, 60); c != (color.NRGBA{255, 255, 255, 255}) || img.NRGBAAt(60, 60).R != 220 || img.NRGBAAt(60, 21).G != 137 {
		t.Errorf("flattened: %v %v", c, img.NRGBAAt(60, 21))
	}
}
