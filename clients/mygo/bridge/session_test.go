package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testOrigin = "http://127.0.0.1:7414"

// wsReq builds an authenticated same-origin /ws request (the stub WS handler
// answers 418 when auth passes).
func wsReq(c loggedIn) *http.Request {
	r := httptest.NewRequest(http.MethodGet, testOrigin+"/ws", nil)
	r.Header.Set("Origin", testOrigin)
	if c.Cookie != nil {
		c.on(r)
	}
	return r
}

func TestCookieMaxAgeMatchesTTL(t *testing.T) {
	s, _, code := testServer(t)
	s.auth.ttl = 3 * time.Hour
	c := login(t, s.handler(), code)
	if c.MaxAge != 3*3600 {
		t.Fatalf("cookie Max-Age = %d want %d", c.MaxAge, 3*3600)
	}
	if defaultSessionTTL != 7*24*time.Hour {
		t.Fatalf("default TTL = %s want 168h", defaultSessionTTL)
	}
}

func TestExpiredSessionRejected(t *testing.T) {
	s, clk, code := testServer(t)
	h := s.handler()
	c := login(t, h, code)
	clk.t = clk.t.Add(defaultSessionTTL - time.Second)
	if w := do(h, wsReq(c)); w.Code != http.StatusTeapot {
		t.Fatalf("session before TTL: got %d want handler", w.Code)
	}
	clk.t = clk.t.Add(time.Second)
	if w := do(h, wsReq(c)); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired session: got %d want 401", w.Code)
	}
	s.auth.mu.Lock()
	n := len(s.auth.sessions)
	s.auth.mu.Unlock()
	if n != 0 {
		t.Fatalf("expired session not dropped: %d live", n)
	}
}

func TestPruneDropsExpired(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	a := newAuthStore(clk.now)
	a.ttl = time.Hour
	for i := 0; i < 5; i++ {
		a.rotate()
		if _, ok := a.redeem(a.code); !ok {
			t.Fatal("redeem")
		}
	}
	clk.t = clk.t.Add(30 * time.Minute)
	a.rotate()
	fresh, _ := a.redeem(a.code)
	clk.t = clk.t.Add(31 * time.Minute) // first five expired, fresh one not
	a.prune()
	if len(a.sessions) != 1 || !a.valid(fresh) {
		t.Fatalf("after prune: %d live, fresh valid=%v", len(a.sessions), a.valid(fresh))
	}
	// pruneLoop runs and stops.
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { a.pruneLoop(time.Millisecond, stop); close(done) }()
	time.Sleep(5 * time.Millisecond)
	close(stop)
	<-done
}

func TestSessionCapEvictsOldest(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	a := newAuthStore(clk.now)
	var issued []cred
	for i := 0; i < maxSessions+3; i++ {
		clk.t = clk.t.Add(time.Second)
		a.rotate()
		s, ok := a.redeem(a.code)
		if !ok {
			t.Fatal("redeem")
		}
		issued = append(issued, s)
	}
	if len(a.sessions) != maxSessions {
		t.Fatalf("live sessions = %d want cap %d", len(a.sessions), maxSessions)
	}
	for i, s := range issued {
		want := i >= 3
		if got := a.valid(s); got != want {
			t.Errorf("session %d valid=%v want %v", i, got, want)
		}
	}
}

func logoutReq(c loggedIn, origin string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, testOrigin+"/logout", nil)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if c.Cookie != nil {
		c.on(r)
	}
	return r
}

func TestLogoutInvalidatesCookie(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	c := login(t, h, code)
	// No cookie: 401. Cross-origin: 403. GET: 405. None of them log out.
	if w := do(h, logoutReq(loggedIn{}, testOrigin)); w.Code != http.StatusUnauthorized {
		t.Fatalf("logout no cookie: got %d want 401", w.Code)
	}
	if w := do(h, logoutReq(c, "https://evil.example")); w.Code != http.StatusForbidden {
		t.Fatalf("logout cross-origin: got %d want 403", w.Code)
	}
	if w := do(h, logoutReq(c, "")); w.Code != http.StatusForbidden {
		t.Fatalf("logout no origin: got %d want 403", w.Code)
	}
	g := httptest.NewRequest(http.MethodGet, testOrigin+"/logout", nil)
	g.Header.Set("Origin", testOrigin)
	c.on(g)
	if w := do(h, g); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("logout GET: got %d want 405", w.Code)
	}
	if w := do(h, wsReq(c)); w.Code != http.StatusTeapot {
		t.Fatalf("session should survive refused logouts: %d", w.Code)
	}
	w := do(h, logoutReq(c, testOrigin))
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout: got %d want 204", w.Code)
	}
	var cleared *http.Cookie
	for _, k := range w.Result().Cookies() {
		if k.Name == cookieName {
			cleared = k
		}
	}
	if cleared == nil || cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Fatalf("logout did not clear cookie: %+v", cleared)
	}
	if w := do(h, wsReq(c)); w.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie after logout: got %d want 401", w.Code)
	}
	if w := do(h, logoutReq(c, testOrigin)); w.Code != http.StatusUnauthorized {
		t.Fatalf("second logout: got %d want 401", w.Code)
	}
}

// Sessions survive a restart through -session-file, which holds hashes only.
func TestSessionFileSurvivesRestart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sessions.json")
	a := newAuthStore(nil)
	if err := a.loadSessions(p); err != nil {
		t.Fatal(err)
	}
	code := a.rotate()
	s, ok := a.redeem(code)
	if !ok {
		t.Fatal("redeem failed")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), s.cookie) || strings.Contains(string(b), s.secret) {
		t.Fatal("the file holds the cookie or the secret")
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	b2 := newAuthStore(nil)
	if err := b2.loadSessions(p); err != nil {
		t.Fatal(err)
	}
	if !b2.valid(s) {
		t.Fatal("session lost across restart")
	}
	if !b2.revoke(s.cookie) {
		t.Fatal("revoke")
	}
	b3 := newAuthStore(nil)
	_ = b3.loadSessions(p)
	if b3.valid(s) {
		t.Fatal("logout did not persist")
	}
}

// A session file others may write (or in a directory they may write) is
// refused: its writer could mint a login. A future-dated entry is dropped,
// and an in-memory one counts as expired.
func TestSessionFileRefusesForgeable(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.json")
	if err := os.WriteFile(p, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := newAuthStore(nil).loadSessions(p); err == nil {
		t.Fatal("0666 session file loaded")
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := newAuthStore(nil).loadSessions(p); err == nil {
		t.Fatal("session file in a 0777 directory loaded")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	future, past := strings.Repeat("a", 128), strings.Repeat("b", 128)
	now := time.Now()
	body := fmt.Sprintf(`{%q:%d,%q:%d,"zz":%d}`, future, now.Add(50*365*24*time.Hour).Unix(), past, now.Add(-time.Hour).Unix(), now.Unix())
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newAuthStore(nil)
	if err := a.loadSessions(p); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.sessions[future[:64]]; ok {
		t.Fatal("future-dated session loaded")
	}
	if _, ok := a.sessions[past[:64]]; !ok || len(a.sessions) != 1 {
		t.Fatalf("sessions after load: %v", a.sessions)
	}
	if !a.expiredLocked(now.Add(time.Hour)) {
		t.Fatal("a last use in the future is not expired")
	}
}
