package backend

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "golang.org/x/image/webp"

	"koto/clients/mygo/backend/dirtyimg"
)

func clean(t testing.TB, data []byte, mime string) Image {
	t.Helper()
	im, err := NewImage(data, mime)
	if err != nil {
		t.Fatal(err)
	}
	return im
}

// samples decodes to the raw samples as the decoder made them; for a gif all
// frames, timing and loop count.
func samples(t testing.TB, data []byte) any {
	t.Helper()
	m, kind, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if kind != "gif" {
		return m
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return []any{g.Image, g.Delay, g.LoopCount, g.Disposal, g.Config.Width, g.Config.Height}
}

func same(t testing.TB, what string, a, b []byte) {
	t.Helper()
	if !reflect.DeepEqual(samples(t, a), samples(t, b)) {
		t.Errorf("%s: the decoded samples changed", what)
	}
}

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestImageMetadataGone(t *testing.T) {
	for _, f := range dirtyimg.All(6) {
		if left := f.Left(f.Data); len(left) != len(f.Gone) {
			t.Fatalf("%s: the test file has only %q", f.Name, left)
		}
		im := clean(t, f.Data, f.Mime)
		if left := f.Left(im.Data()); left != nil {
			t.Errorf("%s: still has %q", f.Name, left)
		}
		if im.Mime() != f.Mime || !im.PersonalRemoved() || len(im.Data()) >= len(f.Data) {
			t.Errorf("%s: %s, personal %v, %d of %d bytes", f.Name, im.Mime(), im.PersonalRemoved(), len(im.Data()), len(f.Data))
		}
		same(t, f.Name, f.Data, im.Data())
		// Clean again: nothing changes and nothing personal is found.
		again := clean(t, im.Data(), f.Mime)
		if !bytes.Equal(again.Data(), im.Data()) || again.PersonalRemoved() {
			t.Errorf("%s: a second pass changes it", f.Name)
		}
	}
}

// wantTIFF is written out here, not taken from the code under test.
func wantTIFF(o int) string {
	return "II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00" + string(rune(o)) + "\x00\x00\x00\x00\x00\x00\x00"
}

// All eight orientations survive, as the only tag; 1 and none need no EXIF.
func TestImageOrientation(t *testing.T) {
	for o := 0; o <= 9; o++ {
		for _, f := range dirtyimg.All(o)[:3] {
			out := clean(t, f.Data, f.Mime).Data()
			has := bytes.Contains(out, []byte("II*\x00"))
			if want := o >= 2 && o <= 8; has != want || want && !bytes.Contains(out, []byte(wantTIFF(o))) {
				t.Errorf("%s orientation %d: EXIF %v, want %v\n%q", f.Name, o, has, want, out[:min(120, len(out))])
			}
			if f.Mime == "image/webp" && (out[20]&webpExif != 0) != has {
				t.Errorf("webp orientation %d: the EXIF flag says %#x", o, out[20])
			}
			same(t, fmt.Sprint(f.Name, o), f.Data, out)
		}
	}
	// Big endian, as many cameras write it.
	mm := "MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"
	if o, more := readExif([]byte(mm)); o != 6 || more {
		t.Errorf("big endian: %d, %v", o, more)
	}
}

func jpegKinds(t *testing.T, b []byte) (out string) {
	t.Helper()
	for i := 2; i+4 <= len(b); {
		if b[i] != 0xff || b[i+1] == 0 || b[i+1] >= 0xd0 && b[i+1] <= 0xd7 {
			i++
			continue
		}
		if b[i+1] == 0xd9 {
			break
		}
		out += fmt.Sprintf("%02x ", b[i+1])
		i += 2 + int(binary.BigEndian.Uint16(b[i+2:]))
	}
	return out
}

func TestImageJPEGKinds(t *testing.T) {
	for _, c := range []struct {
		name  string
		scans int
		adobe bool
	}{
		{"video-001.q50.420.progressive.jpeg", 2, false},
		{"video-001.restart2.jpeg", 1, false},
		{"video-001.cmyk.jpeg", 1, true},
		{"video-001.rgb.jpeg", 1, true},
	} {
		src := fixture(t, c.name)
		f := dirtyimg.JPEGWith(src, 3)
		if c.adobe { // a JFIF header added would change how the colours are read
			f.Data = src
		}
		out := clean(t, f.Data, f.Mime).Data()
		same(t, c.name, f.Data, out)
		if left := f.Left(out); left != nil {
			t.Errorf("%s: still has %q", c.name, left)
		}
		kinds := jpegKinds(t, out)
		if n := strings.Count(kinds, "da "); n < c.scans || n != strings.Count(jpegKinds(t, src), "da ") {
			t.Errorf("%s: %d scans: %s", c.name, n, kinds)
		}
		if strings.Contains(kinds, "ee ") != c.adobe {
			t.Errorf("%s: Adobe segment: %s", c.name, kinds)
		}
	}
	// The JFIF header left is plain: no density, no thumbnail.
	f := dirtyimg.JPEG(1)
	if out := clean(t, f.Data, f.Mime).Data(); !bytes.HasPrefix(out, []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xff\xdb")) {
		t.Errorf("starts with %q", out[:30])
	}
}

func TestImagePNGChunks(t *testing.T) {
	f := dirtyimg.PNG(6)
	out := clean(t, f.Data, f.Mime).Data()
	var kinds []string
	for i := 8; i < len(out); i += 12 + int(binary.BigEndian.Uint32(out[i:])) {
		kinds = append(kinds, string(out[i+4:i+8]))
	}
	if got := strings.Join(kinds, " "); got != "IHDR eXIf acTL fcTL IDAT IDAT fcTL fdAT IEND" {
		t.Errorf("chunks %s", got)
	}
}

// Lossy, with alpha, and animated webps. No decoder here plays an
// animation, so its frames are compared as the bytes they are.
func TestImageWebPKinds(t *testing.T) {
	const size = "\x63\x00\x00\x63\x00\x00"
	lossy, alpha := fixture(t, "blue-purple-pink.lossy.webp"), fixture(t, "yellow_rose.lossy-with-alpha.webp")
	same(t, "lossy", lossy, clean(t, lossy, "image/webp").Data())
	f := dirtyimg.WebPWith(6, 0x10, string(alpha[24:30]), string(alpha[30:]))
	out := clean(t, f.Data, f.Mime).Data()
	same(t, "alpha", f.Data, out)
	if left := f.Left(out); left != nil || out[20] != 0x18 || binary.LittleEndian.Uint32(out[4:]) != uint32(len(out)-8) {
		t.Errorf("alpha: left %q, flags %#x, size %d of %d", left, out[20], binary.LittleEndian.Uint32(out[4:]), len(out))
	}
	anim := dirtyimg.RIFFChunk("ANIM", "\x01\x02\x03\x04\x05\x00")
	place := "\x00\x00\x00\x00\x00\x00" + size + "\x64\x00\x00\x02"
	one, two := string(lossy[12:]), string(alpha[30:])
	frame := func(extra string) string {
		return dirtyimg.RIFFChunk("ANMF", place+one+extra) + dirtyimg.RIFFChunk("ANMF", place+two)
	}
	f = dirtyimg.WebPWith(0, 0x12, size, anim+frame(dirtyimg.RIFFChunk("NOTE", "MARK-in-frame")))
	out = clean(t, f.Data, f.Mime).Data()
	if want := dirtyimg.RIFFChunk("VP8X", "\x12\x00\x00\x00"+size) + anim + frame(""); string(out[12:]) != want {
		t.Error("the animation is not its header and frames alone")
	}
}

func TestImageGIFInterlaced(t *testing.T) {
	src := fixture(t, "video-001.interlaced.gif")
	same(t, "interlaced", src, clean(t, src, "image/gif").Data())
	f := dirtyimg.GIF()
	if out := clean(t, f.Data, f.Mime).Data(); out[12] != 0 || !bytes.Contains(out, []byte("NETSCAPE2.0\x03\x01\x03\x00\x00")) {
		t.Errorf("aspect %d, or the loop count is gone", out[12])
	}
}

// Every cut of a clean file is refused, with a reason.
func TestImageCutShort(t *testing.T) {
	for _, f := range dirtyimg.All(6) {
		b := clean(t, f.Data, f.Mime).Data()
		for n := range b {
			if _, err := NewImage(b[:n], f.Mime); err == nil || !strings.HasPrefix(err.Error(), "not sent: ") {
				t.Fatalf("%s cut at %d of %d: %v", f.Name, n, len(b), err)
			}
		}
	}
	if _, err := NewImage([]byte("<svg/>"), "image/svg+xml"); err == nil {
		t.Error("an unknown type passed")
	}
}

// Sizes that lie.
func TestImageHostile(t *testing.T) {
	for name, c := range map[string][2]string{
		"jpeg segment to nowhere":   {"image/jpeg", "\xff\xd8\xff\xe1\xff\xff"},
		"jpeg length 0":             {"image/jpeg", "\xff\xd8\xff\xe1\x00\x00\xff\xd9"},
		"jpeg only fill":            {"image/jpeg", "\xff\xd8" + strings.Repeat("\xff", 1000)},
		"jpeg scan first":           {"image/jpeg", "\xff\xd8\xff\xda\x00\x08\x01\x01\x00\x00\x3f\x00\x00\xff\xd9"},
		"jpeg no picture":           {"image/jpeg", "\xff\xd8\xff\xd9"},
		"jpeg data behind a table":  {"image/jpeg", "\xff\xd8\xff\xdd\x00\x06\x00\x01hi\xff\xd9"},
		"png chunk of 4 GiB":        {"image/png", pngHead + "\xff\xff\xff\xffIHDR" + strings.Repeat("\x00", 20)},
		"png without header":        {"image/png", pngHead + "\x00\x00\x00\x00IEND\xae\x42\x60\x82"},
		"webp chunk of 4 GiB":       {"image/webp", "RIFF\x10\x00\x00\x00WEBPVP8X\xff\xff\xff\xff\x00\x00\x00\x00"},
		"webp size of 4 GiB":        {"image/webp", "RIFF\xff\xff\xff\xffWEBPVP8 \x00\x00\x00\x00"},
		"webp size 0":               {"image/webp", "RIFF\x00\x00\x00\x00WEBPVP8 \x00\x00\x00\x00"},
		"webp with two pictures":    {"image/webp", "RIFF\x18\x00\x00\x00WEBPVP8 \x02\x00\x00\x00abVP8 \x02\x00\x00\x00ab"},
		"gif table to nowhere":      {"image/gif", "GIF89a\x01\x00\x01\x00\xf7\x00\x00\x00"},
		"gif blocks without an end": {"image/gif", "GIF89a\x01\x00\x01\x00\x00\x00\x00\x21\xfe\x05ab"},
		"gif without a picture":     {"image/gif", "GIF89a\x01\x00\x01\x00\x00\x00\x00;"},
	} {
		if _, err := NewImage([]byte(c[1]), c[0]); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
	for _, s := range []string{"", "II", "II*\x00\xff\xff\xff\xff", "MM\x00*\x7f\xff\xff\xff", "II*\x00\x08\x00\x00\x00\xff\xff"} {
		if o, _ := readExif([]byte(s)); o != 0 {
			t.Errorf("orientation %d from %q", o, s)
		}
	}
}

func FuzzNewImage(f *testing.F) {
	mimes := []string{"image/jpeg", "image/png", "image/webp", "image/gif"}
	for i, d := range dirtyimg.All(6) {
		f.Add(d.Data, uint8(i))
		f.Add(d.Data[:len(d.Data)/2], uint8(i))
		f.Add(clean(f, d.Data, d.Mime).Data(), uint8(i))
	}
	for name, i := range map[string]uint8{"video-001.q50.420.progressive.jpeg": 0, "video-001.restart2.jpeg": 0,
		"blue-purple-pink.lossy.webp": 2, "yellow_rose.lossy-with-alpha.webp": 2, "video-001.interlaced.gif": 3} {
		f.Add(fixture(f, name), i)
	}
	f.Fuzz(func(t *testing.T, data []byte, kind uint8) {
		mime := mimes[int(kind)%len(mimes)]
		was := bytes.Clone(data)
		im, err := NewImage(data, mime)
		if !bytes.Equal(was, data) {
			t.Fatal("the input was written to")
		}
		if err != nil {
			if im.Data() != nil {
				t.Fatal("bytes with an error")
			}
			return
		}
		if len(im.Data()) > len(data)+64 {
			t.Fatalf("grew from %d to %d", len(data), len(im.Data()))
		}
		again, err := NewImage(im.Data(), mime)
		if err != nil || !bytes.Equal(again.Data(), im.Data()) || again.PersonalRemoved() {
			t.Fatalf("a second pass differs: %v", err)
		}
		// What decoded before decodes to the same samples.
		if c, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && c.Width*c.Height <= 1<<16 {
			if a, _, err := image.Decode(bytes.NewReader(data)); err == nil {
				b, _, err := image.Decode(bytes.NewReader(im.Data()))
				if err != nil || !reflect.DeepEqual(a, b) {
					t.Fatalf("the picture changed: %v", err)
				}
			}
		}
	})
}
