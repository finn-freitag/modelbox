package imgproc

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

// photo returns a 48x32 JPEG whose top left quarter is red, with an EXIF
// orientation.
func photo(t *testing.T, o uint16, order binary.ByteOrder) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 48, 32))
	for y := range 32 {
		for x := range 48 {
			c := color.NRGBA{0, 0, 255, 255}
			if x < 24 && y < 16 {
				c = color.NRGBA{255, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	b, err := Encode(img, "jpeg", 95)
	if err != nil {
		t.Fatal(err)
	}
	var e bytes.Buffer
	e.WriteString("Exif\x00\x00")
	if order == binary.LittleEndian {
		e.WriteString("II")
	} else {
		e.WriteString("MM")
	}
	w := func(v any) { _ = binary.Write(&e, order, v) }
	w(uint16(42))
	w(uint32(8))
	w(uint16(2))
	w([]uint16{0x010f, 2}) // some other entry first
	w([]uint32{1, 0})
	w([]uint16{0x0112, 3})
	w(uint32(1))
	w([]uint16{o, 0})
	w(uint32(0))
	seg := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(e.Len()+2))
	return append(append(bytes.Clone(b[:2]), append(seg, e.Bytes()...)...), b[2:]...)
}

func TestUpright(t *testing.T) {
	// Where the red quarter of the stored picture is displayed.
	for o, want := range map[uint16]struct {
		w, h        int
		right, down bool
	}{1: {48, 32, false, false}, 2: {48, 32, true, false}, 3: {48, 32, true, true}, 4: {48, 32, false, true},
		5: {32, 48, false, false}, 6: {32, 48, true, false}, 7: {32, 48, true, true}, 8: {32, 48, false, true}} {
		for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
			b := photo(t, o, order)
			if Turned(b) != (o != 1) {
				t.Errorf("%d: Turned = %v", o, Turned(b))
			}
			for _, lossless := range []bool{true, false} {
				up, err := Upright(b, lossless)
				if err != nil {
					t.Fatal(err)
				}
				if Turned(up) {
					t.Errorf("%d: still turned", o)
				}
				img, err := Decode(up)
				if err != nil || img.Rect.Dx() != want.w || img.Rect.Dy() != want.h {
					t.Fatalf("%d: %v %v", o, err, img.Rect)
				}
				x, y := want.w/4, want.h/4
				if want.right {
					x = want.w - 1 - x
				}
				if want.down {
					y = want.h - 1 - y
				}
				if c := img.NRGBAAt(x, y); c.R < 200 || c.B > 60 {
					t.Errorf("%d: red is not at %d,%d (%v)", o, x, y, c)
				}
			}
		}
	}
	// Broken EXIF data must not hurt.
	b := photo(t, 6, binary.BigEndian)
	for n := range min(len(b), 120) {
		Turned(b[:n])
		c := bytes.Clone(b)
		c[n] = 0xff
		Turned(c)
	}
	if Turned([]byte("\x89PNG\r\n\x1a\n")) || Turned(nil) {
		t.Error("not a JPEG")
	}
}
