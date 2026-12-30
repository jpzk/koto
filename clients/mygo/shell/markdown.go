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

	tail string // code of a reply that streams: its cursor, which shows after Text
}

// ParseMarkdown splits s into paragraphs and code blocks.
func ParseMarkdown(s string) []Block {
	p := blockParser{paragraph: func(txt string, _ *int) []Block { return []Block{{Inline: ParseInline(txt)}} }}
	return p.parse(s, "")
}

// blockParser splits a text into blocks. Given the same text with more at its
// end it goes on where it was: a reply that streams costs what came and the
// block still open, not all of it again.
type blockParser struct {
	paragraph func(s string, images *int) []Block // makes the blocks of a paragraph

	text   string  // what was parsed
	out    []Block // the first done are the blocks of text[:at]
	done   int
	at     int // where the open paragraph, or the open block's code, begins
	pos    int // the line to read next
	fence  string
	lang   string // of the open code block, if fence says there is one
	images int    // in the blocks done
	same   int    // so many blocks are those of the parse before
}

// parse gives the blocks of text with tail, the cursor of a reply that
// streams, behind it. They are good until the next call.
func (p *blockParser) parse(text, tail string) []Block {
	if !strings.HasPrefix(text, p.text) { // another text: from the start
		*p = blockParser{paragraph: p.paragraph}
	}
	p.text, p.same = text, p.done
	p.out = p.out[:p.done]
	for {
		n := strings.IndexByte(text[p.pos:], '\n')
		if n < 0 {
			break
		}
		p.line(p.pos + n)
	}
	// The last line has no end yet: what it makes of the text may change.
	last, images := text[p.pos:]+tail, p.images
	if p.fence != "" {
		b := Block{Code: true, Lang: p.lang, Text: text[p.at:], tail: tail}
		if closes(last, p.fence) {
			b.Text, b.tail = p.code(p.pos), ""
		}
		p.out = append(p.out, b)
		return p.out
	}
	para := text[p.at:p.pos]
	fence, ok := fenceOf(last)
	if !ok && strings.TrimSpace(last) != "" {
		para += last
	}
	if para = strings.TrimSuffix(para, "\n"); para != "" {
		p.out = append(p.out, p.paragraph(para, &images)...)
	}
	if ok {
		p.out = append(p.out, Block{Code: true, Lang: langOf(last, fence)})
	}
	return p.out
}

// line reads the line from pos to its newline at end.
func (p *blockParser) line(end int) {
	from, l := p.pos, p.text[p.pos:end]
	p.pos = end + 1
	if p.fence != "" {
		if closes(l, p.fence) {
			b := Block{Code: true, Lang: p.lang, Text: p.code(from)}
			p.out, p.fence, p.at = append(p.out, b), "", p.pos
			p.done = len(p.out)
		}
		return
	}
	fence, ok := fenceOf(l)
	if !ok && strings.TrimSpace(l) != "" {
		return
	}
	// A blank line or a fence ends the paragraph.
	if from > p.at {
		p.out = append(p.out, p.paragraph(p.text[p.at:from-1], &p.images)...)
		p.done = len(p.out)
	}
	p.at = p.pos
	if ok {
		p.fence, p.lang = fence, langOf(l, fence)
	}
}

// code is the open block's code up to the line that begins at end.
func (p *blockParser) code(end int) string { return p.text[p.at:max(p.at, end-1)] }

// closes reports whether line l ends the code that fence began.
func closes(l, fence string) bool {
	f, ok := fenceOf(l)
	return ok && f[0] == fence[0] && len(f) >= len(fence) && strings.TrimSpace(l) == f
}

// langOf is the word after an opening fence.
func langOf(l, fence string) string {
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), fence[:1]))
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
