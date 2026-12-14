package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ErrBadCode is returned by Login when the bridge rejects the code.
var ErrBadCode = errors.New("code rejected (wrong, used or expired); restart koto-web or send it SIGHUP for a new one")

// LoggedIn reports whether the browser holds a valid koto_web cookie. The
// cookie is HttpOnly, so it probes an authenticated endpoint: 401 means
// no session, anything else (404 while /file has no backend) means one.
func LoggedIn(ctx context.Context, hc *http.Client, base string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/file", nil)
	if err != nil {
		return false, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	return resp.StatusCode != http.StatusUnauthorized, nil
}

// Login posts the one-time code to /auth; the bridge answers 204 and sets
// the session cookie.
func Login(ctx context.Context, hc *http.Client, base, code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return errors.New("enter the code koto-web printed")
	}
	body, _ := json.Marshal(map[string]string{"code": code})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/auth", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrBadCode
	case resp.StatusCode == http.StatusForbidden:
		return errors.New("login: cross-origin request refused (open the page via the bridge address)")
	case resp.StatusCode == http.StatusTooManyRequests:
		return errors.New("too many attempts, wait a minute")
	}
	return fmt.Errorf("login: bridge answered %s", resp.Status)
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
func Logout(ctx context.Context, hc *http.Client, base string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/logout", nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK, http.StatusUnauthorized:
		return nil
	case http.StatusForbidden:
		return errors.New("logout: cross-origin request refused")
	}
	return fmt.Errorf("logout: bridge answered %s", resp.Status)
}
