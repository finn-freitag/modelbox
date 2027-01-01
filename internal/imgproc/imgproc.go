// Package imgproc prepares images for the image backends and post-processes
// their results: sizes, masks and the provenance mark.
package imgproc

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register decoder
)

// MaxPixels is the largest input image that is decoded.
const MaxPixels = 16 << 20

// Step is the granularity of image sizes the models work with.
const Step = 16

// Size returns format ("png", "jpeg", "webp") and dimensions of an image
// without decoding it, refusing what is too large.
func Size(data []byte) (format string, w, h int, err error) {
	c, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", 0, 0, errors.New("not a readable PNG, JPEG or WebP image")
	}
	if c.Width < 1 || c.Height < 1 {
		return "", 0, 0, errors.New("image is empty")
	}
	if int64(c.Width)*int64(c.Height) > MaxPixels {
		return "", 0, 0, fmt.Errorf("image has %d x %d pixels, more than %d megapixels; scale it down first", c.Width, c.Height, MaxPixels>>20)
	}
	return format, c.Width, c.Height, nil
}

// Decode reads an image into 8 bit RGBA (not premultiplied).
func Decode(data []byte) (*image.NRGBA, error) {
	if _, _, _, err := Size(data); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("image is damaged")
	}
	if n, ok := img.(*image.NRGBA); ok && n.Rect.Min == (image.Point{}) {
		return n, nil
	}
	out := image.NewNRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
	draw.Draw(out, out.Rect, img, img.Bounds().Min, draw.Src)
	return out, nil
}

// Resize scales an image; it returns img itself if the size is right.
func Resize(img *image.NRGBA, w, h int) *image.NRGBA {
	if img.Rect.Dx() == w && img.Rect.Dy() == h {
		return img
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(out, out.Rect, img, img.Rect, draw.Src, nil)
	return out
}

// Encode writes PNG or JPEG.
func Encode(img image.Image, format string, quality int) ([]byte, error) {
	var b bytes.Buffer
	var err error
	switch format {
	case "png":
		err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, img)
	case "jpeg":
		err = jpeg.Encode(&b, img, &jpeg.Options{Quality: min(max(quality, 1), 100)})
	default:
		err = fmt.Errorf("cannot write %s", format)
	}
	return b.Bytes(), err
}

// Fit rounds a size to multiples of Step after shrinking it, in proportion,
// to at most maxPixels and maxW x maxH (0 = no limit).
func Fit(w, h int, maxPixels float64, maxW, maxH int) (int, int) {
	f := 1.0
	if p := float64(w) * float64(h); maxPixels > 0 && p > maxPixels {
		f = math.Sqrt(maxPixels / p)
	}
	if maxW > 0 {
		f = min(f, float64(maxW)/float64(w))
	}
	if maxH > 0 {
		f = min(f, float64(maxH)/float64(h))
	}
	round := func(x, limit int) int {
		v := int(math.Round(float64(x)*f/Step)) * Step
		if limit > 0 && v > limit {
			v = limit / Step * Step
		}
		return max(v, 64)
	}
	rw, rh := round(w, maxW), round(h, maxH)
	// Rounding up must not exceed the limit.
	for maxPixels > 0 && float64(rw)*float64(rh) > maxPixels && max(rw, rh) > 64 {
		if rw >= rh {
			rw -= Step
		} else {
			rh -= Step
		}
	}
	return rw, rh
}

// Mask reads a mask as grayscale with white = redraw. With alpha the
// transparent parts are redrawn (OpenAI's convention), otherwise the white
// ones. It must be w x h pixels and mark something.
func Mask(data []byte, alpha bool, w, h int) (*image.Gray, error) {
	img, err := Decode(data)
	if err != nil {
		return nil, fmt.Errorf("mask: %w", err)
	}
	if img.Rect.Dx() != w || img.Rect.Dy() != h {
		return nil, fmt.Errorf("mask has %d x %d pixels, the image %d x %d; they must match", img.Rect.Dx(), img.Rect.Dy(), w, h)
	}
	out := image.NewGray(img.Rect)
	marked := false
	for i := range out.Pix {
		p := img.Pix[i*4 : i*4+4]
		v := 255 - p[3]
		if !alpha {
			v = uint8(uint32(color.GrayModel.Convert(color.RGBA{p[0], p[1], p[2], 255}).(color.Gray).Y) * uint32(p[3]) / 255)
		}
		// A hard edge: models treat the mask as yes or no.
		if v >= 128 {
			out.Pix[i] = 255
			marked = true
		}
	}
	if !marked {
		if alpha {
			return nil, errors.New("mask has no transparent area; the transparent parts of the mask are redrawn")
		}
		return nil, errors.New("mask has no white area; the white parts of the mask are redrawn")
	}
	return out, nil
}

// ResizeMask scales a mask without creating gray values. What is redrawn can
// only grow, so small marks do not get lost.
func ResizeMask(m *image.Gray, w, h int) *image.Gray {
	sw, sh := m.Rect.Dx(), m.Rect.Dy()
	if sw == w && sh == h {
		return m
	}
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := y*sh/h, max((y+1)*sh/h, y*sh/h+1)
		for x := range w {
			x0, x1 := x*sw/w, max((x+1)*sw/w, x*sw/w+1)
		search:
			for sy := y0; sy < y1; sy++ {
				for _, v := range m.Pix[sy*m.Stride+x0 : sy*m.Stride+x1] {
					if v != 0 {
						out.Pix[y*out.Stride+x] = 255
						break search
					}
				}
			}
		}
	}
	return out
}

// KeepUnmasked puts the redrawn area of edited into the original, at the
// original's size. Pixels outside the mask stay exactly as they were; the
// transition is blended inside of it.
func KeepUnmasked(original, edited *image.NRGBA, mask *image.Gray) *image.NRGBA {
	w, h := original.Rect.Dx(), original.Rect.Dy()
	edited = Resize(edited, w, h)
	mask = ResizeMask(mask, w, h)
	soft := blur(mask, max(2, min(w, h)/200))
	out := image.NewNRGBA(original.Rect)
	copy(out.Pix, original.Pix)
	for i, m := range mask.Pix {
		if m == 0 {
			continue
		}
		// At a straight edge the blurred mask is one half, deep inside one.
		a := min(max((int(soft.Pix[i])-128)*2+2, 0), 256)
		for c := i * 4; c < i*4+4; c++ {
			out.Pix[c] = uint8((int(original.Pix[c])*(256-a) + int(edited.Pix[c])*a) >> 8)
		}
	}
	return out
}

// blur is a box blur with radius r; the border is extended.
func blur(m *image.Gray, r int) *image.Gray {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	pass := func(src []uint8, n, lines, step, lineStep int) []uint8 {
		dst := make([]uint8, len(src))
		for l := range lines {
			at := func(i int) int { return int(src[l*lineStep+min(max(i, 0), n-1)*step]) }
			sum := 0
			for i := -r; i <= r; i++ {
				sum += at(i)
			}
			for i := range n {
				dst[l*lineStep+i*step] = uint8(sum / (2*r + 1))
				sum += at(i+r+1) - at(i-r)
			}
		}
		return dst
	}
	out := image.NewGray(m.Rect)
	out.Pix = pass(pass(m.Pix, w, h, 1, w), h, w, w, 1)
	return out
}
