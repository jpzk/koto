package backend

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

// Image is an optional attachment of Send, without the metadata of the file
// it came from. Its fields are private so that NewImage, which removes the
// metadata, is the only way to get bytes into one: Send cannot be handed a
// file as it was picked.
type Image struct {
	data     []byte
	mime     string
	personal bool
}

// Data is the image file without metadata. Don't change it.
func (i Image) Data() []byte { return i.data }

// Mime is the image's type.
func (i Image) Mime() string { return i.mime }

// PersonalRemoved says that the original held EXIF, XMP or IPTC data, the
// blocks that carry place, time and device.
func (i Image) PersonalRemoved() bool { return i.personal }

// NewImage copies data (a jpeg, png, webp or gif, as mime says) without its
// metadata. The container is rewritten from a list of what decoding needs,
// so an unknown block goes; the compressed pixels are copied as they are.
// The one thing kept is the EXIF orientation when it is 2 to 8, alone in a
// new EXIF block. A file that cannot be followed to its end is an error.
func NewImage(data []byte, mime string) (Image, error) {
	var f func([]byte) ([]byte, bool, error)
	switch mime {
	case "image/jpeg":
		f = stripJPEG
	case "image/png":
		f = stripPNG
	case "image/webp":
		f = stripWebP
	case "image/gif":
		f = stripGIF
	default:
		return Image{}, fmt.Errorf("not sent: cannot remove the metadata of type %q", mime)
	}
	out, personal, err := f(data)
	if err != nil {
		return Image{}, fmt.Errorf("not sent: its metadata cannot be removed safely (%w)", err)
	}
	return Image{data: out, mime: mime, personal: personal}, nil
}

var errCut = errors.New("the file is cut short")

const exifHead = "Exif\x00\x00"

// readExif reads TIFF data, what every EXIF block holds: the orientation
// (0 when there is none), and whether there is anything besides it.
func readExif(t []byte) (orient int, more bool) {
	if len(t) < 8 {
		return 0, len(t) > 0
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0, true
	}
	ifd := uint64(bo.Uint32(t[4:]))
	if ifd < 8 || ifd+2 > uint64(len(t)) {
		return 0, true
	}
	n := int(bo.Uint16(t[ifd:]))
	more = n != 1 || len(t) != len(orientTIFF(1))
	for e := int(ifd) + 2; n > 0 && e+12 <= len(t); e, n = e+12, n-1 {
		if bo.Uint16(t[e:]) == 0x0112 && bo.Uint16(t[e+2:]) == 3 {
			if o := int(bo.Uint16(t[e+8:])); o >= 1 && o <= 8 {
				return o, more
			}
			return 0, more
		}
	}
	return 0, true
}

// orientTIFF is TIFF data with the orientation tag and nothing else.
func orientTIFF(o int) []byte {
	return []byte{'I', 'I', '*', 0, 8, 0, 0, 0, // header, first directory at 8
		1, 0, // one entry
		0x12, 0x01, 3, 0, 1, 0, 0, 0, byte(o), 0, 0, 0, // orientation, SHORT, count 1
		0, 0, 0, 0} // no next directory
}

// ---- JPEG

func jpegSeg(out []byte, marker byte, p []byte) []byte {
	out = append(out, 0xff, marker, byte((len(p)+2)>>8), byte(len(p)+2))
	return append(out, p...)
}

