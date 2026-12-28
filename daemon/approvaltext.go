package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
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
