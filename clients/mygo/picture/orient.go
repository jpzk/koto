package picture

import "encoding/binary"

// Orientation is the EXIF orientation of data, a file of type mime: 1 to 8, or
// 0 when it has none that can be read.
func Orientation(data []byte, mime string) int {
	switch mime {
	case "image/jpeg":
		for i := 2; i+4 <= len(data) && data[i] == 0xff; {
			m, n := data[i+1], int(binary.BigEndian.Uint16(data[i+2:]))
			if m == 0xff {
				i++
				continue
			}
			if m == 0xda || n < 2 || i+2+n > len(data) {
				return 0
			}
			if p := data[i+4 : i+2+n]; m == 0xe1 && len(p) > 6 && string(p[:6]) == "Exif\x00\x00" {
				return tiffOrientation(p[6:])
			}
			i += 2 + n
		}
	case "image/png":
		return chunkOrientation(data, 8, "eXIf", binary.BigEndian, 4, 0, 4)
	case "image/webp":
		return chunkOrientation(data, 12, "EXIF", binary.LittleEndian, 0, 4, 0)
	}
	return 0
}

// chunkOrientation looks through the chunks from at on for one of kind. The
// kind and the length are kindAt and lenAt into the 8 bytes in front of the
// content, tail bytes follow it; webp's are padded to an even length.
func chunkOrientation(b []byte, at int, kind string, order binary.ByteOrder, kindAt, lenAt, tail int) int {
	for at+8 <= len(b) {
		n := int64(order.Uint32(b[at+lenAt:]))
		if n > int64(len(b)-at-8) {
			return 0
		}
		if string(b[at+kindAt:at+kindAt+4]) == kind {
			return tiffOrientation(b[at+8 : at+8+int(n)])
		}
		if tail == 0 {
			n += n & 1
		}
		at += 8 + int(n) + tail
	}
	return 0
}

// tiffOrientation reads the first directory of TIFF data, what EXIF is.
func tiffOrientation(t []byte) int {
	if len(t) > 6 && string(t[:6]) == "Exif\x00\x00" { // some webp writers
		t = t[6:]
	}
	if len(t) < 8 {
		return 0
	}
	var order binary.ByteOrder = binary.LittleEndian
	switch string(t[:4]) {
	case "II*\x00":
	case "MM\x00*":
		order = binary.BigEndian
	default:
		return 0
	}
	at := int64(order.Uint32(t[4:]))
	if at+2 > int64(len(t)) {
		return 0
	}
	n := int(order.Uint16(t[at:]))
	for e := t[at+2:]; n > 0 && len(e) >= 12; e, n = e[12:], n-1 {
		if order.Uint16(e) == 0x112 && order.Uint16(e[2:]) == 3 {
			if o := int(order.Uint16(e[8:])); o >= 1 && o <= 8 {
				return o
			}
			return 0
		}
	}
	return 0
}
