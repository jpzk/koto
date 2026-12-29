package main

// Video tickets. A <video> element cannot send the login secret in a header,
// and the secret must not be in a URL. So the page, which can prove the secret,
// asks for a ticket: it opens one path of one group, in the session that asked,
// for a few minutes. It is a MAC with a key of this process, nothing is stored.
// The cookie is needed as well, and must be of the same session.
//
// A ticket is checked when a request starts; the answer may then run for as
// long as the session. After a long pause, or a koto-web restart, the player's
// next request is refused (401) and the page fetches a new ticket.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	ticketTTL     = 5 * time.Minute
	maxTicketBody = 16 << 10
)

// videoRef is the video a ticket is for: the parameters of GET /video.
type videoRef struct {
	Group   string `json:"group"`
	Session string `json:"session"`
	Path    string `json:"path"`
}

func newTicketKey() []byte {
	k := make([]byte, sha256.Size)
	if _, err := rand.Read(k); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return k
}

// ticket is "<unix expiry>.<mac>" for v in the login session key.
func (s *server) ticket(key string, v videoRef, expiry string) string {
	m := hmac.New(sha256.New, s.tickets)
	for _, f := range []string{expiry, key, v.Group, v.Session, v.Path} {
		fmt.Fprintf(m, "%d:%s,", len(f), f) // with lengths: no two lists look alike
	}
	return expiry + "." + hex.EncodeToString(m.Sum(nil))
}

// ticketOK reports whether t is an unexpired ticket for v in session key.
func (s *server) ticketOK(t, key string, v videoRef) bool {
	expiry, _, _ := strings.Cut(t, ".")
	if !hmac.Equal([]byte(t), []byte(s.ticket(key, v, expiry))) {
		return false
	}
	at, err := strconv.ParseInt(expiry, 10, 64)
	return err == nil && s.auth.now().Before(time.Unix(at, 0))
}

// handleTicket serves POST /video/ticket {"group","session","path"} to a caller
// that proved the secret (requireAuth): {"ticket":"..."}. No daemon call; the
// daemon decides about the file when the video is asked for.
func (s *server) handleTicket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var v videoRef
	if err := json.NewDecoder(io.LimitReader(r.Body, maxTicketBody)).Decode(&v); err != nil || v.Group == "" || v.Path == "" {
		http.Error(w, "group and path are required", http.StatusBadRequest)
		return
	}
	expiry := strconv.FormatInt(s.auth.now().Add(ticketTTL).Unix(), 10)
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(map[string]string{"ticket": s.ticket(sessKey(credOf(r).cookie), v, expiry)})
}

// byTicket runs h, a GET of a video, for a live cookie with a ticket of its
// session, with a context that ends with that session.
func (s *server) byTicket(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.noAuth {
			h.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		key := sessKey(credOf(r).cookie)
		if !s.ticketOK(q.Get("ticket"), key, videoRef{q.Get("group"), q.Get("session"), q.Get("path")}) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ctx, leave, ok := s.auth.attachKey(r.Context(), key)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		defer leave()
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// attachKey is attach for a caller whose ticket names the session. No use: the
// ticket was one when it was made.
func (a *authStore) attachKey(parent context.Context, key string) (ctx context.Context, leave func(), ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attachLocked(parent, key, false)
}
