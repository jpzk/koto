package shell

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode"
)

// links shows a paragraph as text with its links as {text|target}: those
// written as such and the bare ones, as inlineRuns draws them.
func links(runs []Inline) string {
	var b strings.Builder
	var last *Link
	show := func(kind LinkKind, text, target string) {
		if kind == LinkPath {
			target = "/workspace/" + target
		}
		fmt.Fprintf(&b, "{%s|%s}", text, target)
	}
	for _, r := range runs {
		switch {
		case r.Link != nil:
			if r.Link != last {
				show(r.Link.Kind, r.Link.Label, r.Link.Target)
			}
		case r.Code:
			if k, target := classify(r.Text); k != LinkPlain {
				show(k, r.Text, target)
			} else {
				b.WriteString("`" + r.Text + "`")
			}
		default:
			for _, sp := range DetectLinks(r.Text) {
				if sp.Kind == LinkPlain {
					b.WriteString(sp.Text)
				} else {
					show(sp.Kind, sp.Text, sp.Target)
				}
			}
		}
		last = r.Link
	}
	return b.String()
}

func TestMarkdownLinks(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"see [the docs](https://koto.dev/docs).", "see {the docs|https://koto.dev/docs}."},
		{"[a](https://a.io), [b](http://b.io) and [c](notes/c.md)", "{a|https://a.io}, {b|http://b.io} and {c|/workspace/notes/c.md}"},
		{"[abs](/workspace/notes/x.md) [rel](./notes/x.md)", "{abs|/workspace/notes/x.md} {rel|/workspace/notes/x.md}"},
		{"<https://koto.dev/a?b=1>", "{https://koto.dev/a?b=1|https://koto.dev/a?b=1}"},
		{"bare https://koto.dev/x, www.koto.dev/y and notes/x.md!", "bare {https://koto.dev/x|https://koto.dev/x}, {www.koto.dev/y|https://www.koto.dev/y} and {notes/x.md|/workspace/notes/x.md}!"},
		{"www. www.x wwwx.io www.koto.dev.", "www. www.x wwwx.io {www.koto.dev|https://www.koto.dev}."},
		{"[www](www.koto.dev)", "{www|https://www.koto.dev}"},
		// Brackets, parentheses, titles, escapes.
		{"[a [b] c](https://x.io)", "{a [b] c|https://x.io}"},
		{`[a \] c](https://x.io)`, "{a ] c|https://x.io}"},
		{"[`a]b` c](https://x.io)", "{a]b c|https://x.io}"},
		{"[wiki](https://x.io/Go_(game)_(b(c)))!", "{wiki|https://x.io/Go_(game)_(b(c))}!"},
		{`[p](https://x.io/a\)b)`, "{p|https://x.io/a)b}"},
		{"[p](<https://x.io/a)b>)", "{p|https://x.io/a)b}"},
		{`[t](https://x.io "a (title)") [t]( https://y.io 'b' ) [t](https://z.io (c))`, "{t|https://x.io} {t|https://y.io} {t|https://z.io}"},
		{"([in](https://x.io))", "({in|https://x.io})"},
		{"[two](https://a.io)[ways](https://b.io)", "{two|https://a.io}{ways|https://b.io}"},
		// In bold, a list, a heading, a table, over lines.
		{"**[bold](https://x.io)** [**half** b](https://y.io)", "{bold|https://x.io} {half b|https://y.io}"},
		{"- [one](https://a.io)\n- https://b.io\n1. [x](a/b.md)", "- {one|https://a.io}\n- {https://b.io|https://b.io}\n1. {x|/workspace/a/b.md}"},
		{"## The [report](notes/r.md)", "## The {report|/workspace/notes/r.md}"},
		{"|[a](https://a.io)|https://b.io|notes/c.md|", "|{a|https://a.io}|{https://b.io|https://b.io}|{notes/c.md|/workspace/notes/c.md}|"},
		{"[over\ntwo lines](\nhttps://x.io)", "{over\ntwo lines|https://x.io}"},
		{"“https://x.io/a”。 „www.koto.dev“", "“{https://x.io/a|https://x.io/a}”。 „{www.koto.dev|https://www.koto.dev}“"},
		{"URL=https://x.io/?a=b", "URL={https://x.io/?a=b|https://x.io/?a=b}"},
		// A link in a link's text wins; an image in it is its alt text.
		{"[a [b](https://in.io) c](https://out.io)", "[a {b|https://in.io} c](https://out.io)"},
		{"[![CI](https://x.io/badge.svg)](https://x.io/ci)", "{CI|https://x.io/ci}"},
		// Code: only what is wholly a link.
		{"`[a](https://x.io)` `https://x.io` `go get https://x.io`", "`[a](https://x.io)` {https://x.io|https://x.io} `go get https://x.io`"},
		// Images stay with imageref.go: the address is a link, as before.
		{"![pic](https://x.io/a.png)", "![pic]({https://x.io/a.png|https://x.io/a.png})"},
		// Broken, or no target of ours: the text it is.
		{"[a](https://x.io", "[a](https://x.io"},
		{"[a(https://x.io)", "[a(https://x.io)"},
		{"[a] (b) [c]", "[a] (b) [c]"},
		{"[](https://x.io)", "[](https://x.io)"},
		{"[a]()", "[a]()"},
		{"[a](https://x.io b)", "[a](https://x.io b)"},
		{`\[a](https://x.io)`, `\[a](https://x.io)`},
		{"[a](javascript:alert(1))", "[a](javascript:alert(1))"},
		{"[a](data:text/html,x) <javascript:x> [b](#here) [c](../up/x.md) [d](/etc/passwd.txt)", "[a](data:text/html,x) <javascript:x> [b](#here) [c](../up/x.md) [d](/etc/passwd.txt)"},
		{"[https://bank.com](javascript:x)", "[https://bank.com](javascript:x)"},
		{"arr[0](x) a < b > c", "arr[0](x) a < b > c"},
	} {
		if got := links(ParseInline(c.in)); got != c.want {
			t.Errorf("%q\n got %q\nwant %q", c.in, got, c.want)
		}
	}
	// The operator's text: links only, the rest as typed.
	if got, want := links(ParseLinks("**[a](https://a.io)** `[b](https://b.io)` www.koto.dev")), "**{a|https://a.io}** `[b](https://b.io)` {www.koto.dev|https://www.koto.dev}"; got != want {
		t.Errorf("ParseLinks: %q, want %q", got, want)
	}
}

