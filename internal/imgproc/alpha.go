package imgproc

import (
	"image"
	"image/draw"

	xdraw "golang.org/x/image/draw"
)

// SplitAlpha makes img opaque and returns its transparency, for models that
// only know RGB; nil if img was opaque. The hidden colours of transparent areas
// are often black, which would show as a dark line around the object after
// scaling: they are replaced by the colours next to them.
func SplitAlpha(img *image.NRGBA) *image.Gray {
	if img.Opaque() {
		return nil
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	// A small copy spreads the visible colours: scaling weights them by alpha.
	small := image.NewNRGBA(image.Rect(0, 0, (w+15)/16, (h+15)/16))
	xdraw.BiLinear.Scale(small, small.Rect, img, img.Rect, draw.Src, nil)
	fill := image.NewNRGBA(image.Rect(0, 0, w, h))
	xdraw.BiLinear.Scale(fill, fill.Rect, small, small.Rect, draw.Src, nil)
	alpha := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		src, f, a := img.Pix[y*img.Stride:], fill.Pix[y*fill.Stride:], alpha.Pix[y*alpha.Stride:]
		for x := range w {
			p, q := src[4*x:4*x+4], f[4*x:4*x+4]
			a[x] = p[3]
			if p[3] == 0 {
				if copy(p, q); q[3] == 0 {
					p[0], p[1], p[2] = 255, 255, 255
				}
			}
			p[3] = 255
		}
	}
	return alpha
}

// JoinAlpha gives img the transparency of SplitAlpha, scaled to its size.
func JoinAlpha(img *image.NRGBA, alpha *image.Gray) {
	a := alpha
	if a.Rect.Size() != img.Rect.Size() {
		a = image.NewGray(image.Rect(0, 0, img.Rect.Dx(), img.Rect.Dy()))
		xdraw.CatmullRom.Scale(a, a.Rect, alpha, alpha.Rect, draw.Src, nil)
	}
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			img.Pix[y*img.Stride+4*x+3] = a.Pix[y*a.Stride+x]
		}
	}
}

// Flatten puts img on a white background.
func Flatten(img *image.NRGBA) {
	for i := 0; i+3 < len(img.Pix); i += 4 {
		p := img.Pix[i : i+4]
		for c := range 3 {
			p[c] = uint8((int(p[c])*int(p[3]) + 255*(255-int(p[3])) + 127) / 255)
		}
		p[3] = 255
	}
}
