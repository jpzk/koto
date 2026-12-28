// Command genicons writes the PWA icons (standard library only, no external
// tools) into a directory: icon-192.png, icon-512.png, icon-maskable-512.png
// and apple-touch-icon.png. The output is deterministic.
//
//	go run ./cmd/genicons -out dist/web
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

var (
	bg = color.NRGBA{0x1e, 0x1e, 0x2e, 0xff} // matches theme_color
	fg = color.NRGBA{0x89, 0xb4, 0xfa, 0xff}
)

type seg struct{ ax, ay, bx, by float64 }

// glyph is a "k" in unit coordinates (0..1), centred on 0.5,0.5.
var glyph = []seg{
	{0.36, 0.22, 0.36, 0.78}, // stem
	{0.38, 0.55, 0.66, 0.26}, // upper arm
	{0.47, 0.47, 0.68, 0.78}, // leg
}

const stroke = 0.075 // half width, unit coordinates

func distSeg(px, py float64, s seg) float64 {
	dx, dy := s.bx-s.ax, s.by-s.ay
	t := ((px-s.ax)*dx + (py-s.ay)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	ex, ey := px-(s.ax+t*dx), py-(s.ay+t*dy)
	return math.Hypot(ex, ey)
}

// render draws the icon. maskable: full-bleed background and the glyph
// scaled into the 80% safe zone; otherwise a rounded square with transparent
// corners.
func render(size int, maskable bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	n := float64(size)
	scale := 1.0
	if maskable {
		scale = 0.8
	}
	radius := 0.18 // corner radius, unit coordinates
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			// pixel centre in unit coordinates
			ux, uy := (float64(x)+0.5)/n, (float64(y)+0.5)/n
			bgA := 1.0
			if !maskable {
				bgA = coverage(roundedDist(ux, uy, radius), n)
			}
			if bgA <= 0 {
				continue
			}
			gx, gy := 0.5+(ux-0.5)/scale, 0.5+(uy-0.5)/scale
			d := math.Inf(1)
			for _, s := range glyph {
				d = math.Min(d, distSeg(gx, gy, s))
			}
			fgA := coverage((d-stroke)*scale, n)
			c := mix(bg, fg, fgA)
			c.A = uint8(math.Round(bgA * 255))
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// roundedDist is the signed distance to a rounded square spanning 0..1
// (negative inside).
func roundedDist(ux, uy, r float64) float64 {
	qx := math.Abs(ux-0.5) - (0.5 - r)
	qy := math.Abs(uy-0.5) - (0.5 - r)
	out := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	return out + math.Min(math.Max(qx, qy), 0) - r
}

// coverage maps a signed distance (unit coordinates) to 0..1 alpha with a
// one pixel anti-aliased edge.
func coverage(d, n float64) float64 {
	return math.Max(0, math.Min(1, 0.5-d*n))
}

func mix(a, b color.NRGBA, t float64) color.NRGBA {
	l := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*t)) }
	return color.NRGBA{l(a.R, b.R), l(a.G, b.G), l(a.B, b.B), 0xff}
}

func write(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func main() {
	out := flag.String("out", ".", "output directory")
	flag.Parse()
	icons := []struct {
		name     string
		size     int
		maskable bool
	}{
		{"icon-192.png", 192, false},
		{"icon-512.png", 512, false},
		{"icon-maskable-512.png", 512, true},
		{"apple-touch-icon.png", 180, true},
	}
	for _, ic := range icons {
		p := filepath.Join(*out, ic.name)
		if err := write(p, render(ic.size, ic.maskable)); err != nil {
			fmt.Fprintln(os.Stderr, "genicons:", err)
			os.Exit(1)
		}
		fmt.Println("wrote", p)
	}
}