func stripJPEG(b []byte) ([]byte, bool, error) {
	if len(b) < 2 || b[0] != 0xff || b[1] != 0xd8 {
		return nil, false, errors.New("no jpeg start")
	}
	var (
		body                                = make([]byte, 0, len(b))
		jfif, exifSeen, personal, sof, scan bool
		orient                              int
	)
	for i := 2; ; {
		// To the next marker, over stray bytes as decoders do; they go.
		j := bytes.IndexByte(b[i:], 0xff)
		if j < 0 {
			return nil, false, errCut
		}
		for i += j; i < len(b) && b[i] == 0xff; i++ {
		}
		if i >= len(b) {
			return nil, false, errCut
		}
		m := b[i]
		i++
		switch {
		case m == 0xd9: // the end: whatever follows goes
			if !scan {
				return nil, false, errors.New("a jpeg without a picture")
			}
			out := make([]byte, 0, len(body)+64)
			out = append(out, 0xff, 0xd8)
			if jfif { // version 1.1, no density, no thumbnail
				out = jpegSeg(out, 0xe0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))
			}
			if orient > 1 {
				out = jpegSeg(out, 0xe1, append([]byte(exifHead), orientTIFF(orient)...))
			}
			out = append(out, body...)
			return append(out, 0xff, 0xd9), personal, nil
		case m == 0x01 || m >= 0xd0 && m <= 0xd7: // no length, no use between segments
			continue
		case m < 0xc0 || m == 0xc8 || m == 0xd8 || m == 0xde || m == 0xdf || m >= 0xf0 && m != 0xfe:
			return nil, false, fmt.Errorf("unexpected jpeg marker %#02x", m)
		}
		if len(b)-i < 2 {
			return nil, false, errCut
		}
		n := int(binary.BigEndian.Uint16(b[i:]))
		if n < 2 || n > len(b)-i {
			return nil, false, errCut
		}
		p := b[i+2 : i+n]
		i += n
		switch {
		case m == 0xe0:
			jfif = jfif || bytes.HasPrefix(p, []byte("JFIF\x00"))
		case m == 0xe1 && bytes.HasPrefix(p, []byte(exifHead)):
			o, more := readExif(p[len(exifHead):])
			if !exifSeen && !scan { // the first counts, as in viewers
				orient, exifSeen = o, true
			}
			personal = personal || more
		case m == 0xe1 || m == 0xed: // XMP, IPTC
			personal = true
		case m == 0xee && len(p) >= 12 && bytes.HasPrefix(p, []byte("Adobe")):
			// How the colours are coded is its last byte.
			body = jpegSeg(body, m, append([]byte("Adobe\x00\x64\x00\x00\x00\x00"), p[11]))
		case m >= 0xe0: // other application segments, comments
		default:
			if !jpegSegOK(m, p) {
				return nil, false, fmt.Errorf("a broken jpeg segment %#02x", m)
			}
			isSOF := m <= 0xcf && m != 0xc4 && m != 0xcc
			if isSOF && sof || m == 0xda && !sof {
				return nil, false, errors.New("jpeg segments out of order")
			}
			sof = sof || isSOF
			body = jpegSeg(body, m, p)
			if m != 0xda {
				break
			}
			scan = true
			// The scan runs to the next marker that is not a restart.
			end := i
			for {
				j := bytes.IndexByte(b[end:], 0xff)
				if j < 0 || end+j+1 >= len(b) {
					return nil, false, errCut
				}
				end += j
				if c := b[end+1]; c != 0 && (c < 0xd0 || c > 0xd7) {
					break
				}
				end += 2
			}
			body = append(body, b[i:end]...)
			i = end
		}
	}
}

// jpegSegOK says that p is exactly as long as what a kept segment of this
// kind declares, so nothing rides along behind it.
func jpegSegOK(m byte, p []byte) bool {
	switch m {
	case 0xc4: // Huffman tables
		for len(p) > 0 {
			if len(p) < 17 {
				return false
			}
			n := 17
			for _, c := range p[1:17] {
				n += int(c)
			}
			if n > len(p) {
				return false
			}
			p = p[n:]
		}
		return true
	case 0xdb: // quantization tables
		for len(p) > 0 {
			n := 65
			if p[0]>>4 != 0 {
				n = 129
			}
			if n > len(p) {
				return false
			}
			p = p[n:]
		}
		return true
	case 0xcc: // arithmetic coding conditions
		return len(p)%2 == 0 && len(p) <= 64
	case 0xda: // scan header
		return len(p) > 0 && len(p) == 4+2*int(p[0])
	case 0xdc, 0xdd: // number of lines, restart interval
		return len(p) == 2
	default: // frame header
		return len(p) >= 6 && len(p) == 6+3*int(p[5])
	}
}

// ---- PNG

const pngHead = "\x89PNG\r\n\x1a\n"

func pngChunk(out []byte, kind string, p []byte) []byte {
	out = binary.BigEndian.AppendUint32(out, uint32(len(p)))
	at := len(out)
	out = append(append(out, kind...), p...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[at:]))
}

