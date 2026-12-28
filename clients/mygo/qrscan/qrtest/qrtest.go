// Package qrtest makes camera pictures of QR codes for tests. The codes in
// codes.txt are written by bridge/qr.go, the encoder of `koto web pair`, and
// TestQRForScanner in the bridge holds the file to it.
package qrtest

import (
	_ "embed"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
)

//go:embed codes.txt
var codes string

// Code is a QR code: a row per line, '#' is dark.
type Code struct {
	Text string
	Rows []string
}

// All returns the codes of codes.txt.
func All() []Code {
	var out []Code
	for block := range strings.SplitSeq(strings.TrimSpace(codes), "\n\n") {
		l := strings.Split(block, "\n")
		out = append(out, Code{Text: l[0], Rows: l[1:]})
	}
	return out
}

// Get returns the code of text; it panics when codes.txt has none.
func Get(text string) Code {
	for _, c := range All() {
		if c.Text == text {
			return c
		}
	}
	panic(fmt.Sprintf("qrtest: no code for %q", text))
}

// View is how the camera sees a code.
type View struct {
	Side    int     // the picture is Side by Side
	Module  float64 // pixels a module is wide
	Turn    float64 // degrees
	Stretch float64 // height of a module over its width, 0 for 1 (a terminal's cells)
	Tilt    float64 // perspective: how much smaller the far edge is, 0 to 1
	Shade   float64 // how much darker the right edge is, 0 to 1
	Noise   float64 // standard deviation, in gray values
}

// Picture draws c as v sees it, in gray values, with a white quiet zone on a
// darker wall. The noise is the same on every run.
func (c Code) Picture(v View) []byte {
	if v.Stretch == 0 {
		v.Stretch = 1
	}
	rnd := rand.New(rand.NewPCG(1, 2))
	n := float64(len(c.Rows))
	sin, cos := math.Sincos(v.Turn * math.Pi / 180)
	half := float64(v.Side) / 2
	at := func(px, py float64) float64 {
		x, y := px-half, py-half
		x, y = x*cos+y*sin, -x*sin+y*cos
		k := 1 + v.Tilt*y/half // the far edge
		mx, my := x*k/v.Module+n/2, y*k/(v.Module*v.Stretch)+n/2
		switch {
		case mx < -4 || my < -4 || mx >= n+4 || my >= n+4:
			return 90
		case mx < 0 || my < 0 || mx >= n || my >= n || c.Rows[int(my)][int(mx)] != '#':
			return 225
		}
		return 35
	}
	out := make([]byte, v.Side*v.Side)
	const sub = 2 // samples per pixel and axis
	for y := range v.Side {
		for x := range v.Side {
			s := 0.0
			for j := range sub {
				for i := range sub {
					s += at(float64(x)+(float64(i)+.5)/sub, float64(y)+(float64(j)+.5)/sub)
				}
			}
			s = s / (sub * sub) * (1 - v.Shade*float64(x)/float64(v.Side))
			out[y*v.Side+x] = byte(min(255, max(0, s+rnd.NormFloat64()*v.Noise)))
		}
	}
	return out
}
