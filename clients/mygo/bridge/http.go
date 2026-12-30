package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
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
	// defaultSessionTTL is how long a login lasts without use (use.go).
	defaultSessionTTL = 7 * 24 * time.Hour
	// maxSessions caps live sessions; past it the longest unused is evicted.
	maxSessions = 32
	// pruneEvery is the period of the background expired-session sweep.
	pruneEvery = 10 * time.Minute
)

// authStore holds the one-time login code and the issued cookie sessions.
// The code is single use, expires after codeTTL and dies after maxCodeTries
// wrong ones; rotate() (SIGHUP) issues
// a fresh one. now is injectable for tests.
type authStore struct {
	mu       sync.Mutex
	now      func() time.Time
	code     string
	issued   time.Time
	wrong    int                          // wrong codes since rotate; maxCodeTries kills the code
	compare  func(x, y []byte) int        // constant time; a test counts the calls
	sessions map[string]session           // sessKey(cookie) -> its login (secret.go)
	path     string                       // -session-file: the sessions survive a restart (hashes only)
	ttl      time.Duration                // how long a session lasts without use; <= 0 means defaultSessionTTL
	maxLive  int                          // live-session cap; <= 0 means maxSessions
	live     map[string]map[*liveReq]bool // sessKey -> its open requests (live.go)
	waiting  map[string][]*waiter         // sessKey -> its sockets without a proof yet (secret.go)
}

func newAuthStore(now func() time.Time) *authStore {
	if now == nil {
		now = time.Now
	}
	return &authStore{now: now, compare: subtle.ConstantTimeCompare, sessions: map[string]session{}, waiting: map[string][]*waiter{}, live: map[string]map[*liveReq]bool{}, ttl: defaultSessionTTL, maxLive: maxSessions}
}

// sessionTTL returns the effective time without use.
func (a *authStore) sessionTTL() time.Duration {
	if a.ttl <= 0 {
		return defaultSessionTTL
	}
	return a.ttl
}

// pruneLocked drops expired sessions; caller holds mu.
func (a *authStore) pruneLocked() {
	for k := range a.sessions {
		if _, ok := a.liveLocked(k); ok && a.inUseLocked(k) {
			a.saveUseLocked(k)
		}
	}
}

// prune drops every expired session. Run periodically by pruneLoop.
func (a *authStore) prune() {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.sessions)
	a.pruneLocked()
	if len(a.sessions) != n {
		a.saveLocked()
	}
}

// pruneLoop sweeps expired sessions every interval until stop is closed.
func (a *authStore) pruneLoop(interval time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			a.prune()
		}
	}
}

// addLocked stores a new session, pruning expired ones and evicting the
// longest unused ones so the map never exceeds the cap. Caller holds mu.
func (a *authStore) addLocked(c cred) {
	a.pruneLocked()
	limit := a.maxLive
	if limit <= 0 {
		limit = maxSessions
	}
	for len(a.sessions) >= limit {
		a.evictOldestLocked()
	}
	a.sessions[sessKey(c.cookie)] = session{used: a.now(), secret: sessKey(c.secret)}
	a.saveLocked()
}

// revoke deletes the session of a cookie (logout; the caller has proved it).
// Reports whether it existed.
func (a *authStore) revoke(s string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.sessions[sessKey(s)]
	a.dropLocked(sessKey(s))
	a.saveLocked()
	return ok
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// rotate issues a new one-time code with a full set of tries, invalidating
// any previous one.
func (a *authStore) rotate() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.code = randHex(codeLen / 2)
	a.issued = a.now()
	a.wrong = 0
	return a.code
}

