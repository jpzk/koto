package main

// How long a login lasts: -session-ttl without use. A use is a request or a
// socket that proved the cookie AND the secret; a proved socket is one for as
// long as it is open. The cookie alone, a video ticket or a telemetry batch
// moves nothing.
// So a device in use stays logged in until logout or logout-all.

import (
	"net/http"
	"time"
)

// maxSaveEvery is how old the last use in the session file may be. A restart
// takes the file's word, so a login can end that much early after one.
const maxSaveEvery = time.Hour

// clockSkew is how far in the future a last use may be.
const clockSkew = time.Minute

// saveEvery is maxSaveEvery, or less where the sessions are short.
func (a *authStore) saveEvery() time.Duration { return min(maxSaveEvery, a.sessionTTL()/10) }

// expiredLocked reports whether a session last used at t is over. A time in the
// future is no session: it would last until the clock gets there, and then on.
func (a *authStore) expiredLocked(t time.Time) bool {
	now, ttl := a.now(), a.sessionTTL()
	return now.Sub(t) >= ttl || t.After(now.Add(clockSkew)) ||
		now.Round(0).Sub(t.Round(0)) >= ttl // by the wall clock: the other one stops while the host sleeps
}

// inUseLocked reports whether a proved socket of session k is open. The use goes
// on then: the last one is now, whatever session.used has. Caller holds mu.
func (a *authStore) inUseLocked(k string) bool {
	for q := range a.live[k] {
		if q.socket {
			return true
		}
	}
	return false
}

// liveLocked returns the session k if there is one, and drops an expired one.
// Every look at a session goes through here. Caller holds mu.
func (a *authStore) liveLocked(k string) (session, bool) {
	s, ok := a.sessions[k]
	if ok && !a.inUseLocked(k) && a.expiredLocked(s.used) {
		a.dropLocked(k)
		return session{}, false
	}
	return s, ok
}

// useLocked moves the last use of session k to now. Caller holds mu and has
// the proof.
func (a *authStore) useLocked(k string) {
	if s, ok := a.sessions[k]; ok {
		s.used = a.now()
		a.sessions[k] = s
		a.saveUseLocked(k)
	}
}

// saveUseLocked brings the file up to a use of k that is now, but only when it
// has an old one: not with every request. Caller holds mu.
func (a *authStore) saveUseLocked(k string) {
	// The file has wall clock times. A clock set back makes it one to correct.
	if d := a.now().Round(0).Sub(a.sessions[k].saved.Round(0)); d >= a.saveEvery() || d < 0 {
		_ = a.saveLocked()
	}
}

// watchLocked ends q, a request that is no use, when its session k expires.
// The expiry moves with every use, so it looks again each time. Caller holds mu.
func (a *authStore) watchLocked(k string, q *liveReq) {
	left := func(s session) time.Duration {
		if a.inUseLocked(k) { // the last use is now, not s.used: do not spin on that
			return a.sessionTTL()
		}
		return max(a.sessionTTL()-a.now().Sub(s.used), time.Millisecond)
	}
	q.expiry = time.AfterFunc(left(a.sessions[k]), func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.live[k][q] {
			return
		}
		if s, ok := a.liveLocked(k); ok {
			q.expiry.Reset(left(s))
		}
	})
}

// setCookie gives the browser its cookie for another -session-ttl.
func (s *server) setCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: value, Path: "/",
		MaxAge:   int(s.auth.sessionTTL() / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
}

// renew sends the cookie again, as the browser's copy has to last as long as
// the session. Only for a caller that proved both halves: behind requireAuth.
func (s *server) renew(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.noAuth {
			s.setCookie(w, credOf(r).cookie)
		}
		h.ServeHTTP(w, r)
	})
}
