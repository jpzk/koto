package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// singleUseIssuer is a fake /oauth/token that enforces single-use refresh
// tokens (a reuse gets 400 refresh_token_reused, which Codex and koto treat
// as fatal) and commits the rotation BEFORE it replies.
type singleUseIssuer struct {
	mu      sync.Mutex
	used    map[string]int
	rotated chan struct{}
	access  string
}

func (s *singleUseIssuer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			http.NotFound(w, r)
			return
		}
		var m map[string]string
		_ = json.NewDecoder(r.Body).Decode(&m)
		rt := m["refresh_token"]
		s.mu.Lock()
		s.used[rt]++
		n := s.used[rt]
		s.mu.Unlock()
		if n > 1 {
			t.Logf("issuer: %q presented again -> refresh_token_reused", rt)
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "refresh_token_reused"}})
			return
		}
		t.Logf("issuer: consumed %q, rotated to rt-2", rt)
		select {
		case s.rotated <- struct{}{}:
		default:
		}
		// the reply leaves after some latency; the caller may be gone by then
		select {
		case <-r.Context().Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": s.access, "refresh_token": "rt-2"})
	}
}

// waitRefreshToken polls the auth file until it holds want or the deadline
// passes, and returns what is on disk.
func waitRefreshToken(t *testing.T, want string, d time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(d)
	got := ""
	for {
		if f, err := openaiReadAuthFile(); err == nil && f.Tokens != nil {
			got = f.Tokens.RefreshToken
		}
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A caller that goes away mid-refresh (guest hang-up, Codex abort, turn
// timeout) must not lose the rotated single-use refresh token: the refresh is
// detached from the caller, finishes and persists, and the next request from
// any group uses the new token instead of presenting the consumed one.
func TestOpenAIRefreshSurvivesCallerCancel(t *testing.T) {
	iss := &singleUseIssuer{used: map[string]int{}, rotated: make(chan struct{}, 1),
		access: fakeJWT(map[string]any{"exp": time.Now().Add(time.Hour).Unix()})}
	srv := httptest.NewServer(iss.handler(t))
	defer srv.Close()
	openaiTestEnv(t, srv)
	// access token inside the 5-min refresh window, still valid
	writeTestAuth(t, fakeJWT(map[string]any{"exp": time.Now().Add(2 * time.Minute).Unix()}), "rt-1", time.Now())

	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-iss.rotated; cancel() }()
	_, err := openaiCredential(ctx)
	t.Logf("request 1 (caller cancelled right after the rotation): err=%v", err)

	if got := waitRefreshToken(t, "rt-2", 5*time.Second); got != "rt-2" {
		t.Fatalf("rotated refresh token lost: on disk %q, want rt-2", got)
	}
	c, err := openaiCredential(context.Background())
	if err != nil || c.Token != iss.access {
		t.Fatalf("request 2 after a cancelled refresh: cred=%+v err=%v", c, err)
	}
	iss.mu.Lock()
	defer iss.mu.Unlock()
	if iss.used["rt-1"] != 1 {
		t.Fatalf("rt-1 presented %d times, want exactly 1", iss.used["rt-1"])
	}
}

// A second caller that joins while the first one cancels still gets the new
// token from the SAME refresh (single flight survives the cancel).
func TestOpenAIRefreshJoinerSurvivesFirstCallerCancel(t *testing.T) {
	iss := &singleUseIssuer{used: map[string]int{}, rotated: make(chan struct{}, 1),
		access: fakeJWT(map[string]any{"exp": time.Now().Add(time.Hour).Unix()})}
	srv := httptest.NewServer(iss.handler(t))
	defer srv.Close()
	openaiTestEnv(t, srv)
	writeTestAuth(t, fakeJWT(map[string]any{"exp": time.Now().Add(2 * time.Minute).Unix()}), "rt-1", time.Now())

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := openaiCredential(ctx); first <- err }()
	<-iss.rotated
	second := make(chan openaiCred, 1)
	go func() {
		c, err := openaiCredential(context.Background())
		if err != nil {
			t.Errorf("joiner: %v", err)
		}
		second <- c
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-first
	select {
	case c := <-second:
		if c.Token != iss.access {
			t.Fatalf("joiner got a stale token")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("joiner never returned")
	}
	if got := waitRefreshToken(t, "rt-2", 5*time.Second); got != "rt-2" {
		t.Fatalf("on disk %q, want rt-2", got)
	}
	iss.mu.Lock()
	defer iss.mu.Unlock()
	if iss.used["rt-1"] != 1 || iss.used["rt-2"] != 0 {
		t.Fatalf("issuer uses = %v, want rt-1 once", iss.used)
	}
}
