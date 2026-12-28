package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRSRemainderKnown(t *testing.T) {
	// "HELLO WORLD" 1-M data codewords and their 10 ec codewords (ISO 18004 annex I / thonky).
	data := []byte{32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17}
	want := []byte{196, 35, 39, 119, 235, 215, 231, 226, 93, 23}
	got := rsRemainder(data, 10)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rs = %v, want %v", got, want)
		}
	}
}

func TestQRSizes(t *testing.T) {
	for _, n := range []int{10, 50, 119, 134, 150} {
		q, err := qrEncode([]byte(strings.Repeat("a", n)), qrL)
		if err != nil {
			t.Fatalf("%d bytes: %v", n, err)
		}
		if (q.size-17)%4 != 0 {
			t.Fatalf("size %d", q.size)
		}
	}
	if _, err := qrEncode(make([]byte, 400), qrL); err == nil {
		t.Fatal("400 bytes fit")
	}
}

// With QR_PNG set, write symbols as PNGs for an external decoder (qr-check.sh).
func TestQRWriteImages(t *testing.T) {
	dir := os.Getenv("QR_PNG")
	if dir == "" {
		t.Skip("QR_PNG not set")
	}
	cases := map[string]string{
		"short": "https://x.ts.net/#pair=abc",
		"pair":  "https://koto-vm-koto.burro-beaufort.ts.net:8444/#pair=" + strings.Repeat("0123456789abcdef", 4),
		"long":  strings.Repeat("koto", 40),
		"v10":   strings.Repeat("0123456789", 20),
	}
	for name, s := range cases {
		for _, e := range []qrECC{qrL, qrM} {
			q, err := qrEncode([]byte(s), e)
			if err != nil {
				t.Fatal(err)
			}
			const sc, quiet = 8, 4
			n := (q.size + 2*quiet) * sc
			pix := make([]byte, n*n)
			for y := range n {
				for x := range n {
					mx, my := x/sc-quiet, y/sc-quiet
					c := byte(255)
					if mx >= 0 && my >= 0 && mx < q.size && my < q.size && q.mod[my][mx] {
						c = 0
					}
					pix[y*n+x] = c
				}
			}
			base := filepath.Join(dir, name+"-"+[]string{"L", "M"}[e])
			hdr := fmt.Sprintf("P5\n%d %d\n255\n", n, n)
			if err := os.WriteFile(base+".pgm", append([]byte(hdr), pix...), 0o644); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(base+".txt", []byte(s), 0o644)
		}
	}
}

// The client's scanner is tested on codes made here (qrscan/qrtest). Write
// them anew with QR_CODES=write.
func TestQRForScanner(t *testing.T) {
	const file = "../qrscan/qrtest/codes.txt"
	var b strings.Builder
	for _, s := range []string{
		"https://koto.example:8444/#pair=a3f9c1",
		"https://koto.example:8444/#pair=000000",
		"https://other.example/#pair=a3f9c1",
		"https://koto-vm-koto.burro-beaufort.ts.net:8444/#pair=0b1c2d",
		"https://koto.example:8444/?next=x#pair=a3f9c1",
	} {
		q, err := qrEncode([]byte(s), qrM) // as printPairing
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(s + "\n")
		for _, row := range q.mod {
			for _, dark := range row {
				b.WriteByte(".#"[map[bool]int{true: 1}[dark]])
			}
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	if os.Getenv("QR_CODES") == "write" {
		if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != b.String() {
		t.Errorf("%s is not what qr.go makes; run this test with QR_CODES=write", file)
	}
}
