package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// The Venice leg relays only allowlisted guest request headers, like the
// Anthropic leg: anything the guest invents stays inside koto.
func TestProxyVeniceRelaysOnlyAllowlistedHeaders(t *testing.T) {
	_ = claudeCapsEnv(t, providerVenice)
	capsTestEnv(t)
	if err := os.WriteFile(veniceKeyPath(), []byte("venice-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	t.Cleanup(up.Close)
	prev := veniceUpstream
	t.Cleanup(func() { veniceUpstream = prev })
	veniceUpstream = up.URL

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[]}`))
	r.Header.Set("Authorization", "Bearer proxied")
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("User-Agent", "guest-agent/1")
	r.Header.Set("X-Stainless-Arch", "x64")
	denied := []string{"Cookie", "X-Forwarded-For", "Proxy-Authorization", "X-Guest-Invented", "Forwarded", "Te", "X-Venice-Option", "Traceparent"}
	for _, h := range denied {
		r.Header.Set(h, "guest-"+h)
	}
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if got == nil {
		t.Fatal("upstream never called")
	}
	for _, h := range denied {
		if v := got.Get(h); v != "" {
			t.Errorf("guest header %s relayed to venice: %q", h, v)
		}
	}
	if got.Get("Authorization") != "Bearer venice-test-key" {
		t.Errorf("Authorization = %q, want the operator key", got.Get("Authorization"))
	}
	if got.Get("Accept") != "text/event-stream" || got.Get("User-Agent") != "guest-agent/1" {
		t.Errorf("allowlisted headers not relayed: accept=%q ua=%q", got.Get("Accept"), got.Get("User-Agent"))
	}
	if got.Get("X-Stainless-Arch") != "x64" {
		t.Errorf("x-stainless SDK header not relayed")
	}
	if got.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", got.Get("Content-Type"))
	}
}
