package main

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const day = 24 * time.Hour

// probe asks /file without a path, as the app does when it starts: 400 for a
// whole login. The second value is the koto_web cookie of the answer.
func probe(h http.Handler, c cred) (int, *http.Cookie) {
	r := httptest.NewRequest(http.MethodGet, testOrigin+"/file", nil)
	return askAs(h, r, c)
}

func askAs(h http.Handler, r *http.Request, c cred) (int, *http.Cookie) {
	if c.cookie != "" {
		r.AddCookie(&http.Cookie{Name: cookieName, Value: c.cookie})
	}
	if c.secret != "" {
		r.Header.Set(secretHeader, c.secret)
	}
	w := do(h, r)
	for _, k := range w.Result().Cookies() {
		if k.Name == cookieName {
			return w.Code, k
		}
	}
	return w.Code, nil
}

func TestUseMovesTheExpiry(t *testing.T) {
	s, clk, code := testServer(t)
	s.videos = &fakeVideo{data: videoBytes(100), id: vidA}
	h := s.handler()
	first := login(t, h, code)
	for i := range 4 { // 24 days, used every 6
		clk.t = clk.t.Add(6 * day)
		code, k := probe(h, first.cred())
		if code != http.StatusBadRequest {
			t.Fatalf("day %d: %d, want a login", 6*(i+1), code)
		}
		if k == nil || k.Value != first.Value || k.MaxAge != int(7*day/time.Second) || k.MaxAge != first.MaxAge ||
			!k.HttpOnly || !k.Secure || k.SameSite != http.SameSiteStrictMode || k.Path != "/" {
			t.Fatalf("day %d: cookie %+v, want it as from /auth", 6*(i+1), k)
		}
	}
	other := login(t, h, s.auth.rotate())
	video := videoPath + "&ticket=" + freshTicket(s, first.Value, videoRef{Group: "g", Path: "a.mp4"})
	if code, k := askAs(h, httptest.NewRequest(http.MethodGet, testOrigin+video, nil), first.cred()); code != 200 || k != nil {
		t.Errorf("video: %d, cookie %v", code, k)
	}

	// Half a login gets no cookie and moves nothing.
	halves := func() {
		t.Helper()
		for name, c := range map[string]cred{
			"cookie": {cookie: first.Value}, "secret": {secret: first.secret}, "of two": {first.Value, other.secret},
		} {
			if code, k := probe(h, c); code != 401 || k != nil {
				t.Errorf("%s: %d, cookie %v", name, code, k)
			}
			r := httptest.NewRequest(http.MethodPost, testOrigin+"/video/ticket", strings.NewReader(`{"group":"g","path":"p"}`))
			r.Header.Set("Origin", testOrigin)
			if code, k := askAs(h, r, c); code != 401 || k != nil {
				t.Errorf("%s: ticket %d, cookie %v", name, code, k)
			}
		}
		// The cookie alone may open a socket, to prove the secret there.
		r := httptest.NewRequest(http.MethodGet, testOrigin+"/ws", nil)
		r.Header.Set("Origin", testOrigin)
		if code, k := askAs(h, r, cred{cookie: first.Value}); code != http.StatusTeapot || k != nil {
			t.Errorf("socket: %d, cookie %v", code, k)
		}
	}
	halves()
	clk.t = clk.t.Add(7*day - time.Second)
	halves()
	clk.t = clk.t.Add(time.Second)
	if code, k := probe(h, first.cred()); code != 401 || k != nil {
		t.Errorf("7 days unused: %d, cookie %v, want 401", code, k)
	}
}

func TestEvictsTheLongestUnused(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	a := newAuthStore(clk.now)
	a.maxLive = 2
	pair := func() cred {
		clk.t = clk.t.Add(time.Second)
		c, _ := a.redeem(a.rotate())
		return c
	}
	first, second := pair(), pair()
	clk.t = clk.t.Add(time.Second)
	a.valid(first)
	pair()
	if !a.valid(first) || a.valid(second) {
		t.Error("the one in use was evicted")
	}
}

// The store holds a login for as long as a proved socket is open, and what else
// is open lives as long; the end still comes at once.
func TestOpenSocketOutlivesTheExpiry(t *testing.T) {
	const ttl = 600 * time.Millisecond
	for name, end := range map[string]func(o *openSite, sess cred){
		"logout": func(o *openSite, sess cred) {
			if code, _ := o.thief(sess, "POST", "/logout", ""); code != 204 {
				o.t.Errorf("logout: %d", code)
			}
		},
		"logout-all": func(o *openSite, _ cred) { logoutAll(o.auth, func(string) {}) },
	} {
		t.Run(name, func(t *testing.T) {
			o := newOpenSite(t, ttl)
			sess, idle, waits := o.session(), o.session(), o.session()
			ws, file := o.ws(sess), o.get(sess, filePath)
			o.rawWS(waits.cookie) // proves nothing
			time.Sleep(3 * ttl)
			if o.auth.valid(idle) || o.auth.valid(waits) {
				t.Error("an unused login lives on")
			}
			if !alive(ws) {
				t.Fatal("the socket ended with the old expiry")
			}
			if n := o.auth.openCount(sess); n != 2 {
				t.Errorf("%d open requests, want the socket and the file", n)
			}
			start := time.Now()
			end(o, sess)
			if _, ok := ends(ws); !ok {
				t.Error("the socket is still open")
			}
			if _, ok := ends(file); !ok {
				t.Error("the file is still open")
			}
			if d := time.Since(start); d > ttl/2 {
				t.Errorf("ended after %v, want at once", d)
			}
			if o.auth.valid(sess) {
				t.Error("still logged in")
			}
		})
	}
}

