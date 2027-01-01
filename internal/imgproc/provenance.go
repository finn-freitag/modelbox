package imgproc

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
)

// XMP with the IPTC digital source type, which marks pictures made with AI in
// a machine-readable way.
const xmp = `<?xpacket begin="` + "\ufeff" + `" id="W5M0MpCehiHzreSzNTczkc9d"?><x:xmpmeta xmlns:x="adobe:ns:meta/">` +
	`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about="" ` +
	`xmlns:Iptc4xmpExt="http://iptc.org/std/Iptc4xmpExt/2008-02-29/" xmlns:xmp="http://ns.adobe.com/xap/1.0/" ` +
	`xmp:CreatorTool="modelbox" Iptc4xmpExt:DigitalSourceType="http://cv.iptc.org/newscodes/digitalsourcetype/`

const xmpEnd = `"/></rdf:RDF></x:xmpmeta><?xpacket end="r"?>`

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// MarkAI writes into a PNG or JPEG that it was generated, or for edits partly
// generated, by an AI model. Other formats are returned unchanged.
func MarkAI(data []byte, edited bool) []byte {
	kind := "trainedAlgorithmicMedia"
	if edited {
		kind = "compositeWithTrainedAlgorithmicMedia"
	}
	meta := xmp + kind + xmpEnd
	const ihdrEnd = 8 + 8 + 13 + 4
	switch {
	case bytes.HasPrefix(data, pngMagic) && len(data) > ihdrEnd:
		// An iTXt chunk right after IHDR.
		chunk := append([]byte("iTXtXML:com.adobe.xmp\x00\x00\x00\x00\x00"), meta...)
		var ins []byte
		ins = binary.BigEndian.AppendUint32(ins, uint32(len(chunk)-4))
		ins = append(ins, chunk...)
		ins = binary.BigEndian.AppendUint32(ins, crc32.ChecksumIEEE(chunk))
		return insert(data, ihdrEnd, ins)
	case bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}):
		// An APP1 segment; a JFIF header has to stay first.
		at := 2
		if data[3] == 0xe0 && len(data) > 6 {
			at = 4 + int(binary.BigEndian.Uint16(data[4:]))
		}
		if at > len(data) {
			return data
		}
		seg := append([]byte("http://ns.adobe.com/xap/1.0/\x00"), meta...)
		ins := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(seg)+2))
		return insert(data, at, append(ins, seg...))
	}
	return data
}

func insert(data []byte, at int, ins []byte) []byte {
	out := make([]byte, 0, len(data)+len(ins))
	out = append(out, data[:at]...)
	out = append(out, ins...)
	return append(out, data[at:]...)
}
