package shell

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// smooth_test.go: what a frame of a long chat may cost (docs/DESIGN.md, "Long
// conversations"), in bytes and in work done, not in time.

// allocated is how many bytes fn allocates, the least of three runs.
func allocated(fn func()) uint64 {
	least := ^uint64(0)
	for range 3 {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		fn()
		runtime.ReadMemStats(&b)
		least = min(least, b.TotalAlloc-a.TotalAlloc)
	}
	return least
}

// TestDetectLinksDoesNotCopy: a text without links costs little, however
// long it is. Joined word by word it cost the square of its length.
func TestDetectLinksDoesNotCopy(t *testing.T) {
	s := strings.Repeat("some words that are no link, and/or more | ", 1000)
	for name, fn := range map[string]func(string) []LinkSpan{"DetectLinks": DetectLinks, "DetectURLs": DetectURLs} {
		var got []LinkSpan
		if n := allocated(func() { got = fn(s) }); n > 8*uint64(len(s)) {
			t.Errorf("%s of %d bytes allocates %d", name, len(s), n)
		}
		if len(got) != 1 || got[0].Text != s {
			t.Errorf("%s gives %d spans, want the one text", name, len(got))
		}
	}
}

// TestDetectLinksSpans: the runs between, before and after links are whole,
// and no two plain ones follow each other.
func TestDetectLinksSpans(t *testing.T) {
	for in, want := range map[string]string{
		"":                  "",
		" \n ":              "0 \n |",
		"https://a.example": "1https://a.example|",
		"see (notes/x.md), then https://a.example/b.": "0see (|2notes/x.md|0), then |1https://a.example/b|0.|",
		"A=https://a.example B=2":                     "0A=|1https://a.example|0 B=2|",
		"![a b](out/x.png) end":                       "0![a b](|2out/x.png|0) end|",
		"notes/a.md|notes/b.md  notes/c.md":           "2notes/a.md|0||2notes/b.md|0  |2notes/c.md|",
	} {
		got, all := "", ""
		for _, sp := range DetectLinks(in) {
			got += fmt.Sprintf("%d%s|", sp.Kind, sp.Text)
			all += sp.Text
		}
		if got != want {
			t.Errorf("DetectLinks(%q) = %q, want %q", in, got, want)
		}
		if all != in {
			t.Errorf("DetectLinks(%q) loses text: %q", in, all)
		}
	}
}
