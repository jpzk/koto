// Package dirtyimg makes image files full of metadata, as phones and
// editors leave them, for the tests of its removal (Go tests and the e2e
// driver). The client itself does not import it.
package dirtyimg

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
)

//go:embed base.webp
var baseWebP []byte

// W and H are the size of the pictures made here (not of the webp).
const W, H = 48, 32

// GPS is the latitude as EXIF holds it, 48 deg 8 min 14.61 s.
var GPS = []byte{48, 0, 0, 0, 1, 0, 0, 0, 8, 0, 0, 0, 1, 0, 0, 0, 0xb5, 5, 0, 0, 100, 0, 0, 0}

// File is one image with metadata in it.
type File struct {
	Name, Mime string
	Data       []byte
	// Gone are byte strings that Data has and its clean copy must not.
	Gone []string
}

// Left are the strings of f.Gone that are in b.
func (f File) Left(b []byte) (out []string) {
	for _, s := range f.Gone {
		if bytes.Contains(b, []byte(s)) {
			out = append(out, s)
		}
	}
	return out
}

// All is one file per format, with EXIF orientation o where there is EXIF.
func All(o int) []File { return []File{JPEG(o), PNG(o), WebP(o), GIF()} }

// Picture has a different colour in every corner and a gradient, so a turn,
// a flip or a changed pixel shows.
func Picture() *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, W, H))
	for y := range H {
		for x := range W {
			c := color.RGBA{uint8(x * 5), uint8(y * 7), 90, 255}
			switch {
			case x < W/3 && y < H/3:
				c = color.RGBA{230, 20, 20, 255}
			case x > W*2/3 && y < H/3:
				c = color.RGBA{20, 230, 20, 255}
			case x < W/3 && y > H*2/3:
				c = color.RGBA{20, 20, 230, 255}
			}
			m.Set(x, y, c)
		}
	}
	return m
}

// EXIF is TIFF data with orientation o (0: no such tag), device, time,
// place, a user comment and a thumbnail.
func EXIF(o int) []byte {
	le := binary.LittleEndian
	type tag struct {
		id, kind uint16
		n        uint32
		val      []byte
	}
	str := func(id uint16, s string) tag { return tag{id, 2, uint32(len(s) + 1), append([]byte(s), 0)} }
	num := func(id uint16, v uint32) tag { return tag{id, 4, 1, le.AppendUint32(nil, v)} }
	// dir lays the tags out at offset at, long values behind them.
	dir := func(at int, next uint32, tags ...tag) []byte {
		b := le.AppendUint16(nil, uint16(len(tags)))
		tail := at + 2 + 12*len(tags) + 4
		var vals []byte
		for _, t := range tags {
			b = le.AppendUint32(le.AppendUint16(le.AppendUint16(b, t.id), t.kind), t.n)
			if len(t.val) <= 4 {
				b = append(b, append(t.val, 0, 0, 0, 0)[:4]...)
				continue
			}
			b = le.AppendUint32(b, uint32(tail+len(vals)))
			vals = append(vals, t.val...)
			if len(vals)%2 == 1 {
				vals = append(vals, 0)
			}
		}
		return append(le.AppendUint32(b, next), vals...)
	}
	thumb := []byte("\xff\xd8\xff\xdbMARK-thumbnail\xff\xd9")
	main := func(sub, gps, next uint32) []byte {
		tags := []tag{str(0x010f, "MARK-make"), str(0x0110, "MARK-model")}
		if o > 0 {
			tags = append(tags, tag{0x0112, 3, 1, []byte{byte(o), 0}})
		}
		return dir(8, next, append(tags, str(0x0132, "2026:12:24 18:30:00"), num(0x8769, sub), num(0x8825, gps))...)
	}
	sub := func(at int) []byte {
		return dir(at, 0, str(0x9003, "2026:12:24 18:30:01"), tag{0x927c, 7, 14, []byte("MARK-makernote")},
			str(0xa431, "MARK-serial"))
	}
	gps := func(at int) []byte {
		return dir(at, 0, tag{1, 2, 2, []byte("N\x00")}, tag{2, 5, 3, GPS}, str(0x1c, "MARK-gps-area"))
	}
	atSub := 8 + len(main(0, 0, 0))
	atGPS := atSub + len(sub(atSub))
	atThumb := atGPS + len(gps(atGPS))
	ifd1 := func(at uint32) []byte { return dir(atThumb, 0, num(0x0201, at), num(0x0202, uint32(len(thumb)))) }
	b := append([]byte("II*\x00\x08\x00\x00\x00"), main(uint32(atSub), uint32(atGPS), uint32(atThumb))...)
	b = append(append(b, sub(atSub)...), gps(atGPS)...)
	b = append(b, ifd1(uint32(atThumb+len(ifd1(0))))...)
	return append(b, thumb...)
}

