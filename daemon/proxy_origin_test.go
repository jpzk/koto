package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxyOriginStrip(t *testing.T) {
	for _, c := range []struct {
		vals []string
		want string
	}{
		{nil, ""},
		{[]string{"shell"}, "shell"},
		{[]string{" Shell "}, "shell"},
		{[]string{"turn"}, ""},
		{[]string{"evil\r\nx: y"}, ""},
		{[]string{"other", "shell"}, "shell"},
	} {
		h := http.Header{}
		for _, v := range c.vals {
			h.Add(proxyOriginHeader, v)
		}
		if got := proxyOriginStrip(h); got != c.want {
			t.Errorf("%q: origin %q, want %q", c.vals, got, c.want)
		}
		if _, ok := h[http.CanonicalHeaderKey(proxyOriginHeader)]; ok {
			t.Errorf("%q: header not stripped", c.vals)
		}
	}
	r := httptest.NewRequest("POST", "/v1/messages", nil)
	if proxyOrigin(r) != "" || proxyOrigin(withProxyOrigin(r, "")) != "" {
		t.Fatal("a request without origin must read as a turn")
	}
	if proxyOrigin(withProxyOrigin(r, "shell")) != "shell" {
		t.Fatal("origin lost in the context")
	}
}

// A shell harness's request (X-Koto-Origin: shell) is relayed WITHOUT the
// header — on the minimax leg, which copies guest headers — and its usage
// record says origin=shell; a turn's request leaves the record unchanged (no
// origin key at all). Same budget key either way: shell usage is the group's.
func TestProxyShellOriginTaggedOnUsageRecord(t *testing.T) {
	u := minimaxEnv(t, mmHostKey)
	minimaxRemainsAsync = func(func()) {}
	r := mmGuestReq("POST", "/anthropic/v1/messages")
	r.Header.Set("x-api-key", "proxied")
	r.Header.Set("X-Koto-Origin", "shell")
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, r)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	for k := range u.last().Header {
		if strings.EqualFold(k, "X-Koto-Origin") {
			t.Fatal("X-Koto-Origin was relayed upstream")
		}
	}
	m := mmLastMetric(t)
	if m["origin"] != "shell" {
		t.Fatalf("shell request record: origin %v, want shell (%v)", m["origin"], m)
	}
	if m["budget_key"] != "minimax/subscription" || m["group"] != "tg" {
		t.Fatalf("shell usage must be charged like a turn's: %v", m)
	}

	r = mmGuestReq("POST", "/anthropic/v1/messages")
	r.Header.Set("x-api-key", "proxied")
	(&handler{group: "tg"}).ServeHTTP(httptest.NewRecorder(), r)
	m = mmLastMetric(t)
	if _, ok := m["origin"]; ok {
		t.Fatalf("turn record grew an origin key: %v", m)
	}
	if m["budget_key"] != "minimax/subscription" {
		t.Fatalf("turn record %v", m)
	}
}
