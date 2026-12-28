package shell

import (
	"bytes"
	"hash/crc32"
	"strings"
	"testing"
)

func crc32IEEE(b []byte) uint32 { return crc32.ChecksumIEEE(b) }

func TestCheckImage(t *testing.T) {
	ok := pngBytes(t, 40, 30)
	if w, h, err := CheckImage(ok, "image/png"); err != nil || w != 40 || h != 30 {
		t.Fatalf("png: %dx%d %v", w, h, err)
	}
	cases := []struct {
		name, mime, want string
		data             []byte
	}{
		{"mime allow-list", "image/svg+xml", "not an allowed image type", ok},
		{"mime allow-list bmp", "image/bmp", "not an allowed image type", ok},
		{"size cap", "image/png", "over the 10 MiB cap", append(append([]byte{}, ok...), bytes.Repeat([]byte{0}, MaxImageBytes)...)},
		{"dimension cap", "image/png", "over 16384x16384", hugePNGHeader()},
		{"type mismatch", "image/jpeg", "not jpeg", ok},
		{"garbage", "image/gif", "not a readable gif", []byte("GIF89a?")},
		{"empty", "image/webp", "empty", nil},
	}
	for _, c := range cases {
		_, _, err := CheckImage(c.data, c.mime)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.name, err, c.want)
		}
	}
	// Exactly at the cap is fine, one byte over is not (size checked
	// before any parsing).
	at := append(append([]byte{}, ok...), bytes.Repeat([]byte{0}, MaxImageBytes-len(ok))...)
	if _, _, err := CheckImage(at, "image/png"); err != nil {
		t.Errorf("at cap: %v", err)
	}
}
