package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// newlineMark stands for a line break in the one-line text of an approval: a
// second command on the next line must not read as an argument of the first.
const newlineMark = "↵"

// approvalText spells out what does not show or reorders what does (bidi
// controls, zero-width characters, control characters) as \u202e, before
// sanitize would drop it without a word: the operator must see that it is
// there. ZWJ and ZWNJ too, which sanitize lets through for the sake of emoji
// and Persian: here a doubt goes to the operator. The spelling is JSON's, so
// a tool input stays the same JSON.
func approvalText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			b.WriteRune(r)
		case r == 0x200c || r == 0x200d || unicode.IsControl(r) || isBidiOrFormat(r):
			if r1, r2 := utf16.EncodeRune(r); r1 != unicode.ReplacementChar {
				fmt.Fprintf(&b, "\\u%04x\\u%04x", r1, r2)
			} else {
				fmt.Fprintf(&b, "\\u%04x", r)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// approvalLine is approvalText on one line, each line break as newlineMark.
func approvalLine(s string) string {
	s = strings.NewReplacer("\r\n", newlineMark, "\n", newlineMark, "\r", newlineMark, "\t", " ").Replace(s)
	return approvalText(s)
}

// approvalBound is truncateBytes(spell(s), max) without spelling out all of s:
// a guest may send 16 MiB, and one byte can become six. No spelling is shorter
// than what it stands for, so what lies past max in s is past it in the result.
func approvalBound(spell func(string) string, s string, max int) string {
	if cut := max + utf8.UTFMax; len(s) > cut {
		for cut > max+1 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return truncateBytes(spell(s), max)
}