func fileStore(t *testing.T, clk *fakeClock) (a *authStore, path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "sessions.json")
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	return restarted(t, clk, path), path
}

func restarted(t *testing.T, clk *fakeClock, path string) *authStore {
	t.Helper()
	a := newAuthStore(clk.now)
	if err := a.loadSessions(path); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestLastUseInTheFile(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	a, path := fileStore(t, clk)
	sess, _ := a.redeem(a.rotate())
	was, _ := os.Stat(path)
	writes := 0
	step := func(d time.Duration) {
		clk.t = clk.t.Add(d)
		if now, err := os.Stat(path); err != nil {
			t.Fatal(err)
		} else if !os.SameFile(was, now) { // every write is a new file
			was, writes = now, writes+1
		}
	}
	for range 3 * 24 * 60 { // three days, a request every minute
		if !a.valid(sess) {
			t.Fatal("logged out")
		}
		step(time.Minute)
	}
	if writes < 3*24-3 || writes > 3*24 {
		t.Errorf("%d writes in 72 hours, want about one an hour", writes)
	}
	// The restart: the login goes on from the last use, not from the pairing.
	clk.t = clk.t.Add(7*day - 2*time.Hour)
	a = restarted(t, clk, path)
	if !a.valid(sess) {
		t.Fatal("the restart forgot the last use")
	}
	// Only an open socket, seen by the sweep.
	_, leave, ok := a.attach(t.Context(), sess, true)
	if !ok {
		t.Fatal("attach")
	}
	writes = 0
	for range 10 * 24 * 6 {
		a.prune()
		step(pruneEvery)
	}
	if writes < 200 || writes > 240 {
		t.Errorf("%d writes in 240 hours of an open socket", writes)
	}
	clk.t = clk.t.Add(7*day - 2*time.Hour)
	if !restarted(t, clk, path).valid(sess) {
		t.Error("the restart forgot the open socket")
	}
	leave()
	clk.t = clk.t.Add(7 * day)
	if a.valid(sess) || restarted(t, clk, path).valid(sess) {
		t.Error("an unused login lives on")
	}
}

func TestBadTimesEndTheLogin(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	now := clk.t.Unix()
	secret := "secret"
	for name, tc := range map[string]struct {
		ts    int64
		loads bool
	}{
		"now": {now, true}, "skew": {now + 30, true}, "future": {now + 120, false}, "far future": {now + 1e9, false},
		"max": {math.MaxInt64, false}, "min": {math.MinInt64, false}, "zero": {0, false}, "negative": {-now, false},
	} {
		t.Run(name, func(t *testing.T) {
			clk := &fakeClock{t: clk.t}
			_, path := fileStore(t, clk)
			body := fmt.Sprintf(`{%q:%d}`, sessKey("c")+sessKey(secret), tc.ts)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := len(restarted(t, clk, path).sessions); (got == 1) != tc.loads {
				t.Fatalf("%d sessions, want loaded %v", got, tc.loads)
			}
			if tc.loads {
				clk.t = clk.t.Add(7*day + clockSkew)
				if a := restarted(t, clk, path); a.known("c") {
					t.Error("it does not end")
				}
			}
		})
	}
	// The clock goes back a year under a running koto-web and never returns:
	// the last use is in the future, and that is no login.
	a, path := fileStore(t, clk)
	sess, _ := a.redeem(a.rotate())
	clk.t = clk.t.Add(-365 * day)
	if a.valid(sess) || restarted(t, clk, path).valid(sess) {
		t.Error("a last use in the future still counts")
	}
	// Back by less than the skew: a use corrects memory and file.
	sess, _ = a.redeem(a.rotate())
	clk.t = clk.t.Add(-clockSkew / 2)
	if !a.valid(sess) {
		t.Fatal("logged out by a small step")
	}
	clk.t = clk.t.Add(7 * day)
	if a.valid(sess) || restarted(t, clk, path).valid(sess) {
		t.Error("the step back made the login longer")
	}
}

// A request open next to a socket is watched once per TTL, not in a loop: the
// last use on record is old then, but the session is in use.
func TestWatchDoesNotSpin(t *testing.T) {
	var reads atomic.Int32
	a := newAuthStore(func() time.Time { reads.Add(1); return time.Now() })
	a.ttl = 100 * time.Millisecond
	sess, _ := a.redeem(a.rotate())
	_, leaveSocket, _ := a.attach(t.Context(), sess, true)
	ctx, leaveFile, _ := a.attach(t.Context(), sess, false)
	defer leaveFile()
	reads.Store(0)
	time.Sleep(5 * a.ttl)
	if n := reads.Load(); n > 40 {
		t.Errorf("%d looks at the clock in 5 TTLs", n)
	}
	if ctx.Err() != nil {
		t.Fatal("the file ended while the socket was open")
	}
	leaveSocket()
	select {
	case <-ctx.Done():
	case <-time.After(20 * a.ttl):
		t.Error("the file outlives the session")
	}
}
