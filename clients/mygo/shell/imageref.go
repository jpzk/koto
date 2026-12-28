package shell

import (
	"path"
	"strings"
	"unicode"
)

// Which images and videos an agent message shows: ![alt](workspace path), or a
// workspace path to such a file alone on its line. The text is written
// by an agent and is treated as hostile: only what InlinePath accepts ever
// becomes an ImageRef, and only an ImageRef is fetched. A web address, a
// data: or file: URL and a path outside the rules stay text or links.

// ImagesPerMessage is how many images and videos of one message show; the rest stay
// text, with the path as a link.
const ImagesPerMessage = 12

// ImageRef is an image, or a video (Video), named by a message.
type ImageRef struct {
	Alt  string // one line, "" when the message gives none
	Path string // relative to the guest's /workspace
}

// Caption is the text under the image: the alt text, else the file name.
func (r ImageRef) Caption() string {
	if r.Alt != "" {
		return r.Alt
	}
	return path.Base(r.Path)
}

// InlinePath is WorkspacePath for an image that loads without a click: it
// refuses hidden files and directories as well.
func InlinePath(t string) (string, bool) {
	p, ok := WorkspacePath(t)
	if !ok || strings.HasPrefix(p, ".") || strings.Contains(p, "/.") {
		return "", false
	}
	return p, true
}

// ParseChat is ParseMarkdown for an agent message: its images are blocks
// of their own, in place in the text. A message that still streams ends in
// Cursor; an image whose reference is not complete yet stays text.
func ParseChat(s string) []Block {
	n := 0
	return parseBlocks(s, func(txt string) []Block { return splitImages(txt, &n) })
}

// splitImages cuts a paragraph at its images; n counts the message's.
func splitImages(txt string, n *int) []Block {
	if !strings.ContainsRune(txt, '/') { // no path, no image
		return textBlocks(nil, txt)
	}
	streaming := strings.HasSuffix(txt, Cursor)
	var out []Block
	start := 0
	cut := func(from, to int, ref ImageRef) int {
		// Bold around the image is bold around nothing.
		if strings.HasSuffix(txt[start:from], "**") && strings.HasPrefix(txt[to:], "**") {
			from, to = from-2, to+2
		}
		for to < len(txt) && (txt[to] == ' ' || txt[to] == '\t') {
			to++
		}
		if to < len(txt) && txt[to] == '\n' {
			to++
		}
		*n++
		out = append(textBlocks(out, dropMarker(txt[start:from])), Block{Image: &ref})
		start = to
		return to
	}
	i := 0
	for i < len(txt) && indented(txt[i:]) { // a paragraph that opens as indented code
		i = lineEnd(txt, i) + 1
	}
scan:
	for i < len(txt) && *n < ImagesPerMessage {
		if i == 0 || txt[i-1] == '\n' {
			end := lineEnd(txt, i)
			if p, ok := lonePath(txt[i:end]); ok {
				i = cut(i, end, ImageRef{Path: p})
				continue
			}
		}
		switch txt[i] {
		case '\\':
			i += 2
		case '`':
			k := 1
			for i+k < len(txt) && txt[i+k] == '`' {
				k++
			}
			end := strings.Index(txt[i+k:], txt[i:i+k])
			switch {
			case end >= 0:
				i += 2*k + end
			case streaming:
				break scan // maybe code that is still open
			default:
				i += k
			}
		case '!':
			ref, l, ok := parseImage(txt[i:])
			if !ok {
				i++
				continue
			}
			i = cut(i, i+l, ref)
		default:
			i++
		}
	}
	return textBlocks(out, txt[start:])
}

func lineEnd(s string, i int) int {
	if k := strings.IndexByte(s[i:], '\n'); k >= 0 {
		return i + k
	}
	return len(s)
}

func indented(l string) bool { return strings.HasPrefix(l, "    ") || strings.HasPrefix(l, "\t") }

// textBlocks appends a paragraph with txt, if it says anything.
func textBlocks(out []Block, txt string) []Block {
	if strings.TrimSpace(txt) == "" {
		return out
	}
	return append(out, Block{Inline: ParseInline(strings.Trim(txt, "\n"))})
}

// dropMarker takes a list marker without text off the end of s: it was the
// image's.
func dropMarker(s string) string {
	k := strings.LastIndexByte(s, '\n') + 1
	if last := s[k:]; strings.TrimSpace(last) != "" && strings.TrimSpace(afterMarker(last+" ")) == "" {
		return s[:k]
	}
	return s
}

// afterMarker is a line without its list marker: "- ", "* ", "+ ", "1. "
// or "1) ".
func afterMarker(l string) string {
	t := strings.TrimLeft(l, " \t")
	d := 0
	for d < len(t) && t[d] >= '0' && t[d] <= '9' {
		d++
	}
	switch {
	case d == 0 && len(t) > 1 && strings.IndexByte("-*+", t[0]) >= 0 && t[1] == ' ':
		return t[2:]
	case d > 0 && d < 10 && len(t) > d+1 && (t[d] == '.' || t[d] == ')') && t[d+1] == ' ':
		return t[d+2:]
	}
	return l
}

// imageExts are the endings a path alone on its line needs to count as an
// image. What the file is, its content decides (decodeInline).
var imageExts = []string{".png", ".jpg", ".jpeg", ".gif", ".webp"}

// lonePath reports the image or video path a line consists of, optionally as a list
// item or in backticks.
func lonePath(l string) (string, bool) {
	t := strings.TrimSpace(afterMarker(l))
	if k := len(t) - len(strings.TrimLeft(t, "`")); k > 0 {
		if len(t) <= 2*k || !strings.HasSuffix(t, t[:k]) {
			return "", false
		}
		t = strings.TrimSpace(t[k : len(t)-k])
	}
	p, ok := InlinePath(t)
	if !ok {
		return "", false
	}
	if hasExt(p, imageExts) || hasExt(p, videoExts) {
		return p, true
	}
	return "", false
}

// parseImage reads ![alt](path) at the start of s and its length.
func parseImage(s string) (ImageRef, int, bool) {
	if !strings.HasPrefix(s, "![") {
		return ImageRef{}, 0, false
	}
	i, depth := 2, 1
	for ; i < len(s) && s[i] != '\n'; i++ {
		switch s[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			depth--
		}
		if depth == 0 {
			break
		}
	}
	if depth != 0 || !strings.HasPrefix(s[i:], "](") {
		return ImageRef{}, 0, false
	}
	alt, rest := s[2:i], s[i+2:]
	end := strings.IndexAny(rest, ")\n")
	if end < 0 || rest[end] != ')' {
		return ImageRef{}, 0, false
	}
	p, ok := InlinePath(strings.TrimSpace(rest[:end]))
	if !ok {
		return ImageRef{}, 0, false
	}
	return ImageRef{Alt: cleanAlt(alt), Path: p}, i + 2 + end + 1, true
}

// cleanAlt makes an alt text one short printable line.
func cleanAlt(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) { // controls, bidi overrides
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}