func stripPNG(b []byte) ([]byte, bool, error) {
	if !bytes.HasPrefix(b, []byte(pngHead)) {
		return nil, false, errors.New("no png start")
	}
	var (
		body                             = make([]byte, 0, len(b))
		ihdr                             []byte
		personal, plte, trns, idat, anim bool
		orient                           int
	)
	for i := len(pngHead); ; {
		if len(b)-i < 12 {
			return nil, false, errCut
		}
		size := binary.BigEndian.Uint32(b[i:])
		if uint64(size) > uint64(len(b)-i-12) {
			return nil, false, errCut
		}
		end := i + 8 + int(size)
		kind, p := string(b[i+4:i+8]), b[i+8:end]
		if ihdr == nil && kind != "IHDR" {
			return nil, false, errors.New("a png without its header")
		}
		ok := true
		switch kind {
		case "IHDR":
			ok = ihdr == nil && len(p) == 13
			ihdr = p
		case "PLTE":
			ok = !plte && !idat && len(p)%3 == 0 && len(p) <= 768
			plte = true
		case "tRNS":
			switch ihdr[9] {
			case 0:
				ok = len(p) == 2
			case 2:
				ok = len(p) == 6
			default:
				ok = len(p) <= 256
			}
			ok = ok && !trns && !idat
			trns = true
		case "IDAT":
			idat = true
		case "acTL":
			ok = len(p) == 8 && !anim && !idat
			anim = true
		case "fcTL":
			ok = len(p) == 26 && anim
		case "fdAT":
			ok = len(p) >= 4 && anim && idat
		case "IEND": // whatever follows goes
			if !idat {
				return nil, false, errors.New("a png without a picture")
			}
			out := make([]byte, 0, len(body)+128)
			out = pngChunk(append(out, pngHead...), "IHDR", ihdr)
			if orient > 1 {
				out = pngChunk(out, "eXIf", orientTIFF(orient))
			}
			return pngChunk(append(out, body...), "IEND", nil), personal, nil
		case "eXIf":
			o, more := readExif(p)
			orient, personal = o, personal || more
		case "tEXt", "zTXt", "iTXt":
			personal = personal || bytes.HasPrefix(p, []byte("XML:com.adobe.xmp")) ||
				bytes.HasPrefix(p, []byte("Raw profile type "))
		default:
			// A lower-case first letter is a chunk a decoder may skip.
			ok = kind[0]&0x20 != 0
		}
		if !ok {
			return nil, false, fmt.Errorf("a broken or unknown png chunk %q", kind)
		}
		switch kind {
		case "PLTE", "tRNS", "IDAT", "acTL", "fcTL", "fdAT":
			if crc32.ChecksumIEEE(b[i+4:end]) != binary.BigEndian.Uint32(b[end:]) {
				return nil, false, fmt.Errorf("a damaged png chunk %q", kind)
			}
			body = append(body, b[i:end+4]...)
		case "IHDR":
			if crc32.ChecksumIEEE(b[i+4:end]) != binary.BigEndian.Uint32(b[end:]) {
				return nil, false, errors.New("a damaged png header")
			}
		}
		i = end + 4
	}
}

// ---- WebP

// VP8X flags that stay: the picture is animated, has alpha.
const (
	webpAnim  = 0x02
	webpExif  = 0x08
	webpAlpha = 0x10
)

