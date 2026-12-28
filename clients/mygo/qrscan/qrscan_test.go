package qrscan

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"koto/clients/mygo/qrscan/qrtest"
)

func TestDecodeBridgeCodes(t *testing.T) {
	views := map[string]qrtest.View{
		"straight":  {Side: 480, Module: 6},
		"small":     {Side: 480, Module: 3},
		"large":     {Side: 640, Module: 10},
		"terminal":  {Side: 480, Module: 5, Stretch: 1.1, Turn: 4},
		"tilted":    {Side: 480, Module: 6, Tilt: 0.12, Turn: 8},
		"shaded":    {Side: 480, Module: 6, Shade: 0.6, Turn: -10},
		"noisy":     {Side: 480, Module: 6, Noise: 20},
		"all of it": {Side: 480, Module: 5, Turn: 23, Tilt: 0.08, Shade: 0.4, Noise: 12},
	}
	for deg := 0; deg < 360; deg += 30 {
		views[fmt.Sprintf("turned %d", deg)] = qrtest.View{Side: 480, Module: 5.3, Turn: float64(deg), Noise: 6}
	}
	for _, c := range qrtest.All() {
		for name, v := range views {
			if got, ok := Decode(c.Picture(v), v.Side, v.Side); !ok || got != c.Text {
				t.Errorf("%s, %q: got %q, %v", name, c.Text, got, ok)
			}
		}
	}
}

// Nothing to read, a size that does not fit, and random pictures.
func TestDecodeRefuses(t *testing.T) {
	for _, s := range []struct{ n, w, h int }{{0, 0, 0}, {100, 10, 11}, {100, -10, -10}, {1, 1, 1}, {900, 30, 30}, {480 * 480, 480, 480}, {(MaxSide + 1) * 10, MaxSide + 1, 10}} {
		if got, ok := Decode(make([]byte, s.n), s.w, s.h); ok {
			t.Errorf("%+v: read %q", s, got)
		}
	}
	rnd := rand.New(rand.NewPCG(3, 4))
	c := qrtest.All()[0]
	for i := range 30 {
		// a code with a part painted over: its text or nothing, never another
		pix := c.Picture(qrtest.View{Side: 240, Module: 5})
		for range (i + 1) * 400 {
			pix[rnd.IntN(len(pix))] = byte(rnd.IntN(256))
		}
		if got, ok := Decode(pix, 240, 240); ok && got != c.Text {
			t.Errorf("damaged: read %q", got)
		}
	}
}

func TestGray(t *testing.T) {
	got := Gray(nil, []byte{255, 255, 255, 255, 0, 0, 0, 255, 0, 255, 0, 255})
	if len(got) != 3 || got[0] != 255 || got[1] != 0 || got[2] != 149 {
		t.Errorf("gray %v", got)
	}
}

func BenchmarkDecode(b *testing.B) {
	pix := qrtest.All()[0].Picture(qrtest.View{Side: 480, Module: 5, Turn: 20, Noise: 10})
	for b.Loop() {
		Decode(pix, 480, 480)
	}
}

// A wall of finder patterns is given up, not compared three by three.
func TestDecodeManyFinders(t *testing.T) {
	const side, cell = 480, 16 // 900 patterns, two pixels a module
	pix := make([]byte, side*side)
	for y := range side {
		for x := range side {
			dx, dy := x%cell/2-3, y%cell/2-3
			d := max(dx, -dx, dy, -dy)
			if d == 2 || d == 4 {
				pix[y*side+x] = 255
			}
		}
	}
	start := time.Now()
	if got, err := read(pix, side, side); err != errNoCode {
		t.Errorf("read %q, %v", got, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}
