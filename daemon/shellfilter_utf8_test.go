package main

import (
	"strings"
	"testing"
)

// The dead shell after interactive `claude`: its prompt glyph '❯' is E2 9D AF
// and 0x9D is also the C1 OSC introducer. Judged as raw bytes, it opened a
// fake OSC that dropped every later byte until a stray BEL, so the attach
// showed nothing more (not C-c, not a new tmux window) while input still
// reached the guest. UTF-8 text must pass byte for byte, split anywhere.
func TestShellFilterPassesUTF8ContinuationBytes(t *testing.T) {
	esc := string(rune(0x1b))
	texts := []string{
		"❯ 1. Yes, I trust this folder" + esc + "[0m\r\nstill visible",
		"🔐 locked 🎉 ok ✝ ✞ ✟ ❝quoted❞ ⠐⠘⠝⠞⠟ ┐┘┝┞┟ end",
		"ĜĞĝĞğ Ŝ ʐ ܝ ܞ ܟ", // two-byte chars with 9x continuation
		"tail after emoji 🐟" + esc + "[31mred" + esc + "[0m",
	}
	for _, in := range texts {
		for cut := 0; cut <= len(in); cut++ {
			var f shellFilter
			got := string(f.filter([]byte(in[:cut]))) + string(f.filter([]byte(in[cut:])))
			if got != in {
				t.Fatalf("UTF-8 text altered (split at %d):\n in  %q\n got %q", cut, in, got)
			}
		}
	}
}

// The UTF-8 encoded C1 controls are still contained, and an OSC whose payload
// carries a character with a 0x9C continuation byte is not cut short by it.
func TestShellFilterUTF8C1StillContained(t *testing.T) {
	esc := string(rune(0x1b))
	bel := string(rune(7))
	cases := []struct{ name, in, want string }{
		{"C2 9D OSC", "a" + string(rune(0x9d)) + "52;c;evil" + bel + "b", "ab"},
		{"C2 9B CSI DSR", "a" + string(rune(0x9b)) + "6n" + "b", "ab"},
		{"C2 9C ends OSC", "a" + esc + "]0;evil" + string(rune(0x9c)) + "b", "ab"},
		{"bare 9C ends OSC", "a" + esc + "]0;evil\x9cb", "ab"},
		{"9C continuation inside OSC", "a" + esc + "]8;;http://Ĝevil" + bel + "b", "ab"},
		{"bare 9D still OSC", "a\x9d0;evil" + bel + "b", "ab"},
		{"C2 then text", "a\xc2" + esc + "[0mb", "a\xc2" + esc + "[0mb"},
	}
	for _, c := range cases {
		for cut := 0; cut <= len(c.in); cut++ {
			var f shellFilter
			got := string(f.filter([]byte(c.in[:cut]))) + string(f.filter([]byte(c.in[cut:])))
			if got != c.want {
				t.Fatalf("%s (split at %d): got %q, want %q", c.name, cut, got, c.want)
			}
			if strings.Contains(got, "evil") {
				t.Fatalf("%s: payload survived: %q", c.name, got)
			}
		}
	}
}
