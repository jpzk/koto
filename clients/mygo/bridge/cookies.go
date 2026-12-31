package main

// A browser can hold several koto_web cookies: a guest's page on this hostname
// can set one with a longer path or a wider domain, and browsers send the longer
// path first (RFC 6265, 5.4). /auth and /logout replace only the one with Path=/,
// so a foreign value in front would shut the browser out for good. koto-web
// therefore looks at each of them.

import (
	"net/http"
	"slices"
)

// maxCookies is how many koto_web cookies of a request count. A browser sends
// at most one for each path and domain that match.
const maxCookies = 64

// ownCookie hands h a request whose koto_web cookies are those of live logins,
// the one that the request proves (by its secret or ticket) first. This decides
// only which cookie is looked at: h asks for the proof as always.
func (s *server) ownCookie(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		all := r.CookiesNamed(cookieName)
		if len(all) < 2 || s.noAuth {
			h.ServeHTTP(w, r)
			return
		}
		all = all[:min(len(all), maxCookies)]
		secret, q := r.Header.Get(secretHeader), r.URL.Query()
		ticket, v := q.Get("ticket"), videoRef{q.Get("group"), q.Get("session"), q.Get("path")}
		var live []string
		for _, c := range all {
			if slices.Contains(live, c.Value) || !s.auth.known(c.Value) {
				continue
			}
			if secret != "" && s.auth.proves(cred{c.Value, secret}) ||
				ticket != "" && s.ticketOK(ticket, sessKey(c.Value), v) {
				live = slices.Insert(live, 0, c.Value)
			} else {
				live = append(live, c.Value)
			}
		}
		r2 := r.Clone(r.Context())
		r2.Header.Del("Cookie") // koto-web has no other cookie
		for _, v := range live {
			r2.AddCookie(&http.Cookie{Name: cookieName, Value: v})
		}
		h.ServeHTTP(w, r2)
	})
}

// cookiesOf is what /ws has before its first frame: the secret then says which
// of them it is.
func cookiesOf(r *http.Request) (v []string) {
	for _, c := range r.CookiesNamed(cookieName) {
		v = append(v, c.Value)
	}
	return v
}