// Code and tool output: whole web addresses, nothing by guess.
func TestDetectURLs(t *testing.T) {
	in := "curl -o notes/x.md 'https://x.io/a' www.koto.dev A=http://b.io; goal/y/shot.png"
	var got []string
	joined := ""
	for _, sp := range DetectURLs(in) {
		joined += sp.Text
		if sp.Kind != LinkPlain {
			got = append(got, sp.Target)
		}
	}
	if fmt.Sprint(got) != "[https://x.io/a http://b.io]" || joined != in {
		t.Errorf("DetectURLs = %q, joined %q", got, joined)
	}
}

// Any text parses without a panic and loses no word of its own: bare links
// join back to the text exactly, and without markup in it a paragraph does.
func TestLinksKeepText(t *testing.T) {
	parts := []string{"[", "]", "(", ")", "](", "<", ">", "!", "![", "`", "``", "**", "*", "\\", "\"", "'", "|", "=", "@", ":", "/", ".", "//", " ", "\n", "\t",
		"https://", "http://", "www.", "x.io", "a/b.md", "javascript:", "word", "ü", "。", "”", "\u202e", "\x00", "\xff", "😀", "[a](https://x.io)", "<https://x.io>"}
	r := rand.New(rand.NewPCG(1, 2))
	join := func(sps []LinkSpan) string {
		var b strings.Builder
		for _, s := range sps {
			b.WriteString(s.Text)
		}
		return b.String()
	}
	for range 60000 {
		var b strings.Builder
		for range 1 + r.IntN(14) {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		s := b.String()
		if got := join(DetectLinks(s)); got != s {
			t.Fatalf("DetectLinks(%q) joins to %q", s, got)
		}
		if got := join(DetectURLs(s)); got != s {
			t.Fatalf("DetectURLs(%q) joins to %q", s, got)
		}
		shownHosts(s)
		for _, parse := range []func(string) []Inline{ParseInline, ParseLinks} {
			runs := parse(s)
			var out strings.Builder
			for _, in := range runs {
				out.WriteString(in.Text)
				if l := in.Link; l != nil && l.Kind == LinkURL && !CanOpen(l.Target) {
					t.Fatalf("%q links to %q", s, l.Target)
				}
			}
			// The shown text is the text less markup: a subsequence.
			rest := []rune(s)
			for _, c := range out.String() {
				k := 0
				for k < len(rest) && rest[k] != c {
					k++
				}
				if k == len(rest) {
					t.Fatalf("%q shows %q, which it does not say", s, out.String())
				}
				rest = rest[k+1:]
			}
			// Letters are lost only with a link's target.
			if !strings.Contains(s, "](") {
				keep := func(s string) string {
					return strings.Map(func(r rune) rune {
						if unicode.IsLetter(r) {
							return r
						}
						return -1
					}, s)
				}
				if keep(out.String()) != keep(s) {
					t.Fatalf("%q shows %q", s, out.String())
				}
			}
		}
	}
}

// A hostile paragraph does not stall the frame.
func TestLinksHostileSize(t *testing.T) {
	for _, s := range []string{
		strings.Repeat("[", 100_000) + "](https://x.io)",
		strings.Repeat("[", 900) + "a" + strings.Repeat("](https://x.io)", 900),
		strings.Repeat("[a](", 50_000),
		strings.Repeat("<https://x.io", 20_000),
	} {
		at := time.Now()
		ParseInline(s)
		if d := time.Since(at); d > 2*time.Second {
			t.Errorf("%.20q… (%d bytes) took %v", s, len(s), d)
		}
	}
}