var exifMarks = []string{"MARK-make", "MARK-model", "2026:12:24", "MARK-makernote", "MARK-serial",
	string(GPS), "MARK-gps-area", "MARK-thumbnail"}

const xmp = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:li>MARK-xmp</rdf:li></x:xmpmeta>`

// video stands for a motion photo's clip behind the picture.
const video = "\x00\x00\x00\x18ftypmp42MARK-video"

func seg(m byte, p string) []byte {
	return append([]byte{0xff, m, byte((len(p) + 2) >> 8), byte(len(p) + 2)}, p...)
}

// JPEGWith puts metadata and then extra segments into a jpeg file.
func JPEGWith(base []byte, o int, extra ...[]byte) File {
	b := []byte{0xff, 0xd8}
	for _, s := range [][]byte{
		seg(0xe0, "JFIF\x00\x01\x02\x01\x01\x2c\x01\x2c\x01\x01\x4d\x4a\x4b"), // 300 dpi, a 1x1 thumbnail
		seg(0xe1, "Exif\x00\x00"+string(EXIF(o))),
		seg(0xe1, "http://ns.adobe.com/xap/1.0/\x00"+xmp),
		seg(0xe2, "ICC_PROFILE\x00\x01\x01MARK-icc"),
		seg(0xe2, "MPF\x00MARK-mpf"),
		seg(0xe5, "MARK-maker-app5"),
		seg(0xed, "Photoshop 3.0\x008BIM\x04\x04MARK-iptc"),
		seg(0xfe, "MARK-comment"),
	} {
		b = append(b, s...)
	}
	b = append(append(b, bytes.Join(extra, nil)...), base[2:]...)
	b = append(append(append(b, "\xff\xd8\xff\xe1"...), "MARK-second-image\xff\xd9"...), video...)
	return File{"photo.jpg", "image/jpeg", b, append([]string{"http://ns.adobe.com", "MARK-xmp", "ICC_PROFILE",
		"MARK-icc", "MPF\x00", "MARK-mpf", "MARK-maker-app5", "8BIM", "MARK-iptc", "MARK-comment",
		"MARK-second-image", "MARK-video", "\x01\x2c\x01\x2c"}, exifMarks...)}
}

// JPEG is a phone photo.
func JPEG(o int) File {
	var b bytes.Buffer
	_ = jpeg.Encode(&b, Picture(), &jpeg.Options{Quality: 90})
	return JPEGWith(b.Bytes(), o)
}

func pngChunk(kind, p string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(p)))
	b = append(append(b, kind...), p...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
}

// PNG is an animated png (two frames) with every kind of side chunk.
func PNG(o int) File {
	var enc bytes.Buffer
	_ = png.Encode(&enc, Picture())
	src := enc.Bytes()
	var idat []byte
	b := append([]byte{}, src[:33]...) // signature, IHDR
	for i := 33; i < len(src); {
		n := int(binary.BigEndian.Uint32(src[i:]))
		if string(src[i+4:i+8]) == "IDAT" {
			idat = append(idat, src[i+8:i+8+n]...)
		}
		i += 12 + n
	}
	fctl := func(seq byte) string {
		return "\x00\x00\x00" + string(rune(seq)) + "\x00\x00\x00\x30\x00\x00\x00\x20" + strings.Repeat("\x00", 8) + "\x00\x01\x00\x0a\x00\x00"
	}
	half := len(idat) / 2
	for _, c := range [][2]string{
		{"gAMA", "\x00\x00\xb1\x8f"}, {"cHRM", strings.Repeat("\x00\x00\x7a\x26", 8)}, {"sRGB", "\x00"},
		{"cICP", "\x0c\x0d\x00\x01"}, {"iCCP", "MARK-icc\x00\x00x"}, {"pHYs", "\x00\x00\x2e\x23\x00\x00\x2e\x23\x01"},
		{"tIME", "\x07\xea\x0c\x18\x12\x1e\x00"}, {"tEXt", "Comment\x00MARK-comment"}, {"zTXt", "Author\x00\x00MARK-ztxt"},
		{"iTXt", "XML:com.adobe.xmp\x00\x00\x00\x00\x00" + xmp}, {"eXIf", string(EXIF(o))}, {"prVt", "MARK-private"},
		{"acTL", "\x00\x00\x00\x02\x00\x00\x00\x00"}, {"fcTL", fctl(0)},
		{"IDAT", string(idat[:half])}, {"IDAT", string(idat[half:])},
		{"fcTL", fctl(1)}, {"fdAT", "\x00\x00\x00\x02" + string(idat)},
		{"tEXt", "Software\x00MARK-software"}, {"IEND", ""},
	} {
		b = append(b, pngChunk(c[0], c[1])...)
	}
	b = append(append(b, video...), idat...)
	return File{"shot.png", "image/png", b, append([]string{"gAMA", "cHRM", "sRGB", "cICP", "iCCP", "MARK-icc", "pHYs",
		"tIME", "tEXt", "MARK-comment", "zTXt", "MARK-ztxt", "iTXt", "MARK-xmp", "prVt", "MARK-private",
		"MARK-software", "MARK-video"}, exifMarks...)}
}

// RIFFChunk is one webp chunk, padded.
func RIFFChunk(kind, p string) string {
	b := binary.LittleEndian.AppendUint32([]byte(kind), uint32(len(p)))
	return string(b) + p + strings.Repeat("\x00", len(p)%2)
}

// WebPWith puts metadata around the picture chunks of a webp file; size is
// VP8X's canvas, flags the ones the picture needs.
func WebPWith(o int, flags byte, size, picture string) File {
	body := "WEBP" + RIFFChunk("VP8X", string([]byte{flags | 0x2c, 0, 0, 0})+size) +
		RIFFChunk("ICCP", "MARK-icc") + picture + RIFFChunk("EXIF", string(EXIF(o))) +
		RIFFChunk("XMP ", xmp) + RIFFChunk("PRIV", "MARK-private")
	b := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body)))
	b = append(append(b, body...), video...)
	return File{"pic.webp", "image/webp", b, append([]string{"ICCP", "MARK-icc", "XMP ", "MARK-xmp", "PRIV",
		"MARK-private", "MARK-video"}, exifMarks...)}
}

// WebP is a still lossless webp.
func WebP(o int) File {
	cfg := baseWebP[21:25] // VP8L: 14 bits each of width-1 and height-1
	v := binary.LittleEndian.Uint32(cfg)
	w, h := v&0x3fff, v>>14&0x3fff
	return WebPWith(o, 0, string([]byte{byte(w), byte(w >> 8), 0, byte(h), byte(h >> 8), 0}), string(baseWebP[12:]))
}

// GIF is an animation of two frames, looping three times.
func GIF() File {
	p := image.NewPaletted(image.Rect(0, 0, W, H), palette.Plan9)
	draw.Draw(p, p.Bounds(), Picture(), image.Point{}, draw.Src)
	q := image.NewPaletted(p.Bounds(), palette.Plan9)
	draw.Draw(q, q.Bounds(), Picture(), image.Pt(7, 3), draw.Src)
	var enc bytes.Buffer
	_ = gif.EncodeAll(&enc, &gif.GIF{Image: []*image.Paletted{p, q}, Delay: []int{12, 34}, LoopCount: 3})
	src := enc.Bytes()
	src[12] = 77 // pixel aspect ratio
	at := 13
	if src[10]&0x80 != 0 {
		at += 3 << (src[10]&7 + 1)
	}
	b := append([]byte{}, src[:at]...)
	b = append(b, "\x21\xfe\x0cMARK-comment\x00"...)
	b = append(b, "\x21\xff\x0bXMP DataXMP"+xmp+"\x01"...)
	// XMP's trailer in a gif: 0x01, 0xff down to 0x00, and the end.
	for v := 0xff; v >= 0; v-- {
		b = append(b, byte(v))
	}
	b = append(b, 0)
	b = append(b, "\x21\xff\x0bICCRGBG1012\x08MARK-icc\x00"...)
	b = append(b, "\x21\xf9\x04\x00\x63\x00\x00\x00\x21\x01\x0c"+strings.Repeat("\x00", 12)+"\x0eMARK-plaintext\x00"...)
	b = append(b, src[at:]...)
	b = append(b, video...)
	return File{"loop.gif", "image/gif", b, []string{"MARK-comment", "XMP DataXMP", "MARK-xmp", "ICCRGBG1012",
		"MARK-icc", "MARK-plaintext", "MARK-video"}}
}
