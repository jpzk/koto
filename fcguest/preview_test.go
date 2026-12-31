package main

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"koto-protocol/pb"
)

// The picture package is the same in both modules.
func TestPictureInSync(t *testing.T) {
	mine, _ := filepath.Glob("picture/*.go")
	theirs, _ := filepath.Glob("../clients/mygo/picture/*.go")
	n := 0
	for _, f := range theirs {
		if matched, _ := filepath.Match("*_test.go", filepath.Base(f)); matched {
			continue
		}
		n++
		a, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile("picture/" + filepath.Base(f))
		if err != nil || !bytes.Equal(a, b) {
			t.Errorf("%s and fcguest/picture/%s differ (%v)", f, filepath.Base(f), err)
		}
	}
	if n == 0 || n != len(mine) {
		t.Errorf("%d files here, %d in clients/mygo/picture", len(mine), n)
	}
}

func pvNoise(w, h int, alpha uint8) *image.NRGBA {
	r := rand.New(rand.NewPCG(1, 2))
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			n := uint8(r.IntN(30))
			m.SetNRGBA(x, y, color.NRGBA{100 + n, 60 + n, uint8(x*200/w) + n, alpha})
		}
	}
	return m
}

func pvJPEG(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pvPNG(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// pvExif puts orientation 6 and a text into a jpeg.
func pvExif(b []byte) []byte {
	x := []byte("\xff\xe1\x00\x26Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00MARK")
	return append(append(bytes.Clone(b[:2]), x...), b[2:]...)
}

func TestPreview(t *testing.T) {
	root := t.TempDir()
	photo := pvJPEG(t, pvNoise(2400, 1600, 255))
	small := pvJPEG(t, pvNoise(200, 100, 255))
	clear := pvPNG(t, pvNoise(3600, 1800, 120))
	webp := append(rfWebPX(4000, 3000), make([]byte, 200<<10)...)
	gif := append(rfGIFDims(t, 900, 900), make([]byte, 200<<10)...)
	text := bytes.Repeat([]byte("hello\n"), 40<<10)
	for _, c := range []struct {
		name string
		data []byte
		mime string // of the preview, "" when the file itself comes
		w, h int
	}{
		{"photo.jpg", photo, "image/jpeg", 960, 640},
		{"turned.jpg", pvExif(photo), "image/jpeg", 427, 640},
		{"shot.png", pvPNG(t, pvNoise(3000, 900, 255)), "image/jpeg", 1520, 456},
		{"clear.png", clear, "image/png", 1280, 640},
		{"small.jpg", small, "", 0, 0},
		{"a.webp", webp, "", 0, 0},
		{"a.gif", gif, "", 0, 0},
		{"a.txt", text, "", 0, 0},
	} {
		rfWrite(t, root, c.name, c.data)
		for _, preview := range []bool{false, true} {
			f, err := answerReadFile(root, &pb.GuestReadFileReq{Path: c.name, Preview: preview})
			if err != nil {
				t.Fatal(c.name, err)
			}
			if !preview || c.mime == "" {
				if !bytes.Equal(f.GetData(), c.data) {
					t.Errorf("%s, preview %v: not the file itself", c.name, preview)
				}
				continue
			}
			// The host takes it by the rules for any image.
			mime, err := readFileSniff(c.name, f.GetData())
			if err != nil || mime != f.GetMime() || mime != c.mime {
				t.Errorf("%s: %s, sniffed as %s, %v", c.name, f.GetMime(), mime, err)
			}
			m, _, err := image.Decode(bytes.NewReader(f.GetData()))
			if err != nil {
				t.Fatal(c.name, err)
			}
			if b := m.Bounds(); b.Dx() != c.w || b.Dy() != c.h {
				t.Errorf("%s: %v, want %dx%d", c.name, b, c.w, c.h)
			}
			if len(f.GetData()) >= len(c.data) || bytes.Contains(f.GetData(), []byte("MARK")) {
				t.Errorf("%s: %d of %d bytes, or its metadata stayed", c.name, len(f.GetData()), len(c.data))
			}
			if _, _, _, a := m.At(9, 9).RGBA(); c.name == "clear.png" && (a>>8 < 118 || a>>8 > 122) {
				t.Errorf("%s: alpha %d", c.name, a>>8)
			}
		}
	}
	if _, err := answerReadFile(root, &pb.GuestReadFileReq{Path: "gone.png", Preview: true}); err == nil {
		t.Error("a file that is not there")
	}
}

// pvBomb is a png of 16000 x 16000 pixels in few bytes, padded to be worked on.
func pvBomb(t *testing.T) []byte {
	b := pvPNG(t, image.NewPaletted(image.Rect(0, 0, 16000, 16000), color.Palette{color.White}))
	pad := make([]byte, 200<<10)
	c := binary.BigEndian.AppendUint32(nil, uint32(len(pad)))
	c = append(append(c, "teXt"...), pad...)
	c = binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
	return append(append(bytes.Clone(b[:33]), c...), b[33:]...)
}

// Whatever cannot be made smaller within the bounds comes as it is.
func TestPreviewBounds(t *testing.T) {
	photo := pvJPEG(t, pvNoise(2400, 1600, 255))
	same := func(what string, p *previews, data []byte, mime string, limit time.Duration) {
		t.Helper()
		t0 := time.Now()
		out, m := p.make(data, mime)
		if !bytes.Equal(out, data) || m != mime {
			t.Errorf("%s: %d bytes of %s", what, len(out), m)
		}
		if d := time.Since(t0); d > limit {
			t.Errorf("%s took %v", what, d)
		}
	}
	p := newPreviews()
	same("too many pixels", p, pvBomb(t), "image/png", time.Second)
	same("cut short", p, photo[:len(photo)/2], "image/jpeg", 10*time.Second)
	same("junk", p, append([]byte("\xff\xd8\xff"), make([]byte, 300<<10)...), "image/jpeg", time.Second)

	p.time = 5 * time.Millisecond
	same("out of time", p, photo, "image/jpeg", 2*time.Second)
	p.slot <- struct{}{} // another one is made
	same("no slot", p, photo, "image/jpeg", 2*time.Second)
	<-p.slot

	// After all that it still works, also for many at once.
	p.time = time.Minute
	done := make(chan int)
	for range 4 {
		go func() { out, _ := p.make(photo, "image/jpeg"); done <- len(out) }()
	}
	for range 4 {
		if n := <-done; n >= len(photo) {
			t.Error("no preview")
		}
	}
}

// TestPreviewMeasure notes the bytes and time for the files of $KOTO_PICTURES,
// and writes the previews to $KOTO_PREVIEWS. No pictures, no test.
func TestPreviewMeasure(t *testing.T) {
	dir, out := os.Getenv("KOTO_PICTURES"), os.Getenv("KOTO_PREVIEWS")
	if dir == "" {
		t.Skip("KOTO_PICTURES is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.*"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		mime, err := readFileSniff(f, b)
		if err != nil {
			t.Logf("%-26s %v", filepath.Base(f), err)
			continue
		}
		t0 := time.Now()
		p, pm := newPreviews().make(b, mime)
		d := time.Since(t0)
		w, h, _ := readFileImageDims(pm, p)
		// Seconds at 128 and 256 kbit/s, as the slow networks of #304.
		sec := func(n, kbit int) float64 { return float64(n) * 8 / 1000 / float64(kbit) }
		t.Logf("%-26s %8d -> %7d  %dx%d %s  made in %v  at 256 kbit/s %.0f s -> %.1f s, at 128 kbit/s %.0f s -> %.1f s", filepath.Base(f), len(b), len(p), w, h, pm,
			d.Round(10*time.Millisecond), sec(len(b), 256), sec(len(p), 256), sec(len(b), 128), sec(len(p), 128))
		if out != "" {
			if err := os.WriteFile(filepath.Join(out, filepath.Base(f)+map[string]string{"image/jpeg": ".jpg", "image/png": ".png"}[pm]), p, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}
