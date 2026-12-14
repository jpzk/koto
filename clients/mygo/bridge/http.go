package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	cookieName  = "koto_web"
	codeTTL     = 10 * time.Minute
	maxAuthBody = 4 << 10
)

// authStore holds the one-time login code and the issued cookie sessions.
// The code is single use and expires after codeTTL; rotate() (SIGHUP) issues
// a fresh one. now is injectable for tests.
type authStore struct {
	mu       sync.Mutex
	now      func() time.Time
	code     string
	issued   time.Time
	sessions map[string]struct{}
}

func newAuthStore(now func() time.Time) *authStore {
	if now == nil {
		now = time.Now
	}
	return &authStore{now: now, sessions: map[string]struct{}{}}
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// rotate issues a new one-time code, invalidating any previous one.
func (a *authStore) rotate() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.code = randHex(32)
	a.issued = a.now()
	return a.code
}

// redeem consumes the code. On success it returns a new session value.
// A wrong guess does not burn the code; a correct one does (single use).
func (a *authStore) redeem(code string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.code == "" || code == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(a.code)) != 1 {
		return "", false
	}
	if a.now().Sub(a.issued) > codeTTL {
		a.code = ""
		return "", false
	}
	a.code = ""
	s := randHex(32)
	a.sessions[s] = struct{}{}
	return s, true
}

func (a *authStore) valid(s string) bool {
	if s == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.sessions[s]
	return ok
}

// sameOrigin reports whether the Origin header is present and its host:port
// equals the request Host. tailscale serve preserves the client Host, so
// this holds behind it too.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

type server struct {
	auth   *authStore
	static http.Handler
	ws     http.Handler // set by the WS layer; nil -> 503
}

func newServer(auth *authStore, staticDir string, ws http.Handler) *server {
	return &server{auth: auth, static: http.FileServer(http.Dir(staticDir)), ws: ws}
}

func (s *server) hasSession(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	return err == nil && s.auth.valid(c.Value)
}

// requireAuth: cookie mandatory (401), and Origin==Host on /ws and on any
// non-GET/HEAD method (403).
func (s *server) requireAuth(checkOrigin bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hasSession(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if (checkOrigin || (r.Method != http.MethodGet && r.Method != http.MethodHead)) && !sameOrigin(r) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *server) handleAuth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxAuthBody)).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	sess, ok := s.auth.redeem(strings.TrimSpace(body.Code))
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: sess, Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

// handleFile: TODO(mygo-readfile) serve guest /workspace files via the daemon
// ReadFile RPC once it exists (image/png|jpeg|gif|webp, text/plain|markdown,
// <=10 MiB). Until then every authenticated request gets 404.
func (s *server) handleFile(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "not found: /file needs the daemon ReadFile RPC (goal mygo-readfile)", http.StatusNotFound)
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/auth", s.handleAuth)
	mux.Handle("/file", s.requireAuth(false, http.HandlerFunc(s.handleFile)))
	mux.Handle("/ws", s.requireAuth(true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.ws == nil {
			http.Error(w, "ws not available", http.StatusServiceUnavailable)
			return
		}
		s.ws.ServeHTTP(w, r)
	})))
	// Static UI is public (it must load to show the code prompt); no
	// secrets live there. Mutating methods are refused.
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		s.static.ServeHTTP(w, r)
	}))
	return mux
}
