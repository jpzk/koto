package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func testServer(t *testing.T) (*server, *fakeClock, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>ui</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	a := newAuthStore(clk.now)
	code := a.rotate()
	ws := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	return newServer(a, dir, ws), clk, code
}

func authReq(code, origin string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7414/auth", strings.NewReader(`{"code":"`+code+`"}`))
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	return r
}

func do(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// loggedIn is what a browser has after /auth.
type loggedIn struct {
	*http.Cookie
	secret string
}

func (l loggedIn) cred() cred { return cred{l.Value, l.secret} }

// on puts the login on a request, as the page does.
func (l loggedIn) on(r *http.Request) {
	r.AddCookie(l.Cookie)
	r.Header.Set(secretHeader, l.secret)
}

// readLogin takes the login from an answer of /auth.
func readLogin(t *testing.T, r *http.Response) (l loggedIn) {
	t.Helper()
	defer r.Body.Close()
	var a authAnswer
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil || len(a.Secret) != 64 || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("auth answer: %v, secret of %d, headers %v", err, len(a.Secret), r.Header)
	}
	for _, c := range r.Cookies() {
		if c.Name == cookieName {
			return loggedIn{c, a.Secret}
		}
	}
	t.Fatal("no koto_web cookie")
	return l
}

func login(t *testing.T, h http.Handler, code string) loggedIn {
	t.Helper()
	w := do(h, authReq(code, "http://127.0.0.1:7414"))
	if w.Code != http.StatusOK {
		t.Fatalf("auth: got %d want 200", w.Code)
	}
	return readLogin(t, w.Result())
}

func TestNoCookie401(t *testing.T) {
	s, _, _ := testServer(t)
	h := s.handler()
	for _, p := range []string{"/ws", "/file?group=g&path=a.png"} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414"+p, nil)
		r.Header.Set("Origin", "http://127.0.0.1:7414")
		if w := do(h, r); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without cookie: got %d want 401", p, w.Code)
		}
		r.AddCookie(&http.Cookie{Name: cookieName, Value: "forged"})
		if w := do(h, r); w.Code != http.StatusUnauthorized {
			t.Errorf("%s forged cookie: got %d want 401", p, w.Code)
		}
	}
}

func TestCookieAttrsAndFile404(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	c := login(t, h, code)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || len(c.Value) != 64 {
		t.Fatalf("cookie attrs: %+v", c)
	}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414/file?group=g&path=a.png", nil)
	c.on(r)
	if w := do(h, r); w.Code != http.StatusNotImplemented {
		t.Fatalf("/file with cookie, no ReadFile: got %d want 501", w.Code)

	}
}

func TestCodeSingleUse(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	if w := do(h, authReq("wrong", "http://127.0.0.1:7414")); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong code: %d", w.Code)
	}
	login(t, h, code) // wrong guess did not burn it
	if w := do(h, authReq(code, "http://127.0.0.1:7414")); w.Code != http.StatusUnauthorized {
		t.Fatalf("reused code: got %d want 401", w.Code)
	}
}

func TestCodeExpires(t *testing.T) {
	s, clk, code := testServer(t)
	clk.t = clk.t.Add(codeTTL + time.Second)
	if w := do(s.handler(), authReq(code, "http://127.0.0.1:7414")); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired code: got %d want 401", w.Code)
	}
	// SIGHUP path: rotate gives a fresh working code, old one stays dead.
	n := s.auth.rotate()
	if n == code {
		t.Fatal("rotate returned same code")
	}
	login(t, s.handler(), n)
}

func TestWrongOrigin(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	for _, o := range []string{"", "null", "https://evil.example", "http://127.0.0.1:9999"} {
		if w := do(h, authReq(code, o)); w.Code != http.StatusForbidden {
			t.Errorf("auth origin %q: got %d want 403", o, w.Code)
		}
	}
	c := login(t, h, code)
	for _, o := range []string{"", "https://evil.example"} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414/ws", nil)
		c.on(r)
		if o != "" {
			r.Header.Set("Origin", o)
		}
		if w := do(h, r); w.Code != http.StatusForbidden {
			t.Errorf("ws origin %q: got %d want 403", o, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414/ws", nil)
	c.on(r)
	r.Header.Set("Origin", "http://127.0.0.1:7414")
	if w := do(h, r); w.Code != http.StatusTeapot {
		t.Fatalf("ws same origin + cookie: got %d want handler", w.Code)
	}
}

func TestStaticPublic(t *testing.T) {
	s, _, _ := testServer(t)
	w := do(s.handler(), httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414/", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ui") {
		t.Fatalf("static: %d %q", w.Code, w.Body.String())
	}
}
