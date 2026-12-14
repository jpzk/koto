package main

import (
	"bytes"
	"image/png"
	"testing"
)

func TestRender(t *testing.T) {
	for _, m := range []bool{false, true} {
		img := render(192, m)
		if b := img.Bounds(); b.Dx() != 192 || b.Dy() != 192 {
			t.Fatalf("bounds %v", b)
		}
		corner := img.NRGBAAt(0, 0)
		if m && corner.A != 0xff {
			t.Fatalf("maskable corner must be opaque, got %v", corner)
		}
		if !m && corner.A != 0 {
			t.Fatalf("rounded corner must be transparent, got %v", corner)
		}
		// centre of the stem is foreground
		if c := img.NRGBAAt(69, 96); !m && c != fg {
			t.Fatalf("stem pixel %v", c)
		}
		var a, b bytes.Buffer
		if err := png.Encode(&a, img); err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(&b, render(192, m)); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a.Bytes(), b.Bytes()) {
			t.Fatal("not deterministic")
		}
	}
}
