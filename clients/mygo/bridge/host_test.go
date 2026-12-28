package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// hostReq builds a request to 127.0.0.1:7414 carrying an arbitrary Host.
func hostReq(method, path, host string, body string) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:7414"+path, strings.NewReader(body))
	r.Host = host
	if method != http.MethodGet {
		r.Header.Set("Origin", "http://"+host)
	}
	return r
}

// A foreign Host (DNS rebinding) is refused on every route, even with a
// valid session cookie and a matching Origin.
func TestForeignHostRejected(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	ck := login(t, h, code)
	for _, host := range []string{"evil.example", "evil.example:7414", "127.0.0.1:9999", "localhost", "127.0.0.2:7414", ""} {
		for _, rt := range []struct{ method, path, body string }{
			{http.MethodGet, "/", ""},
			{http.MethodGet, "/index.html", ""},
			{http.MethodPost, "/auth", `{"code":"` + code + `"}`},
			{http.MethodGet, "/ws", ""},
			{http.MethodGet, "/file?group=g&path=a.png", ""},
			{http.MethodPost, "/logout", ""},
		} {
			r := hostReq(rt.method, rt.path, host, rt.body)
			r.AddCookie(ck)
			if rt.path == "/ws" {
				r.Header.Set("Origin", "http://"+host)
			}
			if w := do(h, r); w.Code != http.StatusMisdirectedRequest {
				t.Errorf("Host %q %s %s: got %d want 421", host, rt.method, rt.path, w.Code)
			}
		}
	}
	// the cookie survived: the foreign /logout never reached the handler
	if !s.auth.valid(ck.Value) {
		t.Error("foreign-Host /logout revoked the session")
	}
}

func TestLoopbackHostsAllowed(t *testing.T) {
	s, _, _ := testServer(t)
	h := s.handler()
	for _, host := range []string{"127.0.0.1:7414", "localhost:7414", "LOCALHOST:7414", "[::1]:7414"} {
		if w := do(h, hostReq(http.MethodGet, "/", host, "")); w.Code != http.StatusOK {
			t.Errorf("Host %q: got %d want 200", host, w.Code)
		}
	}
}

// -allow-host entries: portless matches any port, host:port matches exactly.
func TestAllowHostAccepted(t *testing.T) {
	s, _, code := testServer(t)
	var err error
	const ts = "koto-vm-koto.burro-beaufort.ts.net"
	s.hosts, err = newHostAllow("127.0.0.1:7414", []string{ts, "box.lan:8080"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.handler()
	for host, want := range map[string]int{
		ts:           200,
		ts + ":8444": 200,
		"KOTO-VM-KOTO.burro-beaufort.ts.net:8444": 200,
		"box.lan:8080": 200,
		"box.lan:8081": 421,
		"box.lan":      421,
		"evil." + ts:   421,
		"evil.example": 421,
	} {
		if w := do(h, hostReq(http.MethodGet, "/", host, "")); w.Code != want {
			t.Errorf("Host %q: got %d want %d", host, w.Code, want)
		}
	}
	// login over the allowed tailnet Host (Origin == Host) works end to end
	r := hostReq(http.MethodPost, "/auth", ts+":8444", `{"code":"`+code+`"}`)
	if w := do(h, r); w.Code != http.StatusNoContent {
		t.Fatalf("auth via allowed host: %d", w.Code)
	}
}

func TestNewHostAllowBad(t *testing.T) {
	for _, c := range []struct {
		addr  string
		extra []string
	}{
		{"nope", nil},
		{"127.0.0.1:7414", []string{"http://x"}},
		{"127.0.0.1:7414", []string{" "}},
		{"127.0.0.1:7414", []string{"a b"}},
	} {
		if _, err := newHostAllow(c.addr, c.extra); err == nil {
			t.Errorf("newHostAllow(%q, %q): want error", c.addr, c.extra)
		}
	}
}

// Over a real listener the loopback port comes from the accepted conn, so
// a random test port is allowed and the default 7414 is not.
func TestHostRealListener(t *testing.T) {
	s, _, _ := testServer(t)
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	for host, want := range map[string]int{
		"127.0.0.1:" + port: 200,
		"localhost:" + port: 200,
		"127.0.0.1:7414":    421,
		"evil.example":      421,
	} {
		r, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
		r.Host = host
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("Host %q: got %d want %d", host, resp.StatusCode, want)
		}
	}
}
