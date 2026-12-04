package main

// proxy_origin.go — where a proxied LLM request came from.
//
// The interactive harnesses of a group's shared terminal (`claude`, `codex`,
// `pi` from /shell; fcguest/shellharness.go) send X-Koto-Origin: shell. The
// proxy strips the header on EVERY leg before anything is relayed upstream
// (the Anthropic leg forwards an allowlist anyway, but the minimax and openai
// legs copy guest headers) and records the value as "origin" on the request's
// metrics.jsonl usage record, so shell usage is attributable.
//
// Attribution only, never authorization: anything inside the guest can send
// the header, just as anything inside the guest can reach the proxy. Shell
// usage is charged exactly like a turn's — to the group's budget key (koto has
// no per-goal token budgets; a goal's budget is its iteration cap) and under
// the same per-group in-flight limit.

import (
	"context"
	"net/http"
	"strings"
)

const (
	proxyOriginHeader = "X-Koto-Origin"
	proxyOriginShell  = "shell"
)

type proxyOriginKey struct{}

// proxyOriginStrip removes every X-Koto-Origin header from h and returns the
// recognised origin: "shell", or "" (a turn, or a value koto does not know —
// unknown values are dropped rather than written into the usage log).
func proxyOriginStrip(h http.Header) string {
	vs := h.Values(proxyOriginHeader)
	h.Del(proxyOriginHeader)
	for _, v := range vs {
		if strings.EqualFold(strings.TrimSpace(v), proxyOriginShell) {
			return proxyOriginShell
		}
	}
	return ""
}

// withProxyOrigin returns r carrying origin in its context ("" = unchanged).
func withProxyOrigin(r *http.Request, origin string) *http.Request {
	if origin == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), proxyOriginKey{}, origin))
}

// proxyOrigin is the origin withProxyOrigin recorded on r ("" = a turn).
func proxyOrigin(r *http.Request) string {
	if r == nil {
		return ""
	}
	s, _ := r.Context().Value(proxyOriginKey{}).(string)
	return s
}
