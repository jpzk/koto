package shell

import (
	"strings"
)

// mdlink.go: [text](target) and <https://..> in a paragraph. A target is a
// web address or a workspace path, nothing else; what is not a whole link
// stays the text it is.

// maxLabel bounds the search for a link's closing bracket.
const maxLabel = 2000

// Link is where a run of a paragraph leads. The runs of one link share it.
type Link struct {
	Kind   LinkKind
	Target string // the URL, or the path relative to /workspace
	Label  string // all of the link's text, as shown
}

// linkSyntax reads [text](dest "title") at the start of s: the text, the
// target and the length. It does not judge the target. n is how far it read
// when there is none.
func linkSyntax(s string) (text, dest string, n int, ok bool) {
	if !strings.HasPrefix(s, "[") {
		return
	}
	i, depth := 0, 0
	defer func() {
		if !ok {
			text, dest, n = "", "", i
		}
	}()
scan:
	for ; ; i++ {
		if i >= len(s) || i > maxLabel {
			return
		}
		switch s[i] {
		case '\\':
			i++
		case '`': // brackets in code do not count
			k := i
			for k < len(s) && s[k] == '`' {
				k++
			}
			if end := strings.Index(s[k:min(len(s), maxLabel+k)], s[i:k]); end >= 0 {
				k += end + (k - i)
			}
			i = k - 1
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				break scan
			}
		}
	}
	text = s[1:i]
	if i++; i >= len(s) || s[i] != '(' {
		return
	}
	space := func() bool {
		from := i
		for i < len(s) && isSpace(s[i]) {
			i++
		}
		return i > from
	}
	i++
	space()
	if i < len(s) && s[i] == '<' {
		end := strings.IndexAny(s[i+1:min(len(s), i+maxURL)], "<>\n")
		if end < 0 || s[i+1+end] != '>' {
			return
		}
		dest = s[i+1 : i+1+end]
		i += end + 2
	} else {
		from, parens := i, 0
	dest:
		for ; i < len(s) && i-from <= maxURL && s[i] > ' '; i++ {
			switch s[i] {
			case '\\':
				if i+1 < len(s) && s[i+1] > ' ' {
					i++
				}
			case '(':
				parens++
			case ')':
				if parens == 0 {
					break dest
				}
				parens--
			}
		}
		if parens != 0 {
			return
		}
		dest = s[from:i]
	}
	if space() && i < len(s) && strings.IndexByte("\"'(", s[i]) >= 0 { // a title
		q := s[i]
		if q == '(' {
			q = ')'
		}
		for i++; i < len(s) && s[i] != q; i++ {
			if s[i] == '\\' {
				i++
			}
		}
		i++
		space()
	}
	if i >= len(s) || s[i] != ')' || dest == "" {
		return
	}
	return text, unescape(dest, asciiPunct), i + 1, true
}

const asciiPunct = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"

// unescape drops the backslash before any of set.
func unescape(s, set string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(set, s[i+1]) >= 0 {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// parseLink reads a link at the start of s. One whose text holds a link is
// none, the inner one is.
func (p *inlineParser) parseLink(s string) (text string, l *Link, n int, ok bool) {
	// read is linkSyntax up to linkWork, so that a text made of brackets
	// cannot stall the frame.
	read := func(s string) (text string, l *Link, n int) {
		if p.work > linkWork {
			return "", nil, 0
		}
		text, dest, n, ok := linkSyntax(s)
		p.work += n + 1
		if !ok || strings.TrimSpace(text) == "" {
			return "", nil, 0
		}
		kind, target := classify(dest)
		if kind == LinkPlain {
			return "", nil, 0
		}
		return text, &Link{Kind: kind, Target: target}, n
	}
	if text, l, n = read(s); l == nil {
		return "", nil, 0, false
	}
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\\':
			i++
		case text[i] == '[' && (i == 0 || text[i-1] != '!'):
			if _, in, _ := read(text[i:]); in != nil {
				return "", nil, 0, false
			}
		}
	}
	return text, l, n, true
}

// linkWork is how many bytes a paragraph's search for links may read.
const linkWork = 1 << 20