// redeem trades the code for a new login. The right code works once;
// maxCodeTries wrong ones kill it, counted under the lock that covers the
// compare, so parallel requests get no extra tries. Input that is no code at
// all is refused without a compare and does not count.
func (a *authStore) redeem(input string) (cred, bool) {
	code, ok := parseCode(input)
	if !ok {
		return cred{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.code == "" {
		return cred{}, false
	}
	if a.now().Sub(a.issued) > codeTTL {
		a.code = ""
		return cred{}, false
	}
	if a.compare([]byte(code), []byte(a.code)) != 1 {
		a.wrong++
		if a.wrong >= maxCodeTries {
			a.code = ""
			log.Printf("koto-web: pairing stopped after %d wrong codes; make a new code (koto web pair, or SIGHUP)", maxCodeTries)
		}
		return cred{}, false
	}
	a.code = ""
	c := cred{cookie: randHex(32), secret: randHex(32)}
	a.addLocked(c)
	return c, true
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
	files  fileReader   // the daemon ReadFile RPC; nil -> /file 501
	videos videoReader  // the daemon ReadFileChunk RPC; nil -> /video 501
	sender videoSender  // the daemon SendVideo RPC; nil -> /upload 501
	hosts  *hostAllow   // Host allowlist wrapping every route
	// noAuth (-no-auth) skips the login: every request counts as logged
	// in. Origin==Host still holds. Development only.
	noAuth bool

	vmu     sync.Mutex
	open    map[string]int // open /video answers per session (live.go)
	uploads map[string]int // running uploads per session (upload.go)

	voice  voiceEngine          // nil -> no voice messages (voice.go)
	voices map[string]*voiceUse // per session, under vmu

	tickets []byte // MAC key of the video tickets, new in every process (ticket.go)

	telemetry telemetrySink // the daemon ClientTelemetry RPC; nil: errors go to the log only
	telLimits telemetryLimits
}

func newServer(auth *authStore, staticDir string, ws http.Handler) *server {
	hosts, _ := newHostAllow(defaultAddr, nil) // defaultAddr is a valid host:port
	return &server{auth: auth, static: newStaticHandler(staticDir), ws: ws, hosts: hosts, open: map[string]int{}, uploads: map[string]int{}, voices: map[string]*voiceUse{}, tickets: newTicketKey()}
}

// requireAuth: cookie and secret mandatory (401), and Origin==Host with
// checkOrigin and on any non-GET/HEAD method (403).
func (s *server) requireAuth(checkOrigin bool, h http.Handler) http.Handler {
	return s.requireLogin(s.auth.valid, checkOrigin, h)
}

// requireLogin is requireAuth with the check of the login given: valid, or
// proves for what is no use of it.
func (s *server) requireLogin(check func(cred) bool, checkOrigin bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.noAuth && !check(credOf(r)) {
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
	login, ok := s.auth.redeem(body.Code)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.setCookie(w, login.cookie)
	// The one time the secret is told. Never to a caller that shows a cookie only.
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(authAnswer{Secret: login.secret})
}

// handleLogout: POST, same-origin, valid cookie and secret (enforced by requireAuth).
// Deletes the session server-side and expires the cookie.
func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c, err := r.Cookie(cookieName); err == nil {
		s.auth.revoke(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/auth", s.handleAuth)
	mux.Handle("/logout", s.requireAuth(true, http.HandlerFunc(s.handleLogout)))
	mux.Handle("/file", ownPage(true, s.requireAuth(false, s.whileSession(s.renew(cutAnswer(s.handleFile))))))
	mux.Handle("/voice", ownPage(false, s.requireAuth(false, s.whileSession(s.renew(cutAnswer(s.handleVoice))))))
	mux.Handle("/video", ownPage(true, s.byTicket(cutAnswer(s.handleVideo))))
	mux.Handle("/video/ticket", ownPage(false, s.requireAuth(true, s.renew(http.HandlerFunc(s.handleTicket)))))
	mux.Handle("/telemetry", ownPage(false, s.requireLogin(s.auth.proves, true, http.HandlerFunc(s.handleTelemetry))))
	mux.Handle("/upload", ownPage(false, s.requireAuth(true, s.whileSession(s.renew(cutAnswer(s.handleUpload))))))
	mux.Handle("/ws", ownPage(false, s.wsGate()))
	// Static UI is public (it must load to show the code prompt); no
	// secrets live there. Mutating methods are refused.
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// A page of another origin that opened this one gets no hold of it: it could
		// steer it to pairing links with wrong codes, and five of them end the real one.
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "microphone=(self)") // voice messages: this page, no frame in it
		s.static.ServeHTTP(w, r)
	}))
	return limitBody(s.hosts.wrap(s.ownCookie(mux)))
}

// evictOldestLocked drops the longest unused session, one with an open socket
// only when all have one; caller holds mu.
func (a *authStore) evictOldestLocked() {
	var oldest string
	var ot time.Time
	var open bool
	for k, s := range a.sessions {
		in := a.inUseLocked(k)
		if oldest == "" || open && !in || open == in && s.used.Before(ot) {
			oldest, ot, open = k, s.used, in
		}
	}
	a.dropLocked(oldest)
}
