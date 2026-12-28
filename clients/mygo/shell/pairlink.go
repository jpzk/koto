package shell

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// pairlink.go: the addresses of the login screen. Whoever makes a QR code
// writes one, so a scanned link is hostile input, and a typed address leads the
// browser away. Both have one exact shape and nothing is repaired in them:
// browsers do that, each in its own way.

// maxPairLink is the longest pairing link: the longest host name there is, the
// port and the code.
const maxPairLink = 300

// PairLink is a pairing link, https://host:port/#pair=<code>.
type PairLink struct {
	Origin string // as location.origin has it: lower case, punycode, no default port
	Code   string // 6 hex digits, lower case
}

// Host is the link's host with its port, as it is shown.
func (l PairLink) Host() string {
	_, host, _ := strings.Cut(l.Origin, "://")
	return host
}

var errPairLink = errors.New("That is not a koto pairing code.")

// ParsePairLink reads the text of a scanned QR code.
func ParsePairLink(s string) (PairLink, error) {
	if len(s) > maxPairLink {
		return PairLink{}, errPairLink
	}
	address, code, ok := strings.Cut(s, "/#pair=")
	if !ok || !isCode(code) {
		return PairLink{}, errPairLink
	}
	origin, err := parseOrigin(address)
	if err != nil {
		return PairLink{}, errPairLink
	}
	return PairLink{Origin: origin, Code: code}, nil
}

// isCode: 6 hex digits as the bridge writes them.
func isCode(s string) bool {
	return len(s) == 6 && strings.Trim(s, "0123456789abcdef") == ""
}

var (
	errAddress = errors.New("The address looks like https://koto.example:8444, with nothing after it.")
	errNoHTTPS = errors.New("The address must start with https://.")
)

// parseTyped reads the address field: https:// may be left out and a slash may
// follow, as in what a browser shows.
func parseTyped(s string) (string, error) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "/")
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	return parseOrigin(s)
}

// parseOrigin reads scheme://host[:port] and returns it as a browser's
// location.origin. It is https, or http on this device.
func parseOrigin(s string) (string, error) {
	if len(s) > maxPairLink {
		return "", errAddress
	}
	scheme, rest, ok := strings.Cut(s, "://")
	scheme = strings.ToLower(scheme)
	if !ok || scheme != "https" && scheme != "http" {
		return "", errAddress
	}
	host, port := rest, ""
	if k := strings.LastIndexByte(rest, ':'); k > strings.LastIndexByte(rest, ']') {
		host, port = rest[:k], rest[k+1:]
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return "", errAddress
		}
	}
	host, loopback, ok := parseHost(host)
	if !ok {
		return "", errAddress
	}
	if scheme == "http" && !loopback {
		return "", errNoHTTPS
	}
	if port != "" && !(scheme == "https" && port == "443" || scheme == "http" && port == "80") {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}

// parseHost returns a host in lower case and punycode. An IP address has its
// one usual form: browsers also take 0x7f.1 or 2130706433 for one.
func parseHost(h string) (host string, loopback, ok bool) {
	if in, found := strings.CutPrefix(h, "["); found {
		in, found = strings.CutSuffix(in, "]")
		ip, err := netip.ParseAddr(in)
		if !found || err != nil || !ip.Is6() || ip.Is4In6() || ip.Zone() != "" {
			return "", false, false
		}
		return "[" + ip.String() + "]", ip.IsLoopback(), true
	}
	if ip, err := netip.ParseAddr(h); err == nil && ip.Is4() {
		return ip.String(), ip.IsLoopback(), true
	}
	host, err := idna.Lookup.ToASCII(h)
	if err != nil || host == "" || len(host) > 253 {
		return "", false, false
	}
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	if last == "" || last[0] >= '0' && last[0] <= '9' { // no such top-level domain
		return "", false, false
	}
	for _, l := range labels {
		if l == "" || strings.Trim(l, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return "", false, false
		}
	}
	return host, host == "localhost", true
}
