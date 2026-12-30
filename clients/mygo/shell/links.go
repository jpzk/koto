package shell

import (
	"strings"
	"unicode/utf8"
)

// LinkKind tells what a LinkSpan is.
type LinkKind int

// Kinds of a LinkSpan.
const (
	LinkPlain LinkKind = iota // ordinary text
	LinkURL                   // an http or https URL
	LinkPath                  // a path in the guest's /workspace
)

// LinkSpan is a run of text and, for a link, its target: the URL, or the
// path relative to the guest's /workspace.
type LinkSpan struct {
	Kind   LinkKind
	Text   string
	Target string
}

// DetectLinks splits text into plain runs, http(s) URLs, www. addresses
// and workspace paths such as notes/x.md, goal/y/shot.png or
// /workspace/notes/x.md. Punctuation that ends a sentence or closes a
// bracket around a link stays plain text. Joining the Texts gives back s.
func DetectLinks(s string) []LinkSpan { return detect(s, false, classify) }

// DetectURLs is DetectLinks for code and tool output: only addresses
// written with http:// or https://, never a path or a name by guess.
func DetectURLs(s string) []LinkSpan { return detectURLs(s, false) }

// detectURLs is DetectURLs of a piece of a text; image: a "![" stands before it.
func detectURLs(s string, image bool) []LinkSpan {
	return detect(s, image, func(t string) (LinkKind, string) {
		if CanOpen(t) {
			return LinkURL, t
		}
		return LinkPlain, ""
	})
}

// detect finds the links of s. The spans are pieces of s, never copies: a
// long text has thousands of words, and joining them one by one costs the
// square of its length.
func detect(s string, imaged bool, classify func(string) (LinkKind, string)) []LinkSpan {
	var out []LinkSpan
	from := 0 // what stands before it is in out
	plain := func(end int) {
		if end > from {
			out = append(out, LinkSpan{Kind: LinkPlain, Text: s[from:end]})
			from = end
		}
	}
	// link appends the link in s[i:j], and the plain text before it.
	link := func(i, j int) bool {
		lead, core, _ := splitToken(s[i:j])
		kind, target := classify(core)
		if kind == LinkPlain {
			return false
		}
		plain(i + len(lead))
		from += len(core)
		out = append(out, LinkSpan{Kind: kind, Text: core, Target: target})
		return true
	}
	image := strings.Index(s, "![")
	for i := 0; i < len(s); {
		if isBreak(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && !isBreak(s[j]) {
			j++
		}
		// ![alt](target): the target is a link, whatever the alt is.
		if k := strings.LastIndex(s[i:j], "]("); k >= 0 && (imaged || image >= 0 && image < i+k) {
			i += k + 2
		}
		if !link(i, j) {
			t := s[i:j]
			k := strings.IndexByte(t, '=') + 1 // NAME=https://.. in a command or a setting
			if k > 0 && strings.Contains(t[k:], "://") {
				link(i+k, j)
			}
		}
		i = j
	}
	plain(len(s))
	return out
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

// isBreak: what no bare link goes across, a space or a table's bar.
func isBreak(b byte) bool { return isSpace(b) || b == '|' }

// Quotes and stops beyond ASCII around a bare link.
const (
	leadRunes  = "([{<\"'`*“‘„«（「『【"
	trailRunes = ".,;:!?\"'`*>“”’»…。，、；：！？）」』】"
)

// splitToken peels opening brackets and quotes off the front of a token
// and sentence punctuation and unbalanced closers off its end.
func splitToken(tok string) (lead, core, trail string) {
	core = strings.TrimLeft(tok, leadRunes)
	lead = tok[:len(tok)-len(core)]
	for len(core) > 0 {
		r, n := utf8.DecodeLastRuneInString(core)
		switch {
		case strings.ContainsRune(trailRunes, r) && r != utf8.RuneError:
		case r == ')' && strings.Count(core, "(") < strings.Count(core, ")"):
		case r == ']' && strings.Count(core, "[") < strings.Count(core, "]"):
		case r == '}' && strings.Count(core, "{") < strings.Count(core, "}"):
		default:
			return lead, core, tok[len(lead)+len(core):]
		}
		core = core[:len(core)-n]
	}
	return lead, core, tok[len(lead):]
}

// classify tells whether a whole token is a URL or a workspace path. A
// name that starts with www. is an https address.
func classify(t string) (LinkKind, string) {
	if CanOpen(t) {
		return LinkURL, t
	}
	if len(t) > 4 && strings.EqualFold(t[:4], "www.") {
		if u := "https://" + t; CanOpen(u) {
			if w, _ := parseWebURL(u); strings.Count(w.host, ".") >= 2 && hostLike(w.host) {
				return LinkURL, u
			}
		}
	}
	if p, ok := WorkspacePath(t); ok {
		return LinkPath, p
	}
	return LinkPlain, ""
}

// WorkspacePath reports whether t names a file under the guest's
// /workspace, and returns it relative to /workspace. It wants at least one
// directory and a file extension (notes/x.md, goal/y/shot.png), so prose
// like "and/or" or "1/2" stays text, and refuses "..", "." and empty
// segments, absolute paths outside /workspace, and anything with a scheme.
func WorkspacePath(t string) (string, bool) {
	if strings.HasPrefix(t, "/workspace/") {
		t = strings.TrimPrefix(t, "/workspace/")
	} else if strings.HasPrefix(t, "./") {
		t = t[2:]
	}
	if t == "" || len(t) > 1024 {
		return "", false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '.' || c == '_' || c == '-' || c == '/' || c == '+' || c == '@'
		if !ok {
			return "", false
		}
	}
	segs := strings.Split(t, "/")
	if len(segs) < 2 {
		return "", false
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return "", false
		}
	}
	name := segs[len(segs)-1]
	dot := strings.LastIndexByte(name, '.')
	if dot <= 0 || dot == len(name)-1 {
		return "", false
	}
	ext := name[dot+1:]
	if len(ext) > 8 {
		return "", false
	}
	letter := false
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letter = true
		case c >= '0' && c <= '9':
		default:
			return "", false
		}
	}
	return t, letter
}
