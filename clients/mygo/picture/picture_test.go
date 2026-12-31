package picture

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand/v2"
	"testing"
)

var opts = Options{Long: 512, Short: 200, Quality: 85, Enough: 1000, Memory: 40 << 20}

// photo has a colour in each corner, a gradient and some noise.
func photo(w, h int) *image.RGBA {
	r := rand.New(rand.NewPCG(1, 2))
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			n := r.IntN(24)
			c := color.RGBA{uint8(60 + x*100/w + n), uint8(60 + y*100/h + n), uint8(90 + n), 255}
			switch {
			case x < w/4 && y < h/4:
				c = color.RGBA{230, 20, 20, 255}
			case x > w*3/4 && y < h/4:
				c = color.RGBA{20, 230, 20, 255}
			case x < w/4 && y > h*3/4:
				c = color.RGBA{20, 20, 230, 255}
			}
			m.SetRGBA(x, y, c)
		}
	}
	return m
}

func encJPEG(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func encPNG(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func decode(t *testing.T, r Result) image.Image {
	t.Helper()
	m, f, err := image.Decode(bytes.NewReader(r.Data))
	if err != nil || "image/"+f != r.Mime {
		t.Fatalf("result %s decodes as %s, %v", r.Mime, f, err)
	}
	if b := m.Bounds(); b.Dx() != r.W || b.Dy() != r.H {
		t.Fatalf("result is %v, says %dx%d", b, r.W, r.H)
	}
	return m
}

func near(c color.Color, want color.RGBA) bool {
	r, g, b, _ := c.RGBA()
	d := func(a uint32, b uint8) bool { return math.Abs(float64(a>>8)-float64(b)) < 30 }
	return d(r, want.R) && d(g, want.G) && d(b, want.B)
}

func TestOrientation(t *testing.T) {
	red, green, blue := color.RGBA{230, 20, 20, 255}, color.RGBA{20, 230, 20, 255}, color.RGBA{20, 20, 230, 255}
	b := encJPEG(t, photo(1200, 800))
	// Where the corners top left, top right and bottom left of the file are
	// seen: 0 top left, 1 top right, 2 bottom left, 3 bottom right.
	for o, at := range map[int][3]int{0: {0, 1, 2}, 1: {0, 1, 2}, 2: {1, 0, 3}, 3: {3, 2, 1}, 4: {2, 3, 0},
		5: {0, 2, 1}, 6: {1, 3, 0}, 7: {3, 1, 2}, 8: {2, 0, 3}} {
		r, err := Shrink(b, "image/jpeg", o, opts)
		if err != nil {
			t.Fatal(o, err)
		}
		m := decode(t, r)
		w, h := 512, 341
		if o >= 5 {
			w, h = h, w
		}
		if r.W != w || r.H != h || len(r.Data) >= len(b) {
			t.Errorf("orientation %d: %dx%d, %d of %d bytes", o, r.W, r.H, len(r.Data), len(b))
		}
		corner := []image.Point{{10, 10}, {w - 10, 10}, {10, h - 10}, {w - 10, h - 10}}
		for i, c := range []color.RGBA{red, green, blue} {
			if p := corner[at[i]]; !near(m.At(p.X, p.Y), c) {
				t.Errorf("orientation %d: colour %d is not at %v", o, i, p)
			}
		}
	}
}

func TestTransparency(t *testing.T) {
	m := image.NewNRGBA(image.Rect(0, 0, 1200, 900))
	r := rand.New(rand.NewPCG(1, 2))
	for y := 200; y < 900; y++ {
		for x := range 1200 {
			m.SetNRGBA(x, y, color.NRGBA{uint8(200 + r.IntN(50)), 10, 10, 128})
		}
	}
	res, err := Shrink(encPNG(t, m), "image/png", 0, opts)
	if err != nil {
		t.Fatal(err)
	}
	out := decode(t, res)
	if res.Mime != "image/png" {
		t.Fatal(res.Mime)
	}
	if _, _, _, a := out.At(5, 5).RGBA(); a != 0 {
		t.Error("the clear part is not clear")
	}
	c := color.NRGBAModel.Convert(out.At(300, 300)).(color.NRGBA)
	if c.A < 126 || c.A > 130 || c.R < 200 || c.G > 16 {
		t.Errorf("half clear red became %v", c)
	}
}

func TestKeep(t *testing.T) {
	var g bytes.Buffer
	pal := image.NewPaletted(image.Rect(0, 0, 900, 900), color.Palette{color.Black, color.White})
	r := rand.New(rand.NewPCG(1, 2))
	for i := range pal.Pix {
		pal.Pix[i] = uint8(r.IntN(2))
	}
	if err := gif.EncodeAll(&g, &gif.GIF{Image: []*image.Paletted{pal, pal}, Delay: []int{5, 5}}); err != nil {
		t.Fatal(err)
	}
	anim := encPNG(t, photo(900, 600))
	anim = append(append(append([]byte{}, anim[:33]...), 0, 0, 0, 8, 'a', 'c', 'T', 'L', 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0), anim[33:]...)
	webp := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x02"), make([]byte, 2000)...)
	flat := encPNG(t, image.NewPaletted(image.Rect(0, 0, 4000, 3000), color.Palette{color.White, color.Black}))
	for name, c := range map[string]struct {
		b    []byte
		mime string
	}{
		"gif": {g.Bytes(), "image/gif"}, "animated png": {anim, "image/png"}, "animated webp": {webp, "image/webp"},
		"small file": {encJPEG(t, photo(16, 16))[:900], "image/jpeg"}, "flat png": {flat, "image/png"},
	} {
		if _, err := Shrink(c.b, c.mime, 0, opts); !errors.Is(err, ErrKeep) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Made again it would not be smaller: it stays, whatever its size.
	low := new(bytes.Buffer)
	if err := jpeg.Encode(low, photo(400, 300), &jpeg.Options{Quality: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := Shrink(low.Bytes(), "image/jpeg", 0, opts); !errors.Is(err, ErrKeep) {
		t.Errorf("a well packed jpeg: %v", err)
	}
}

func TestBounds(t *testing.T) {
	big := encPNG(t, image.NewPaletted(image.Rect(0, 0, 12000, 12000), color.Palette{color.White}))
	steps := 0
	o := opts
	o.Step = func() error { steps++; return nil }
	if _, err := Shrink(big, "image/png", 0, o); !errors.Is(err, ErrTooLarge) || steps != 0 {
		t.Errorf("144 megapixels: %v after %d steps", err, steps)
	}
	good := encJPEG(t, photo(900, 600))
	for name, b := range map[string][]byte{"cut": good[:len(good)/2], "header only": good[:700], "junk": bytes.Repeat([]byte("junk"), 999)} {
		oo := opts
		oo.Enough = 0
		if _, err := Shrink(b, "image/jpeg", 0, oo); !errors.Is(err, ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// It stops where its caller says, at every stage.
	stop := errors.New("stop")
	total := 0
	o.Step = func() error { total++; return nil }
	if _, err := Shrink(good, "image/jpeg", 0, o); err != nil {
		t.Fatal(err)
	}
	if total < len(good)/4096+600/16 {
		t.Errorf("only %d steps", total)
	}
	for at := 1; at <= total; at += 7 {
		n := 0
		o.Step = func() error {
			if n++; n >= at {
				return stop
			}
			return nil
		}
		if r, err := Shrink(good, "image/jpeg", 0, o); err != stop || r.Data != nil {
			t.Fatalf("stopped at step %d of %d: %v", at, total, err)
		}
	}
}

// Random damage neither panics nor gives a result that is not smaller.
func TestDamage(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	o := opts
	o.Enough = 0
	for mime, b := range map[string][]byte{"image/jpeg": encJPEG(t, photo(200, 150)), "image/png": encPNG(t, photo(200, 150))} {
		for range 200 {
			c := bytes.Clone(b)
			for range 1 + r.IntN(6) {
				c[r.IntN(len(c))] = byte(r.IntN(256))
			}
			if res, err := Shrink(c, mime, r.IntN(9), o); err == nil && len(res.Data) >= len(c) {
				t.Fatal("larger than before")
			}
		}
	}
}

func TestFit(t *testing.T) {
	for _, c := range [][4]int{
		{4032, 3024, 2048, 1536}, {3024, 4032, 1536, 2048}, {8192, 6144, 2048, 1536},
		{1920, 1080, 1920, 1080}, {100, 50, 100, 50},
		{1290, 2796, 1080, 2341}, // a phone's screenshot keeps its width readable
		{1920, 5662, 1080, 3185}, // a long page too
		{16000, 900, 16000, 900},
	} {
		if w, h := Fit(c[0], c[1], 2048, 1080); w != c[2] || h != c[3] {
			t.Errorf("Fit(%d, %d) = %d, %d, want %d, %d", c[0], c[1], w, h, c[2], c[3])
		}
	}
}

// A plain area keeps its colour at any scale, and no edge gets dark.
func TestScaleKeepsColour(t *testing.T) {
	m := image.NewRGBA(image.Rect(0, 0, 701, 397))
	for i := range m.Pix {
		m.Pix[i] = 200
		if i%4 == 3 {
			m.Pix[i] = 255
		}
	}
	for _, s := range [][2]int{{700, 396}, {333, 188}, {64, 36}, {1, 1}, {701, 397}} {
		d, err := scale(m, s[0], s[1], func() error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		for i, v := range d.Pix {
			if want := m.Pix[i%4]; v < want-1 || v > want {
				t.Fatalf("%v: byte %d is %d, want %d", s, i, v, want)
			}
		}
	}
}

// The box holds the picture as it is seen, turned ones too.
func TestBox(t *testing.T) {
	o := opts
	o.Box = image.Pt(400, 200)
	b := encJPEG(t, photo(1200, 800))
	for orient, want := range map[int][2]int{1: {300, 200}, 6: {133, 200}} {
		r, err := Shrink(b, "image/jpeg", orient, o)
		if err != nil || r.W != want[0] || r.H != want[1] {
			t.Errorf("orientation %d: %dx%d, %v, want %v", orient, r.W, r.H, err, want)
		}
	}
	for _, c := range [][4]int{{4000, 100, 400, 10}, {100, 4000, 5, 200}, {300, 100, 300, 100}, {9000, 3, 400, 1}} {
		if w, h := FitBox(c[0], c[1], o.Box); w != c[2] || h != c[3] {
			t.Errorf("FitBox(%d, %d) = %d, %d, want %d, %d", c[0], c[1], w, h, c[2], c[3])
		}
	}
}

func TestOrientationHostile(t *testing.T) {
	tiff := func(o byte) []byte {
		return []byte{'M', 'M', 0, '*', 0, 0, 0, 8, 0, 1, 1, 0x12, 0, 3, 0, 0, 0, 1, 0, o, 0, 0, 0, 0, 0, 0}
	}
	file := func(o byte) []byte {
		b := append([]byte("\xff\xd8\xff\xe1\x00\x22Exif\x00\x00"), tiff(o)...)
		return append(b, encJPEG(t, photo(20, 20))[2:]...)
	}
	for o := byte(0); o < 20; o++ {
		want := int(o)
		if o > 8 {
			want = 0
		}
		if got := Orientation(file(o), "image/jpeg"); got != want {
			t.Errorf("orientation %d is read as %d", o, got)
		}
	}
	// Cut or damaged anywhere it ends, and stays in 0 to 8.
	r := rand.New(rand.NewPCG(5, 6))
	riff := append([]byte("RIFF\x00\x00\x00\x00WEBPEXIF\x1a\x00\x00\x00"), tiff(6)...)
	pngb := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x1aeXIf"), append(tiff(6), 0, 0, 0, 0)...)
	for mime, b := range map[string][]byte{"image/jpeg": file(6), "image/webp": riff, "image/png": pngb} {
		if got := Orientation(b, mime); got != 6 {
			t.Errorf("%s: %d", mime, got)
		}
		for n := range min(len(b), 80) {
			Orientation(b[:n], mime)
			for range 50 {
				c := bytes.Clone(b)
				c[n], c[r.IntN(min(len(c), 80))] = byte(r.IntN(256)), byte(r.IntN(256))
				if got := Orientation(c, mime); got < 0 || got > 8 {
					t.Fatal(got)
				}
			}
		}
	}
}
