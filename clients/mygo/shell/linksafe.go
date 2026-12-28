package shell

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"unicode"
)

// linksafe.go: what a link may open, and when it asks first. Link text and
// targets are written by agents and treated as hostile: only http and https
// addresses open, and one that hides where it goes shows its real address
// before it does (linkReasons).

// maxURL is the longest address that is a link.
const maxURL = 4096

// webURL is an http or https address taken apart.
type webURL struct {
	scheme string // "http" or "https"
	user   string // what stands before an @, "" without one
	host   string // lower case, without port
}

// parseWebURL takes u apart, or refuses it: another scheme, no host, or a
// host with characters no host has. It is stricter than browsers, which
// repair much of that, each in its own way.
func parseWebURL(u string) (webURL, bool) {
	var w webURL
	rest := ""
	for _, s := range []string{"https", "http"} {
		if p := s + "://"; len(u) > len(p) && strings.EqualFold(u[:len(p)], p) {
			w.scheme, rest = s, u[len(p):]
			break
		}
	}
	if w.scheme == "" || len(u) > maxURL {
		return w, false
	}
	if k := strings.IndexAny(rest, "/?#"); k >= 0 {
		rest = rest[:k]
	}
	if k := strings.LastIndexByte(rest, '@'); k >= 0 {
		w.user, rest = rest[:k], rest[k+1:]
		if strings.ContainsAny(w.user, "\\<>\"' ") {
			return w, false
		}
	}
	if strings.HasPrefix(rest, "[") { // IPv6
		k := strings.IndexByte(rest, ']')
		if k < 0 {
			return w, false
		}
		if ip, err := netip.ParseAddr(rest[1:k]); err != nil || ip.Zone() != "" {
			return w, false
		}
		w.host, rest = strings.ToLower(rest[:k+1]), rest[k+1:]
	} else {
		k := strings.IndexByte(rest, ':')
		if k < 0 {
			k = len(rest)
		}
		w.host, rest = strings.ToLower(rest[:k]), rest[k:]
		if w.host == "" || w.host[0] == '.' || strings.Contains(w.host, "..") {
			return w, false
		}
		for _, r := range w.host {
			if r < 0x80 && !isHostByte(byte(r)) || unicode.IsSpace(r) || r == unicode.ReplacementChar {
				return w, false
			}
		}
	}
	if rest != "" && (len(rest) > 6 || strings.Trim(rest[1:], "0123456789") != "") {
		return w, false
	}
	return w, true
}

func isHostByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '.' || b == '_'
}

// CanOpen reports whether the client may open u at all: http and https only.
func CanOpen(u string) bool {
	_, ok := parseWebURL(u)
	return ok
}

// linkReasons says why the link that reads label and goes to target asks
// before it opens; none when it opens at once.
func linkReasons(target, label string) []string {
	w, ok := parseWebURL(target)
	if !ok {
		return []string{"not a web address"}
	}
	var out []string
	for _, h := range shownHosts(label) {
		if !sameHost(h, w.host) {
			out = append(out, fmt.Sprintf("The text shows %s, the link goes to %s.", plainAddress(h), plainAddress(w.host)))
			break
		}
	}
	if w.user != "" {
		out = append(out, "It has a name or password before the host.")
	}
	if foreignHost(w.host) {
		out = append(out, "The host has letters that can look like others.")
	}
	if strings.ContainsFunc(target, hiddenRune) || strings.ContainsFunc(label, misleadingRune) {
		out = append(out, "It has hidden characters.")
	}
	if w.scheme == "http" {
		out = append(out, httpReason)
	}
	return out
}

const httpReason = "It is not encrypted (http)."

// foreignHost: the host has a punycode label or letters beyond ASCII.
func foreignHost(h string) bool {
	for _, l := range strings.Split(h, ".") {
		if strings.HasPrefix(l, "xn--") {
			return true
		}
	}
	return strings.ContainsFunc(h, func(r rune) bool { return r >= 0x80 })
}

// hiddenRune: a control or format character, or a space other than ' '.
func hiddenRune(r rune) bool {
	return r != ' ' && !unicode.IsPrint(r)
}

// misleadingRune: a control or a bidi mark, which can show a text in
// another order than it is in. The joiners of emoji are none.
func misleadingRune(r rune) bool {
	return unicode.Is(unicode.Bidi_Control, r) || unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r'
}

// plainAddress is an address as it is shown: hidden characters, and
// letters beyond ASCII in the host, as %XX. It opens the same page.
func plainAddress(u string) string {
	end := 0
	if k := strings.Index(u, "://"); k >= 0 {
		end = k + 3
	}
	if k := strings.IndexAny(u[end:], "/?#"); k >= 0 {
		end += k
	} else {
		end = len(u)
	}
	var b strings.Builder
	for i, r := range u {
		if hiddenRune(r) || r == ' ' || r == unicode.ReplacementChar || i < end && r >= 0x80 {
			for _, c := range []byte(string(r)) {
				fmt.Fprintf(&b, "%%%02X", c)
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// sameHost compares hosts; a leading "www." makes no difference.
func sameHost(a, b string) bool {
	norm := func(h string) string {
		return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(h), "."), "www.")
	}
	return norm(a) == norm(b)
}

// fileEndings are common endings of file names that are no top-level
// domain: "proxy.go" shows no host. README.md does, .md is a country's.
var fileEndings = strings.Fields("bak bin cfg conf css csv diff exe gif go gz htm html ini jpeg jpg js json jsx lock log mjs mod patch " +
	"pdf png proto sql sum svg tar tgz toml ts tsx txt wasm webp xml yaml yml")

// shownHosts returns the hosts a reader sees in a link's text: that of
// each address, and each word that is a host by its form.
func shownHosts(label string) []string {
	// What the eye does not see, or takes for a plain character.
	label = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			return ' '
		case r == '\u3002' || r == '\uff61' || r == '\u2024': // full stops, a dot leader
			return '.'
		case r >= 0xff01 && r <= 0xff5e: // full width ASCII
			return r - 0xff01 + '!'
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r) || unicode.Is(unicode.Variation_Selector, r):
			return -1
		}
		return r
	}, label)
	var out []string
	for _, tok := range strings.FieldsFunc(label, func(r rune) bool { return strings.ContainsRune(" ()[]{}<>\"'`,;|", r) }) {
		scheme := false
		if k := strings.Index(tok, "://"); k >= 0 {
			tok, scheme = tok[k+3:], true
		}
		tok = strings.TrimLeft(tok, "/\\")
		if k := strings.IndexAny(tok, "/\\?#"); k >= 0 {
			tok = tok[:k]
		}
		if scheme {
			tok = tok[strings.LastIndexByte(tok, '@')+1:]
		}
		for _, p := range strings.FieldsFunc(tok, func(r rune) bool { return strings.ContainsRune(":@=", r) }) {
			p = strings.TrimFunc(p, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
			if p != "" && (scheme || hostLike(p)) {
				out = append(out, strings.ToLower(p))
			}
			if scheme {
				break // a port follows
			}
		}
	}
	return out
}

// hostLike: words joined by dots that end in a possible top-level domain,
// or an IPv4 address.
func hostLike(s string) bool {
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Is4()
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 || slices.Contains(labels, "") {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != '.' && r != '-' && r != '_' {
			return false
		}
	}
	last := strings.ToLower(labels[len(labels)-1])
	if strings.HasPrefix(last, "xn--") {
		return true
	}
	return len([]rune(last)) >= 2 && !strings.ContainsFunc(last, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsMark(r) }) &&
		!slices.Contains(fileEndings, last)
}
