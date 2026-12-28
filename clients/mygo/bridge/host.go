package main

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// hostAllow is the DNS-rebinding defence: every request's Host header must
// name this bridge. Loopback names (127.0.0.1, localhost, [::1]) are allowed
// on the port the request actually arrived on; anything else (for example
// the tailnet name tailscale serve forwards) must be listed with -allow-host.
// An entry without a port matches any port; with a port it must match.
type hostAllow struct {
	port  string          // fallback listen port when the conn's local addr is unknown
	extra map[string]bool // lower-cased host or host:port
}

func newHostAllow(listenAddr string, extra []string) (*hostAllow, error) {
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen addr %q: %w", listenAddr, err)
	}
	h := &hostAllow{port: port, extra: map[string]bool{}}
	for _, e := range extra {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" || strings.ContainsAny(e, "/ @") {
			return nil, fmt.Errorf("-allow-host %q: want host or host:port", e)
		}
		h.extra[e] = true
	}
	return h, nil
}

func (h *hostAllow) ok(r *http.Request) bool {
	host := strings.ToLower(r.Host)
	if host == "" {
		return false
	}
	if h.extra[host] {
		return true
	}
	name, port, err := net.SplitHostPort(host)
	if err != nil {
		// no port in Host: only an explicit portless entry matches
		return false
	}
	if h.extra[name] || h.extra["["+name+"]"] {
		return true
	}
	switch name {
	case "127.0.0.1", "localhost", "::1":
	default:
		return false
	}
	want := h.port
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if _, p, err := net.SplitHostPort(la.String()); err == nil {
			want = p
		}
	}
	return port == want
}

// wrap rejects a foreign Host with 421 Misdirected Request before any
// handler (static, /auth, /ws, /file, /video, /logout) runs.
func (h *hostAllow) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.ok(r) {
			http.Error(w, "misdirected request: host not allowed", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }
