package shell

import "strings"

// Markdown-lite: the subset of markdown the chat renders. Fenced code
// blocks, inline code, bold and links (mdlink.go); everything else stays plain text. The
// parser is pure so it is tested without a window, and it never fails:
// an unclosed fence (a reply still streaming) runs to the end, and an
// unmatched backtick or ** is literal text.

// Inline is a run of text in a paragraph.
type Inline struct {
	Text string
	Bold bool
	Code bool
	Link *Link // nil but in a link written as one (mdlink.go)
}

// Block is a paragraph of inline runs, a fenced code block, or an image
// (ParseChat only).
type Block struct {
	Code   bool
	Lang   string   // code blocks: the word after the opening fence
	Text   string   // code blocks: the code, without the fences
	Inline []Inline // paragraphs
	Image  *ImageRef
}

// ParseMarkdown splits s into paragraphs and code blocks.
func ParseMarkdown(s string) []Block {
	return parseBlocks(s, func(txt string) []Block { return []Block{{Inline: ParseInline(txt)}} })
}

// parseBlocks is ParseMarkdown with paragraph making the blocks of a paragraph.
func parseBlocks(s string, paragraph func(string) []Block) []Block {
	var out []Block
	var para []string
	flush := func() {
		if len(para) == 0 {
			return
		}
		txt := strings.Join(para, "\n")
		para = nil
		if strings.TrimSpace(txt) == "" {
			return
		}
		out = append(out, paragraph(txt)...)
	}
	lines := strings.Split(s, "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		fence, ok := fenceOf(l)
		if !ok {
			// A blank line ends a paragraph.
			if strings.TrimSpace(l) == "" {
				flush()
			} else {
				para = append(para, l)
			}
			continue
		}
		flush()
		lang := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), string(fence[0])))
		var code []string
		for i++; i < len(lines); i++ {
			if f, ok := fenceOf(lines[i]); ok && f[0] == fence[0] && len(f) >= len(fence) &&
				strings.TrimSpace(lines[i]) == f {
				break
			}
			code = append(code, lines[i])
		}
		out = append(out, Block{Code: true, Lang: lang, Text: strings.Join(code, "\n")})
	}
	flush()
	return out
}

// fenceOf reports the run of three or more backticks or tildes a line
// starts with (after at most three spaces of indent).
func fenceOf(l string) (string, bool) {
	t := strings.TrimLeft(l, " ")
	if len(l)-len(t) > 3 || len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return "", false
	}
	n := 0
	for n < len(t) && t[n] == t[0] {
		n++
	}
	if n < 3 {
		return "", false
	}
	return t[:n], true
}
