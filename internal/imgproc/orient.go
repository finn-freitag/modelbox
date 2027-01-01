package imgproc

import (
	"bytes"
	"encoding/binary"
	"image"
)

// Turned reports whether a JPEG has to be turned or mirrored to be displayed,
// as cameras note in its EXIF data.
func Turned(data []byte) bool { return orientation(data) > 1 }

// Upright returns a picture with the orientation from its EXIF data applied;
// others are returned unchanged. The result is a JPEG of high quality, or
// lossless a (much larger) PNG.
func Upright(data []byte, lossless bool) ([]byte, error) {
	o := orientation(data)
	if o <= 1 {
		return data, nil
	}
	img, err := Decode(data)
	if err != nil {
		return nil, err
	}
	format := "jpeg"
	if lossless {
		format = "png"
	}
	return Encode(orient(img, o), format, 96)
}

// orientation reads the EXIF orientation (1 to 8) of a JPEG; 0 = none.
func orientation(data []byte) int {
	if !bytes.HasPrefix(data, []byte{0xff, 0xd8}) {
		return 0
	}
	for at := 2; at+4 <= len(data) && data[at] == 0xff; {
		marker, n := data[at+1], int(binary.BigEndian.Uint16(data[at+2:]))
		if marker == 0xda || n < 2 || at+2+n > len(data) { // the image data begins
			return 0
		}
		seg := data[at+4 : at+2+n]
		if tiff, ok := bytes.CutPrefix(seg, []byte("Exif\x00\x00")); ok && marker == 0xe1 {
			return tiffOrientation(tiff)
		}
		at += 2 + n
	}
	return 0
}

func tiffOrientation(b []byte) int {
	var order binary.ByteOrder = binary.BigEndian
	switch {
	case len(b) < 8:
		return 0
	case b[0] == 'I':
		order = binary.LittleEndian
	}
	at := int64(order.Uint32(b[4:]))
	if at+2 > int64(len(b)) {
		return 0
	}
	n := int64(order.Uint16(b[at:]))
	for i := range n {
		e := at + 2 + i*12
		if e+12 > int64(len(b)) {
			return 0
		}
		if order.Uint16(b[e:]) == 0x0112 {
			if v := int(order.Uint16(b[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 0
		}
	}
	return 0
}

// orient applies an EXIF orientation.
func orient(img *image.NRGBA, o int) *image.NRGBA {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	ow, oh := w, h
	if o >= 5 {
		ow, oh = h, w
	}
	out := image.NewNRGBA(image.Rect(0, 0, ow, oh))
	for y := range oh {
		for x := range ow {
			sx, sy := x, y
			if o >= 5 {
				sx, sy = y, x
			}
			switch o {
			case 2, 7, 3, 8:
				sx = w - 1 - sx
			}
			switch o {
			case 3, 4, 6, 7:
				sy = h - 1 - sy
			}
			copy(out.Pix[out.PixOffset(x, y):][:4], img.Pix[img.PixOffset(sx, sy):][:4])
		}
	}
	return out
}
