package main

import (
	"regexp"
	"strings"
	"testing"
)

// mdCharRefSGRPayloads are model-authored, all-printable markdown sources that
// glamour decodes into an ESC [ ... m sequence (HTML numeric/named character
// references, an escaped bracket). Each tries to set an SGR attribute that the
// M141 allowlist forbids in koto's own interface: 8 conceal, 7 reverse,
// 5/6 blink and their resets.
var mdCharRefSGRPayloads = []string{
	"a &#27;[8mHIDDEN&#27;[0m b",
	"a &#27;&#91;8mHIDDEN&#27;&#91;0m b",
	"a &#x1b;&#x5b;8mHIDDEN b",
	"a &#27;\\[8mHIDDEN b",
	"a &#27;&lsqb;8mHIDDEN b",
	"a &#27;&#91;7mREVERSE&#27;&#91;27m b",
	"a &#27;&#91;5mBLINK&#27;&#91;25m b",
	"a &#27;&#91;1;6;31mBLINK b",
	"a &#27;&lsqb;28mUNHIDE b",
	"# &#27;&#91;8mHIDDEN",
	"**&#27;&#91;8mHIDDEN**",
	"- &#27;&#91;7mHIDDEN",
	"> &#27;&#91;8mHIDDEN",
	"| h |\n|---|\n| &#27;&#91;8mHIDDEN |",
	"[&#27;&#91;8mHIDDEN](http://x)",
	"&#155;8mHIDDEN",
	"plain\n\n```go\nfunc x() {}\n```\n\n&#27;&#91;8mHIDDEN",
}

var sgrSeqRE = regexp.MustCompile("\x1b\\[([0-9;:]*)m")

// assertNoForbiddenSGR fails if any SGR sequence in out carries an attribute
// outside the M141 allowlist (sgrApproved must keep the parameter list as is).
func assertNoForbiddenSGR(t *testing.T, where, src, out string) {
	t.Helper()
	for _, m := range sgrSeqRE.FindAllStringSubmatch(out, -1) {
		params := m[1]
		if params == "" {
			continue // ESC[m == reset
		}
		got, ok := sgrApproved(params)
		if !ok || got != params {
			t.Errorf("%s: forbidden SGR %q survived for src %q (out %q)", where, m[0], src, out)
		}
	}
	if s := scrubVTStrict(out); s != out {
		t.Errorf("%s: output is not strict-clean for src %q:\n out    %q\n strict %q", where, src, out, s)
	}
}

// Regression (C7): renderMarkdown output, which carries untrusted model
// response text into the chat view and the peek pane, must satisfy the strict
// SGR allowlist even when glamour decodes character references into escapes.
func TestRenderMarkdownStrictSGRAllowlist(t *testing.T) {
	for _, src := range mdCharRefSGRPayloads {
		assertNoForbiddenSGR(t, "renderMarkdown", src, renderMarkdown(src, 80))
	}
}

// Same property through the peek pane's response rendering path.
func TestPeekResponseStrictSGRAllowlist(t *testing.T) {
	for _, src := range mdCharRefSGRPayloads {
		m := &Model{peekFramed: true, mdCache: map[string]string{}}
		m.peekLines = []logLine{{kind: "response", text: src}}
		assertNoForbiddenSGR(t, "peekContent", src, m.peekContent(100))
	}
}

// Glamour's own styling must survive the strict scrub: headings, bold, code
// spans and fenced code keep colour/weight SGR.
func TestRenderMarkdownKeepsGlamourStyling(t *testing.T) {
	out := renderMarkdown("# Title\n\n**bold** and `code`\n\n```go\nfunc x() {}\n```", 80)
	if !strings.Contains(out, "\x1b[") {
		t.Fatalf("expected styled output, got %q", out)
	}
	if !strings.Contains(out, "Title") || !strings.Contains(out, "bold") || !strings.Contains(out, "func") {
		t.Fatalf("content lost: %q", out)
	}
}

// The strict scrub must be a no-op on benign markdown: glamour's own SGR
// (256-colour, bold, italic, underline, chroma tokens, reset) are inside the
// allowlist, so switching renderMarkdown to scrubVTStrict changes nothing a
// non-hostile response renders.
func TestRenderMarkdownStrictIsNoopOnBenign(t *testing.T) {
	samples := []string{
		"# Title\n\n## Sub\n\nsome *italic* and **bold** and ~~strike~~ text with `code`.",
		"- one\n- two\n  - nested\n1. first\n2. second",
		"> quote with [a link](https://example.com) and an image ![alt](x.png)",
		"| a | b |\n|---|---|\n| 1 | 2 |",
		"```go\npackage main\n\nfunc main() { println(\"hi\") }\n```",
		"```diff\n- old\n+ new\n```",
		"```bash\nfor i in 1 2; do echo $i; done\n```",
		"---\n\ntext :smile: after rule",
	}
	for _, src := range samples {
		raw := renderMarkdownRaw(src, 80)
		if got, want := renderMarkdown(src, 80), scrubVT(raw); got != want {
			t.Errorf("strict scrub altered benign markdown %q:\n strict %q\n plain  %q", src, got, want)
		}
	}
}
