package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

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
}

// do sends one request. The secret goes along with every one but /auth.
func (s Site) do(ctx context.Context, r Request, path, secret string) (*Response, error) {
	r.URL, r.Secret = s.url(path), secret
	return s.Fetch.Fetch(ctx, r)
}

func (s Site) url(path string) string { return strings.TrimRight(s.Base, "/") + path }

// LoggedIn reports whether the bridge takes this browser's cookie and secret.
// The cookie is HttpOnly, so it probes /file: 401 means no login, anything
// else (400 without a path) means one. A refused secret is dropped, unless
// another tab has logged in meanwhile; then the new one is tried.
func (s Site) LoggedIn(ctx context.Context) (bool, error) {
	for {
		secret := s.Secrets.Load()
		resp, err := s.do(ctx, Request{Method: "GET"}, "/file", secret)
		if err != nil {
			return false, err
		}
		resp.Body.Close()
		if resp.StatusCode != statusUnauthorized {
			return true, nil
		}
		s.Secrets.Drop(secret)
		if now := s.Secrets.Load(); now == "" || now == secret {
			return false, nil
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
