package main

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// wrongCode returns the i-th valid code that is not code.
func wrongCode(code string, i int) string {
	var n int
	fmt.Sscanf(code, "%x", &n)
	return fmt.Sprintf("%06x", (n+1+i)&0xffffff)
}

// captureLog collects the log output of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

func TestCodeFormat(t *testing.T) {
	a := newAuthStore(nil)
	re := regexp.MustCompile(`^[0-9a-f]{6}$`)
	seen := map[string]bool{}
	for range 200 {
		c := a.rotate()
		if !re.MatchString(c) {
			t.Fatalf("code %q, want 6 lower-case hex digits", c)
		}
		seen[c] = true
	}
	if len(seen) < 195 {
		t.Fatalf("%d different codes in 200", len(seen))
	}
	// the cookie session keeps its 256 bits
	l, ok := a.redeem(a.code)
	s := l.cookie
	if !ok || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(s) {
		t.Fatalf("session %d chars, ok %v; want 64 hex digits", len(s), ok)
	}
}

func TestParseCode(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"a3f9c1", true}, {"A3F9C1", true}, {"a3f 9c1", true}, {" A3f 9C1\n", true},
		{"a3f-9c1", true}, {"a3f - 9c1", true}, {"a 3 f 9 c 1", true}, {"a3f\u00a09c1", true},
		{"", false}, {"a3f9c", false}, {"a3f9c12", false}, {"a3f9cg", false}, {"a3-f9c1", false},
		{"-a3f9c1", false}, {"a3f--9c1", false}, {"a3f_9c1", false}, {"0xa3f9c1", false},
		{"a3f9\u0661", false}, {strings.Repeat("a", 64), false},
	} {
		got, ok := parseCode(tc.in)
		if ok != tc.ok || (ok && got != "a3f9c1") {
			t.Errorf("parseCode(%q) = %q, %v; want ok %v", tc.in, got, ok, tc.ok)
		}
	}
	if s := showCode("a3f9c1"); s != "a3f 9c1" {
		t.Errorf("showCode = %q", s)
	}
}

// Five wrong codes kill the code; the answers look alike, one log line says
// so without the code, and a new code gets five tries again.
func TestCodeDiesAfterWrongTries(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	logs := captureLog(t)
	first := do(h, authReq(wrongCode(code, 0), testOrigin))
	for i := 1; i < maxCodeTries; i++ {
		do(h, authReq(wrongCode(code, i), testOrigin))
	}
	for range 3 { // dead: the right code gets the answer of a wrong one
		w := do(h, authReq(code, testOrigin))
		if w.Code != http.StatusUnauthorized || w.Body.String() != first.Body.String() ||
			fmt.Sprint(w.Header()) != fmt.Sprint(first.Header()) {
			t.Fatalf("right code after %d wrong ones: %d %q, want the 401 of a wrong code", maxCodeTries, w.Code, w.Body.String())
		}
	}
	// The log is the process's: a server of an earlier test may still write to it.
	var said []string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "koto-web:") {
			said = append(said, l)
		}
	}
	if len(said) != 1 {
		t.Errorf("%d log lines, want 1:\n%s", len(said), logs)
	}
	// Not the code, and not the guesses either: one is often a typo away.
	if m := regexp.MustCompile(`(?i)[0-9a-f]{3}[ -]?[0-9a-f]{3}`).FindString(strings.Join(said, "\n")); m != "" {
		t.Errorf("the log shows a code %q:\n%s", m, logs)
	}
	if strings.Contains(logs.String(), code) || strings.Contains(logs.String(), showCode(code)) {
		t.Errorf("the log has the code: %s", logs)
	}
	next := s.auth.rotate()
	for i := range maxCodeTries - 1 {
		do(h, authReq(wrongCode(next, i), testOrigin))
	}
	login(t, h, next)
}

// Malformed input is refused and costs no try.
func TestMalformedCodeDoesNotCount(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	for range 4 {
		for _, c := range []string{"", "nope", code + "0", code[:5], strings.Repeat("a", 64)} {
			if w := do(h, authReq(c, testOrigin)); w.Code != http.StatusUnauthorized {
				t.Fatalf("%q: got %d want 401", c, w.Code)
			}
		}
	}
	login(t, h, strings.ToUpper(code[:3])+"-"+code[3:])
}

// Many requests at once get no more than maxCodeTries compares between them.
func TestParallelTriesAreLimited(t *testing.T) {
	for round := range 20 {
		s, _, code := testServer(t)
		captureLog(t)
		h := s.handler()
		var compares, good atomic.Int32
		cmp := s.auth.compare
		s.auth.compare = func(x, y []byte) int {
			compares.Add(1)
			time.Sleep(time.Millisecond) // widens any gap between check and count
			return cmp(x, y)
		}
		codes := []string{code}
		for i := range 50 {
			codes = append(codes, wrongCode(code, i))
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, c := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if do(h, authReq(c, testOrigin)).Code == http.StatusOK {
					good.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if n := compares.Load(); n > maxCodeTries {
			t.Fatalf("round %d: %d compares, want at most %d", round, n, maxCodeTries)
		}
		if good.Load() > 1 {
			t.Fatalf("round %d: the code worked %d times", round, good.Load())
		}
		if w := do(h, authReq(code, testOrigin)); w.Code != http.StatusUnauthorized {
			t.Fatalf("round %d: the code still works after 51 tries: %d", round, w.Code)
		}
	}
}

// What koto-web prints: a supervisor that drops the code line and the framed
// block has nothing left of the code, and the block alone shows a terminal
// both the QR code and the code to type.
func TestPrintPairing(t *testing.T) {
	const code, shown = "a3f9c1", "a3f 9c1"
	logs := captureLog(t)
	print := func(url string, tty bool) string {
		var b bytes.Buffer
		if err := printPairing(&b, code, url, tty); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	const line = "koto-web login code (single use, expires in 10m0s): "
	if got := print("", false); got != line+code+"\n" {
		t.Errorf("no -pair-url: %q", got)
	}
	if got := print("", true); got != line+shown+"\n" {
		t.Errorf("no -pair-url, terminal: %q", got)
	}
	head, rest, ok := strings.Cut(print("https://h.example:8444/", false), "koto-web pairing QR begin")
	block, tail, ok2 := strings.Cut(rest, "koto-web pairing QR end\n")
	if !ok || !ok2 || head != line+code+"\n" || tail != "" {
		t.Fatalf("frame: head %q tail %q", head, tail)
	}
	q, err := qrEncode([]byte("https://h.example:8444/#pair="+code), qrM)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(block, qrTerminal(q)) || !strings.Contains(block, "or type the code: "+shown+"\n") {
		t.Errorf("the block lacks the QR code or the short code:\n%s", block)
	}
	if logs.Len() != 0 {
		t.Errorf("printing wrote to the log: %s", logs)
	}
}