// parseAutolink reads <https://..> at the start of s.
func parseAutolink(s string) (url string, n int, ok bool) {
	if !strings.HasPrefix(s, "<") {
		return "", 0, false
	}
	end := strings.IndexAny(s[1:min(len(s), maxURL)], "<> \t\r\n")
	if end < 0 || s[1+end] != '>' {
		return "", 0, false
	}
	url = s[1 : 1+end]
	return url, end + 2, CanOpen(url)
}

// inlineParser splits a paragraph into runs. md is whether bold and code
// show as such (an agent's text) or as typed (the operator's, a notice's).
type inlineParser struct {
	md   bool
	out  []Inline
	work int // see linkWork
}

// ParseInline splits a paragraph into plain, bold, code and link runs.
// Code wins over links, links over bold: a link is whole or it is text.
func ParseInline(s string) []Inline {
	p := inlineParser{md: true}
	p.runs(s, false, nil)
	return p.out
}

// ParseLinks is ParseInline for text that is no markdown but for its links.
func ParseLinks(s string) []Inline {
	var p inlineParser
	p.runs(s, false, nil)
	return p.out
}

// runs appends the runs of s; link is the one s is the text of.
func (p *inlineParser) runs(s string, bold bool, link *Link) {
	var cur strings.Builder
	open := false // a ** in s is open
	emit := func(code bool, txt string) {
		if txt == "" {
			return
		}
		r := Inline{Text: txt, Bold: bold, Code: code, Link: link}
		if n := len(p.out); n > 0 && p.out[n-1].Bold == r.Bold && p.out[n-1].Code == r.Code && p.out[n-1].Link == link {
			p.out[n-1].Text += txt
			return
		}
		p.out = append(p.out, r)
	}
	plain := func() { emit(false, cur.String()); cur.Reset() }
	take := func(text string, l *Link) {
		plain()
		from := len(p.out)
		p.runs(text, bold, l)
		for _, r := range p.out[from:] {
			l.Label += r.Text
		}
	}
	for i := 0; i < len(s); {
		switch {
		case s[i] == '`':
			n := 0
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			tick := s[i : i+n]
			end := strings.Index(s[i+n:], tick)
			if end < 0 {
				cur.WriteString(tick)
				i += n
				continue
			}
			if !p.md {
				cur.WriteString(s[i : i+n+end+n])
				i += n + end + n
				continue
			}
			plain()
			code := s[i+n : i+n+end]
			if len(code) > 2 && code[0] == ' ' && code[len(code)-1] == ' ' {
				code = code[1 : len(code)-1]
			}
			emit(true, code)
			i += n + end + n
		case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("[]<", s[i+1]) >= 0:
			if link == nil {
				cur.WriteByte('\\') // as before links: the rest of the escapes shows too
			}
			cur.WriteByte(s[i+1])
			i += 2
		case strings.HasPrefix(s[i:], "!["):
			// An image that does not show (imageref.go): its text, whose
			// address DetectLinks finds. As a link's text, its alt text.
			alt, _, n, ok := linkSyntax(s[i+1:])
			switch {
			case !ok:
				cur.WriteByte('!')
				i++
			case link != nil:
				cur.WriteString(alt)
				i += 1 + n
			default:
				cur.WriteString(s[i : i+1+n])
				i += 1 + n
			}
		case s[i] == '[' && link == nil:
			text, l, n, ok := p.parseLink(s[i:])
			if !ok {
				cur.WriteByte('[')
				i++
				continue
			}
			take(text, l)
			i += n
		case s[i] == '<' && link == nil:
			url, n, ok := parseAutolink(s[i:])
			if !ok {
				cur.WriteByte('<')
				i++
				continue
			}
			plain()
			p.out = append(p.out, Inline{Text: url, Bold: bold, Link: &Link{Kind: LinkURL, Target: url, Label: url}})
			i += n
		case p.md && strings.HasPrefix(s[i:], "**"):
			// Open only when a closing ** follows; close any open run.
			if !open && (bold || !strings.Contains(s[i+2:], "**")) {
				cur.WriteString("**")
				i += 2
				continue
			}
			plain()
			open = !open
			bold = !bold
			i += 2
		default:
			cur.WriteByte(s[i])
			i++
		}
	}
	plain()
}
