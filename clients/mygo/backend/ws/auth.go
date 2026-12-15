package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrBadCode is returned by Login when the bridge rejects the code.
var ErrBadCode = errors.New("code rejected (wrong, used or expired); restart koto-web or send it SIGHUP for a new one")

// LoggedIn reports whether the browser holds a valid koto_web cookie. The
// cookie is HttpOnly, so it probes an authenticated endpoint: 401 means
// no session, anything else (404 while /file has no backend) means one.
func LoggedIn(ctx context.Context, f Fetcher, base string) (bool, error) {
	resp, err := f.Fetch(ctx, Request{Method: "GET", URL: strings.TrimRight(base, "/") + "/file"})
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	return resp.StatusCode != statusUnauthorized, nil
}

// Login posts the one-time code to /auth; the bridge answers 204 and sets
// the session cookie.
func Login(ctx context.Context, f Fetcher, base, code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return errors.New("enter the code koto-web printed")
	}
	body, _ := json.Marshal(map[string]string{"code": code})
	resp, err := f.Fetch(ctx, Request{Method: "POST", URL: strings.TrimRight(base, "/") + "/auth",
		ContentType: "application/json", Body: body})
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == statusNoContent || resp.StatusCode == statusOK:
		return nil
	case resp.StatusCode == statusUnauthorized:
		return ErrBadCode
	case resp.StatusCode == statusForbidden:
		return errors.New("login: cross-origin request refused (open the page via the bridge address)")
	case resp.StatusCode == statusTooManyRequests:
		return errors.New("too many attempts, wait a minute")
	}
	return fmt.Errorf("login: bridge answered %s", status(resp.StatusCode))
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

// Logout posts to /logout; the bridge deletes the session and expires the
// cookie (204). 401 means the session was already gone, which is fine.
func Logout(ctx context.Context, f Fetcher, base string) error {
	resp, err := f.Fetch(ctx, Request{Method: "POST", URL: strings.TrimRight(base, "/") + "/logout"})
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case statusNoContent, statusOK, statusUnauthorized:
		return nil
	case statusForbidden:
		return errors.New("logout: cross-origin request refused")
	}
	return fmt.Errorf("logout: bridge answered %s", status(resp.StatusCode))
}
