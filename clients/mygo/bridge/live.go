package main

// What a login session holds open. Ending the session (logout, expiry,
// eviction, logout-all) ends these requests too: the login is checked when a
// request starts, and a WebSocket or a video lasts far longer than that check.

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxSessionVideos caps the /video answers one session has open. The app plays
// one at a time; a seek overlaps the old request with the new for a moment.
const maxSessionVideos = 4

// liveReq is one open request of a session.
type liveReq struct {
	cancel context.CancelFunc
	socket bool        // proved, and a use for as long as it is open
	expiry *time.Timer // of the others: watchLocked
}

// attachLocked ties a request to the session k: the returned context ends with the
// session. A socket keeps the session alive; anything else ends at its expiry,
// which later uses move. ok is false when k is no live session.
// The caller checks the login and records the request under one lock, so no
// logout falls in between.
func (a *authStore) attachLocked(parent context.Context, k string, socket bool) (ctx context.Context, leave func(), ok bool) {
	if _, found := a.liveLocked(k); !found {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	q := &liveReq{cancel: cancel, socket: socket}
	if a.live[k] == nil {
		a.live[k] = map[*liveReq]bool{}
	}
	a.live[k][q] = true
	if !socket {
		a.watchLocked(k, q)
	}
	return ctx, func() {
		cancel()
		a.mu.Lock()
		defer a.mu.Unlock()
		if socket {
			a.useLocked(k) // up to now
		} else {
			q.expiry.Stop()
		}
		if delete(a.live[k], q); len(a.live[k]) == 0 {
			delete(a.live, k)
		}
	}, true
}

// dropLocked is the one way a session leaves the store: it also ends what the
// session holds open. Caller holds mu.
func (a *authStore) dropLocked(k string) {
	delete(a.sessions, k)
	for q := range a.live[k] {
		q.cancel()
	}
}

// revokeAll drops every session, and the pairing code: whoever has to log all
// browsers out cannot be sure who saw it. Returns how many sessions there were.
// An error means the session file still has them, and a restart would too.
func (a *authStore) revokeAll() (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.sessions)
	for k := range a.sessions {
		a.dropLocked(k)
	}
	a.code = ""
	return n, a.saveLocked()
}

// whileSession runs h with a context that ends with the login session. The
// request must carry the cookie and the secret.
func (s *server) whileSession(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.noAuth {
			h.ServeHTTP(w, r)
			return
		}
		ctx, leave, ok := s.auth.attach(r.Context(), credOf(r), false)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		defer leave()
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// cutAnswer ends the answer at once when the request's context ends, also when
// h waits in a write to a browser that takes nothing.
func cutAnswer(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		stop := context.AfterFunc(r.Context(), func() { _ = rc.SetWriteDeadline(time.Now()) })
		defer stop()
		h(w, r)
		if !stop() {
			panic(http.ErrAbortHandler) // the deadline is spent: this connection serves nothing more
		}
	})
}

// takeVideo counts one open /video of the request's session, false at the cap.
// With -no-auth all browsers share one count.
func (s *server) takeVideo(r *http.Request) (release func(), ok bool) {
	return s.take(s.open, maxSessionVideos, r)
}

// take counts one more request of r's session in open, false at the limit.
func (s *server) take(open map[string]int, limit int, r *http.Request) (release func(), ok bool) {
	k := ""
	if c, err := r.Cookie(cookieName); err == nil && !s.noAuth {
		k = sessKey(c.Value)
	}
	s.vmu.Lock()
	defer s.vmu.Unlock()
	if open[k] >= limit {
		return nil, false
	}
	open[k]++
	return func() {
		s.vmu.Lock()
		defer s.vmu.Unlock()
		if open[k]--; open[k] == 0 {
			delete(open, k)
		}
	}, true
}

// ownPage refuses a request that a page of another origin made. A guest port
// on this hostname is another origin but the same site, so SameSite=Strict
// lets the cookie through. Browsers send Sec-Fetch-Site and pages cannot set
// it; without it (old browser, no browser) the other checks decide. none is a
// link the operator typed or opened himself, which no WebSocket is.
func ownPage(allowNone bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Values("Sec-Fetch-Site"); len(v) > 0 {
			site := strings.Join(v, ",")
			if site != "same-origin" && !(allowNone && site == "none") {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// bodyTimeout is how long a client may take to send a request body. The one
// large body is a video, which has its own (upload.go), as has /voice.
var bodyTimeout = 10 * time.Second

// limitBody sets that deadline ahead of every handler: net/http also reads a
// body the handler left alone.
func limitBody(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyTimeout))
		}
		h.ServeHTTP(w, r)
	})
}

// logoutAll serves SIGUSR1. The line on stdout is what `koto web logout-all`
// waits for (daemon/web.go webMarkLogout), so it is printed on success only.
func logoutAll(a *authStore, print func(string)) {
	n, err := a.revokeAll()
	if err != nil {
		log.Printf("koto-web: %d sessions logged out, but the session file still has them: %v", n, err)
		return
	}
	print("koto-web sessions logged out: " + strconv.Itoa(n))
}
