package main

// The second half of a login. Browsers send a cookie to every port of a
// hostname, so a guest's server on koto-web's hostname receives koto_web.
// /auth therefore also answers with a secret, which the page keeps in
// localStorage: that belongs to one origin, port included. Every way in needs
// the cookie AND the secret of the same session:
//
//	/file, /logout, /upload,
//	/video/ticket, /voice          the header X-Koto-Secret
//	/ws                            the first frame, {"t":"auth","secret":"..."}
//	/video                         a ticket (ticket.go): <video> sends no headers
//
// The secret is never in a URL or a log line, and the store has its hash only.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"golang.org/x/net/websocket"
)

const (
	secretHeader = "X-Koto-Secret"
	// maxAuthFrame bounds the first frame of a socket.
	maxAuthFrame = 1 << 10
	// maxWaiting caps the sockets of one session that have not proved the
	// secret. One more closes the oldest: the app proves itself at once, so
	// whoever holds only the cookie cannot keep it out by holding sockets.
	maxWaiting = 8
)

// authWait is how long a socket may take for its first frame. Tests shorten it.
var authWait = 5 * time.Second

// cred is what a caller shows: both values of one login, in clear.
type cred struct{ cookie, secret string }

// session is what the store keeps of a login; its key is the cookie's hash.
type session struct {
	used   time.Time // the last proof of both halves (use.go)
	saved  time.Time // the last use as the session file has it
	secret string    // sessKey of the secret
}

// authAnswer is the body of a successful POST /auth.
type authAnswer struct {
	Secret string `json:"secret"`
}

// credOf reads the login of a request; missing parts are "", which is no login.
func credOf(r *http.Request) (c cred) {
	if k, err := r.Cookie(cookieName); err == nil {
		c.cookie = k.Value
	}
	c.secret = r.Header.Get(secretHeader)
	return c
}

// provesLocked returns the store key of c's session if it is live and the
// secret is its own. Caller holds mu.
func (a *authStore) provesLocked(c cred) (key string, ok bool) {
	k := sessKey(c.cookie)
	s, found := a.liveLocked(k)
	if !found || subtle.ConstantTimeCompare([]byte(sessKey(c.secret)), []byte(s.secret)) != 1 {
		return "", false
	}
	return k, true
}

// provedLocked is provesLocked, and a use of the session. Caller holds mu.
func (a *authStore) provedLocked(c cred) (key string, ok bool) {
	if key, ok = a.provesLocked(c); ok {
		a.useLocked(key)
	}
	return key, ok
}

// proves is valid without being a use of the login: for a request that comes by
// itself, and to see which of several cookies is meant (cookies.go).
func (a *authStore) proves(c cred) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.provesLocked(c)
	return ok
}

// valid reports whether c is a live login: cookie and secret of one session.
func (a *authStore) valid(c cred) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.provedLocked(c)
	return ok
}

// known reports whether a cookie names a live session. That opens nothing: it
// only decides who may try to prove the secret.
func (a *authStore) known(cookie string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.liveLocked(sessKey(cookie))
	return ok
}

// attach ties a request, or a socket, to the session c proves (attachLocked).
func (a *authStore) attach(parent context.Context, c cred, socket bool) (ctx context.Context, leave func(), ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k, ok := a.provedLocked(c)
	if !ok {
		return nil, nil, false
	}
	return a.attachLocked(parent, k, socket)
}

// waiter is a socket that has not proved the secret yet.
type waiter struct{ cut func() }

// wait counts a socket until done is called, and cuts the oldest over the cap.
// After done returns, cut is not called any more.
func (a *authStore) wait(cookie string, cut func()) (done func()) {
	k, w := sessKey(cookie), &waiter{cut}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.waiting[k] = append(a.waiting[k], w)
	if q := a.waiting[k]; len(q) > maxWaiting {
		q[0].cut()
		a.waiting[k] = slices.Clone(q[1:])
	}
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := slices.DeleteFunc(a.waiting[k], func(x *waiter) bool { return x == w })
		if a.waiting[k] = q; len(q) == 0 {
			delete(a.waiting, k)
		}
	}
}

type gateKey struct{}

// gate opens a socket to its session. The WS layer gets it with the request.
type gate func(ws *websocket.Conn) (ctx context.Context, leave func(), ok bool)

// passGate runs the gate of a socket. A socket without one is refused.
func passGate(ws *websocket.Conn) (ctx context.Context, leave func(), ok bool) {
	g, _ := ws.Request().Context().Value(gateKey{}).(gate)
	if g == nil {
		return nil, nil, false
	}
	return g(ws)
}

// wsGate serves /ws: a live cookie (401) and Origin==Host (403) for the
// upgrade, then the secret as the first frame. A browser can send no header
// with a WebSocket, and the URL is no place for a secret.
func (s *server) wsGate() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookies := cookiesOf(r)
		if !s.noAuth && !slices.ContainsFunc(cookies, s.auth.known) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !sameOrigin(r) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		if s.ws == nil {
			http.Error(w, "ws not available", http.StatusServiceUnavailable)
			return
		}
		g := gate(func(ws *websocket.Conn) (context.Context, func(), bool) { return s.auth.prove(ws, cookies) })
		if s.noAuth {
			g = func(ws *websocket.Conn) (context.Context, func(), bool) {
				return ws.Request().Context(), func() {}, true
			}
		}
		s.ws.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), gateKey{}, g)))
	})
}

// prove waits for the socket's first frame and answers "ready" if it carries
// the secret of the session of one of the cookies. Otherwise the socket hears
// nothing.
func (a *authStore) prove(ws *websocket.Conn, cookies []string) (ctx context.Context, leave func(), ok bool) {
	ws.MaxPayloadBytes = maxAuthFrame
	_ = ws.SetDeadline(time.Now().Add(authWait))
	done := a.wait(cookies[0], func() { _ = ws.SetDeadline(time.Now()) })
	var raw []byte
	err := websocket.Message.Receive(ws, &raw)
	done()
	var f struct {
		T      string `json:"t"`
		Secret string `json:"secret"`
	}
	if err != nil || json.Unmarshal(raw, &f) != nil || f.T != "auth" {
		return nil, nil, false
	}
	i := slices.IndexFunc(cookies, func(c string) bool { return a.proves(cred{c, f.Secret}) })
	if i < 0 {
		return nil, nil, false
	}
	if ctx, leave, ok = a.attach(ws.Request().Context(), cred{cookies[i], f.Secret}, true); !ok {
		return nil, nil, false
	}
	_ = ws.SetDeadline(time.Now().Add(writeTimeout))
	if websocket.JSON.Send(ws, readyFrame{T: "ready"}) != nil {
		leave()
		return nil, nil, false
	}
	_ = ws.SetDeadline(time.Time{})
	return ctx, leave, true
}
