package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"koto/clients/mygo/backend"
)

// ErrBadCode is returned by Login when the bridge rejects the code.
var ErrBadCode = backend.ErrBadCode

// maxAuthAnswer bounds the body of /auth.
const maxAuthAnswer = 4 << 10

// Site is the bridge as this page sees it: its address, how to ask it, and
// the secret half of the login (secret.go).
type Site struct {
	Fetch   Fetcher
	Base    string // http(s) origin
	Secrets *Secrets
	Uploads Uploader // nil: no videos can be sent
}

// do sends one request. The secret goes along with every one but /auth.
func (s Site) do(ctx context.Context, r Request, path, secret string) (*Response, error) {
	r.URL, r.Secret = s.url(path), secret
	return s.Fetch.Fetch(ctx, r)
}

func (s Site) url(path string) string { return strings.TrimRight(s.Base, "/") + path }

// probeWait is how long LoggedIn waits for an answer. Tests shorten it.
var probeWait = 10 * time.Second

// LoggedIn reports whether the bridge takes this browser's cookie and secret.
// The cookie is HttpOnly, so it probes /file without a path: the bridge says 400
// to a login, 401 to none. Anything else is an error, and says nothing about the
// login: no network, or a proxy whose koto-web is away (502). Only a 401 drops
// the secret, unless another tab has logged in meanwhile; then the new one is
// tried. A yes gives the cookie its full Max-Age again.
func (s Site) LoggedIn(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, probeWait)
	defer cancel()
	for {
		secret := s.Secrets.Load()
		resp, err := s.do(ctx, Request{Method: "GET"}, "/file", secret)
		if err != nil {
			return false, err
		}
		resp.Body.Close()
		switch resp.StatusCode {
		case statusBadRequest:
			return true, nil
		case statusUnauthorized:
		default:
			return false, errors.New("the server answered " + status(resp.StatusCode))
		}
		s.Secrets.Drop(secret)
		if now := s.Secrets.Load(); now == "" || now == secret {
			return false, nil
		}
	}
}

// How often Keep asks, and how often it looks whether it is time.
const (
	KeepEvery = 10 * time.Minute
	KeepLook  = time.Minute
)

// Keep asks LoggedIn every so often while the app runs, until ctx ends. The
// socket holds the login at the bridge, but only an answer to a request renews
// the cookie: without this a page open for a week has none at its next reload.
// It goes by the wall clock, as timers stop while a phone sleeps, and looks at
// once on wake.
func (s Site) Keep(ctx context.Context, every, look time.Duration, wake <-chan struct{}) {
	last := time.Now().Round(0) // the start has just asked
	t := time.NewTicker(look)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
		now := time.Now().Round(0)
		if d := now.Sub(last); d >= 0 && d < every {
			continue
		}
		if _, err := s.LoggedIn(ctx); err == nil {
			last = now
		}
	}
}

// Login posts the one-time code to /auth; the bridge sets the session cookie
// and answers with the secret.
func (s Site) Login(ctx context.Context, code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return errors.New("enter the code koto-web printed")
	}
	body, _ := json.Marshal(map[string]string{"code": code})
	resp, err := s.do(ctx, Request{Method: "POST", ContentType: "application/json", Body: body}, "/auth", "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case statusOK:
		var a struct {
			Secret string `json:"secret"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxAuthAnswer)).Decode(&a) != nil || a.Secret == "" {
			return errors.New("login: the bridge sent no secret")
		}
		s.Secrets.Save(a.Secret)
		return nil
	case statusUnauthorized:
		return ErrBadCode
	case statusForbidden:
		return errors.New("login: cross-origin request refused (open the page via the bridge address)")
	case statusTooManyRequests:
		return errors.New("too many attempts, wait a minute")
	}
	return fmt.Errorf("login: bridge answered %s", status(resp.StatusCode))
}

// Logout posts to /logout; the bridge deletes the session and expires the
// cookie (204). 401 means the session was already gone, which is fine. The
// other tabs share the login and find out when the bridge ends their sockets.
func (s Site) Logout(ctx context.Context) error {
	secret := s.Secrets.Load()
	resp, err := s.do(ctx, Request{Method: "POST"}, "/logout", secret)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case statusNoContent, statusOK, statusUnauthorized:
		s.Secrets.Drop(secret)
		return nil
	case statusForbidden:
		return errors.New("logout: cross-origin request refused")
	}
	return fmt.Errorf("logout: bridge answered %s", status(resp.StatusCode))
}

// WSURL turns an http(s) base into the /ws socket URL.
func WSURL(base string) string {
	base = strings.TrimRight(base, "/")
	switch {
	case strings.HasPrefix(base, "https://"):
		return "wss://" + strings.TrimPrefix(base, "https://") + "/ws"
	case strings.HasPrefix(base, "http://"):
		return "ws://" + strings.TrimPrefix(base, "http://") + "/ws"
	}
	return base + "/ws"
}
