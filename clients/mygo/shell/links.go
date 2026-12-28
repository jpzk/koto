package shell

import "strings"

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

// DetectLinks splits text into plain runs, http(s) URLs and workspace
// paths such as notes/x.md, goal/y/shot.png or /workspace/notes/x.md.
// Punctuation that ends a sentence or closes a bracket around a link stays
// plain text. Joining the Texts gives back s.
func DetectLinks(s string) []LinkSpan {
	var out []LinkSpan
	plain := func(t string) {
		if t == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].Kind == LinkPlain {
			out[n-1].Text += t
			return
		}
		out = append(out, LinkSpan{Kind: LinkPlain, Text: t})
	}
	for i := 0; i < len(s); {
		if isSpace(s[i]) {
			j := i
			for j < len(s) && isSpace(s[j]) {
				j++
			}
			plain(s[i:j])
			i = j
			continue
		}
		j := i
		for j < len(s) && !isSpace(s[j]) {
			j++
		}
		// ![alt](target): the target is a link, whatever the alt is.
		if k := strings.LastIndex(s[i:j], "]("); k >= 0 && strings.Contains(s[:i+k], "![") {
			plain(s[i : i+k+2])
			i += k + 2
		}
		lead, core, trail := splitToken(s[i:j])
		if kind, target := classify(core); kind != LinkPlain {
			plain(lead)
			out = append(out, LinkSpan{Kind: kind, Text: core, Target: target})
			plain(trail)
		} else {
			plain(s[i:j])
		}
		i = j
	}
	return out
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

// splitToken peels opening brackets and quotes off the front of a token
// and sentence punctuation and unbalanced closers off its end.
func splitToken(tok string) (lead, core, trail string) {
	i := 0
	for i < len(tok) && strings.IndexByte("([{<\"'`*", tok[i]) >= 0 {
		i++
	}
	lead, core = tok[:i], tok[i:]
	for len(core) > 0 {
		last := core[len(core)-1]
		switch {
		case strings.IndexByte(".,;:!?\"'`*>", last) >= 0:
		case last == ')' && strings.Count(core, "(") < strings.Count(core, ")"):
		case last == ']' && strings.Count(core, "[") < strings.Count(core, "]"):
		case last == '}' && strings.Count(core, "{") < strings.Count(core, "}"):
		default:
			return lead, core, tok[len(lead)+len(core):]
		}
		core = core[:len(core)-1]
	}
	return lead, core, tok[len(lead):]
}

// classify tells whether a whole token is a URL or a workspace path.
func classify(t string) (LinkKind, string) {
	for _, p := range []string{"https://", "http://"} {
		if len(t) > len(p) && strings.EqualFold(t[:len(p)], p) {
			host := t[len(p):]
			if k := strings.IndexAny(host, "/?#"); k >= 0 {
				host = host[:k]
			}
			if host == "" || strings.ContainsAny(host, "<>\"'\\") {
				return LinkPlain, ""
			}
			return LinkURL, t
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