func riffChunk(out []byte, kind string, p []byte) []byte {
	out = binary.LittleEndian.AppendUint32(append(out, kind...), uint32(len(p)))
	out = append(out, p...)
	if len(p)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

// eachRIFF calls f with every chunk of b.
func eachRIFF(b []byte, f func(kind string, p []byte) error) error {
	for len(b) > 0 {
		if len(b) < 8 {
			return errCut
		}
		size := binary.LittleEndian.Uint32(b[4:])
		if uint64(size) > uint64(len(b)-8) {
			return errCut
		}
		n := int(size)
		if err := f(string(b[:4]), b[8:8+n]); err != nil {
			return err
		}
		b = b[min(len(b), 8+n+n%2):]
	}
	return nil
}

// webpPicture collects one picture's chunks: at most one alpha plane and
// then exactly one bitstream. Others are not taken.
type webpPicture struct {
	out         []byte
	alpha, done bool
}

func (w *webpPicture) take(kind string, p []byte) error {
	switch kind {
	case "ALPH":
		if w.alpha || w.done {
			return errors.New("webp chunks out of order")
		}
		w.alpha = true
	case "VP8 ", "VP8L":
		if w.done {
			return errors.New("a second picture in the webp")
		}
		w.done = true
	default:
		return nil
	}
	w.out = riffChunk(w.out, kind, p)
	return nil
}

func stripWebP(b []byte) ([]byte, bool, error) {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return nil, false, errors.New("no webp start")
	}
	size := uint64(binary.LittleEndian.Uint32(b[4:]))
	if size < 4 || size+8 > uint64(len(b)) {
		return nil, false, errCut
	}
	var (
		head, anim, frames, exif []byte
		pic                      webpPicture
		personal                 bool
		orient                   int
	)
	first := true
	err := eachRIFF(b[12:size+8], func(kind string, p []byte) error {
		was := first
		first = false
		animated := head != nil && head[0]&webpAnim != 0
		switch kind {
		case "VP8X":
			if !was || len(p) != 10 {
				return errors.New("a broken webp header")
			}
			head = append([]byte{p[0] & (webpAnim | webpAlpha), 0, 0, 0}, p[4:]...)
		case "EXIF":
			o, more := readExif(bytes.TrimPrefix(p, []byte(exifHead)))
			orient, personal = o, personal || more
		case "XMP ":
			personal = true
		case "ANIM":
			if !animated {
				return nil
			}
			if anim != nil || len(p) != 6 {
				return errors.New("a broken webp animation")
			}
			anim = riffChunk(nil, kind, p)
		case "ANMF":
			if !animated {
				return nil
			}
			if anim == nil || len(p) < 16 {
				return errors.New("a broken webp animation")
			}
			var f webpPicture
			f.out = append(f.out, p[:16]...) // place, size, duration
			if err := eachRIFF(p[16:], f.take); err != nil {
				return err
			}
			if !f.done {
				return errors.New("a webp frame without a picture")
			}
			frames = riffChunk(frames, kind, f.out)
		default:
			if !animated {
				return pic.take(kind, p)
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if !pic.done && frames == nil {
		return nil, false, errors.New("a webp without a picture")
	}
	out := append(make([]byte, 0, size+8), "RIFF\x00\x00\x00\x00WEBP"...)
	if head != nil {
		if orient > 1 {
			head[0] |= webpExif
			exif = riffChunk(nil, "EXIF", orientTIFF(orient))
		}
		out = riffChunk(out, "VP8X", head)
	}
	for _, p := range [][]byte{anim, frames, pic.out, exif} {
		out = append(out, p...)
	}
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
	return out, personal, nil
}

// ---- GIF

func stripGIF(b []byte) ([]byte, bool, error) {
	if len(b) < 13 || string(b[:6]) != "GIF87a" && string(b[:6]) != "GIF89a" {
		return nil, false, errors.New("no gif start")
	}
	// table is the size of the colour table the packed byte declares.
	table := func(packed byte) int {
		if packed&0x80 == 0 {
			return 0
		}
		return 3 << (packed&7 + 1)
	}
	// blocks is where the run of sub-blocks at i ends, its end mark included.
	blocks := func(i int) (int, error) {
		for i < len(b) {
			n := int(b[i])
			i += 1 + n
			if n == 0 {
				return i, nil
			}
		}
		return 0, errCut
	}
	i := 13 + table(b[10])
	if i > len(b) {
		return nil, false, errCut
	}
	out := append(make([]byte, 0, len(b)), b[:i]...)
	out[12] = 0 // the pixel aspect ratio
	var (
		control        []byte // timing and transparency of the next picture
		picture, loops bool
		personal       bool
	)
	for {
		if i >= len(b) {
			return nil, false, errCut
		}
		switch b[i] {
		case 0x3b: // the end: whatever follows goes
			if !picture {
				return nil, false, errors.New("a gif without a picture")
			}
			return append(out, 0x3b), personal, nil
		case 0x2c:
			if len(b)-i < 10 {
				return nil, false, errCut
			}
			end, err := blocks(i + 10 + table(b[i+9]) + 1)
			if err != nil {
				return nil, false, err
			}
			out = append(append(out, control...), b[i:end]...)
			control, picture, i = nil, true, end
		case 0x21:
			if len(b)-i < 3 {
				return nil, false, errCut
			}
			end, err := blocks(i + 2)
			if err != nil {
				return nil, false, err
			}
			p := b[i+2 : end] // sub-blocks
			switch b[i+1] {
			case 0xf9:
				if len(p) != 6 || p[0] != 4 {
					return nil, false, errors.New("a broken gif timing block")
				}
				control = b[i:end]
			case 0x01: // drawn text: goes, with the timing that was for it
				control = nil
			case 0xff:
				name := ""
				if p[0] == 11 {
					name = string(p[1:12])
				}
				switch {
				case name == "XMP DataXMP":
					personal = true
				case (name == "NETSCAPE2.0" || name == "ANIMEXTS1.0") && !loops && len(p) >= 17 && p[12] == 3 && p[13] == 1:
					loops = true
					out = append(append(append(out, 0x21, 0xff), p[:16]...), 0)
				}
			}
			i = end
		default:
			return nil, false, fmt.Errorf("an unexpected gif block %#02x", b[i])
		}
	}
}
