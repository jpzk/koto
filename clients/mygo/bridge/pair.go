package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
)

const (
	// codeLen is the length of the pairing code: 6 hex digits, 24 bits.
	// That few is only safe with maxCodeTries and codeTTL.
	codeLen = 6
	// maxCodeTries is how many wrong codes kill the pairing code, whoever
	// sent them. A guesser gets at most 5 in 2^24 per code made.
	maxCodeTries = 5
)

// parseCode returns the plain code (6 lower-case hex digits) in what a person
// typed or pasted: any case, spaces, one dash in the middle. ok is false for
// anything else.
func parseCode(s string) (code string, ok bool) {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	if len(s) == codeLen+1 && s[codeLen/2] == '-' {
		s = s[:codeLen/2] + s[codeLen/2+1:]
	}
	if len(s) != codeLen {
		return "", false
	}
	b := []byte(s)
	for i, c := range b {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
			b[i] = c + 'a' - 'A'
		default:
			return "", false
		}
	}
	return string(b), true
}

// showCode is the code as a person reads it: "a3f 9c1".
func showCode(code string) string {
	return code[:len(code)/2] + " " + code[len(code)/2:]
}

// printPairing writes a new code to w (stdout, never the log). The code line
// has it plain for a supervisor that parses it, grouped on a terminal. With a
// pairing URL a QR code of the login link follows, and under it the code to
// type. That block is framed by marker lines: a supervisor (koto daemon) keeps
// it and the code line out of its log and hands the block to a terminal, where
// both ways to pair are then on screen.
func printPairing(w io.Writer, code, pairURL string, terminal bool) error {
	line := code
	if terminal {
		line = showCode(code)
	}
	fmt.Fprintf(w, "koto-web login code (single use, expires in %s): %s\n", codeTTL, line)
	if pairURL == "" {
		return nil
	}
	// The code rides in the fragment, which the browser never sends: it
	// stays out of proxy and access logs.
	q, err := qrEncode([]byte(strings.TrimSuffix(pairURL, "/")+"/#pair="+code), qrM)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "koto-web pairing QR begin (single use, expires in %s)\n%s\n  or type the code: %s\n\nkoto-web pairing QR end\n",
		codeTTL, qrTerminal(q), showCode(code))
	return nil
}

// isTerminal reports whether f is a terminal (a character device).
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
