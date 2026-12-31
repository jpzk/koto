package backend

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"koto/clients/mygo/backend/dirtyimg"
	"koto/clients/mygo/picture"
)

// largePicture has a red corner top left and noise, so that it packs badly.
func largePicture(w, h int) *image.RGBA {
	r := rand.New(rand.NewPCG(1, 2))
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			n := uint8(r.IntN(40))
			c := color.RGBA{60 + n, 90 + n, 120 + n, 255}
			if x < w/4 && y < h/4 {
				c = color.RGBA{230, 20, 20, 255}
			}
			m.SetRGBA(x, y, c)
		}
	}
	return m
}

// dirtyLarge is a large photo and a large screenshot, turned as orientation 6
// says, with place, time and device in them.
func dirtyLarge(t testing.TB) map[string][]byte {
	t.Helper()
	exif := dirtyimg.EXIF(6)
	var j, p bytes.Buffer
	if err := jpeg.Encode(&j, largePicture(2600, 1300), &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&p, largePicture(2600, 1300)); err != nil {
		t.Fatal(err)
	}
	jb := jpegSeg(bytes.Clone(j.Bytes()[:2]), 0xe1, append([]byte(exifHead), exif...))
	pb := pngChunk(bytes.Clone(p.Bytes()[:33]), "eXIf", exif)
	return map[string][]byte{
		"image/jpeg": append(jb, j.Bytes()[2:]...),
		"image/png":  append(pb, p.Bytes()[33:]...),
	}
}

func TestSmallerMetadataGoneAndUpright(t *testing.T) {
	marks := [][]byte{[]byte("MARK"), []byte("2026:12:24"), dirtyimg.GPS, []byte(exifHead), []byte("eXIf"), []byte("II*\x00")}
	for mime, dirty := range dirtyLarge(t) {
		if !bytes.Contains(dirty, []byte("MARK")) || !bytes.Contains(dirty, dirtyimg.GPS) {
			t.Fatal("the test file has no metadata")
		}
		img := clean(t, dirty, mime)
		// "Original" sends img itself: only the orientation is left in it.
		for _, m := range marks[:3] {
			if bytes.Contains(img.Data(), m) {
				t.Errorf("%s: the original still has %q", mime, m)
			}
		}
		if !img.CanShrink() || picture.Orientation(img.data, img.mime) != 6 {
			t.Fatalf("%s: can shrink %v, orientation %d", mime, img.CanShrink(), picture.Orientation(img.data, img.mime))
		}
		small, w, h, err := img.Smaller(nil)
		if err != nil {
			t.Fatal(mime, err)
		}
		for _, m := range marks {
			if bytes.Contains(small.Data(), m) {
				t.Errorf("%s: the smaller one has %q", mime, m)
			}
		}
		if len(small.Data()) >= len(img.Data()) || !small.PersonalRemoved() {
			t.Errorf("%s: %d of %d bytes, personal %v", mime, len(small.Data()), len(img.Data()), small.PersonalRemoved())
		}
		m, kind, err := image.Decode(bytes.NewReader(small.Data()))
		if err != nil || "image/"+kind != small.Mime() {
			t.Fatal(small.Mime(), kind, err)
		}
		if b := m.Bounds(); b.Dx() != w || b.Dy() != h || w >= h || h > 2576 {
			t.Errorf("%s: %v, said %dx%d", mime, b, w, h)
		}
		// Orientation 6 brings the file's top left to the top right.
		if r, g, _, _ := m.At(w-20, 20).RGBA(); r>>8 < 180 || g>>8 > 70 {
			t.Errorf("%s: not upright", mime)
		}
	}
}

// Every orientation is found again in every format that NewImage leaves it in.
func TestSmallerFindsOrientation(t *testing.T) {
	for o := 0; o <= 9; o++ {
		want := o
		if o < 2 || o > 8 {
			want = 0
		}
		for _, f := range dirtyimg.All(o)[:3] {
			img := clean(t, f.Data, f.Mime)
			if got := picture.Orientation(img.data, img.mime); got != want {
				t.Errorf("%s: orientation %d is read as %d", f.Name, o, got)
			}
			if got := picture.Orientation(f.Data, f.Mime); got != want && got != o%9 {
				t.Errorf("%s as it came: orientation %d is read as %d", f.Name, o, got)
			}
		}
	}
}

func TestSmallerKeepsAndFails(t *testing.T) {
	for _, f := range dirtyimg.All(1) { // small already, or a gif
		img := clean(t, f.Data, f.Mime)
		if _, _, _, err := img.Smaller(nil); img.CanShrink() || !errors.Is(err, picture.ErrKeep) {
			t.Errorf("%s: can shrink %v, %v", f.Name, img.CanShrink(), err)
		}
	}
	img := clean(t, dirtyLarge(t)["image/jpeg"], "image/jpeg")
	stop := errors.New("stop")
	if s, _, _, err := img.Smaller(func() error { return stop }); err != stop || s.Data() != nil {
		t.Errorf("stopped: %v, %d bytes", err, len(s.Data()))
	}
	// The container is whole and the pixels in it are not.
	bad := bytes.Clone(img.Data())
	at := bytes.Index(bad, []byte{0xff, 0xda}) + 14
	for i := at; i+1 < len(bad)-2; i += 2 { // only ones: no Huffman code is that
		bad[i], bad[i+1] = 0xff, 0
	}
	broken := clean(t, bad, "image/jpeg")
	if s, _, _, err := broken.Smaller(nil); !errors.Is(err, picture.ErrBroken) || s.Data() != nil {
		t.Errorf("broken: %v", err)
	}
}

// TestSmallerMeasure notes the bytes before and after for the files of
// $KOTO_PICTURES, with the settings the client uses. No pictures, no test.
func TestSmallerMeasure(t *testing.T) {
	dir := os.Getenv("KOTO_PICTURES")
	if dir == "" {
		t.Skip("KOTO_PICTURES is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.*"))
	for _, f := range files {
		mime := map[string]string{".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp"}[filepath.Ext(f)]
		b, err := os.ReadFile(f)
		if err != nil || mime == "" {
			continue
		}
		img := clean(t, b, mime)
		t0 := time.Now()
		small, w, h, err := img.Smaller(nil)
		if err != nil {
			t.Logf("%-26s %8d -> as it is (%v)", filepath.Base(f), len(b), err)
			continue
		}
		t.Logf("%-26s %8d -> %7d  %4.1f%%  %dx%d %s  %v", filepath.Base(f), len(b), len(small.Data()),
			100*float64(len(small.Data()))/float64(len(b)), w, h, small.Mime(), time.Since(t0).Round(10*time.Millisecond))
	}
}
