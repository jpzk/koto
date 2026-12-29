//go:build !js

package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A native app has no browser that keeps the cookie, holds back requests to
// other origins and sends the Origin header. This file does that part, for one
// koto-web at a time, the one the app was paired with:
//
//   - The cookie and the secret go to the paired origin only. No redirect is
//     followed, not even to the same origin: the bridge sends none.
//   - https only, checked against the system's certificates. There is no way to
//     turn that off. http is for this device: the connection itself is refused
//     if the name leads elsewhere.
//   - Both halves are one record in the platform's protected store. Where that
//     fails they are in memory, until the app ends. Never in a file or a log.

const cookieName = "koto_web"

// dialWait and answerWait bound what a browser would time out by itself. Tests
// shorten dialWait.
var dialWait = 10 * time.Second

const answerWait = 60 * time.Second

var (
	errOrigin = errors.New("the address is not an https origin")
	errHTTP   = errors.New("the address must start with https://")
	errDevice = errors.New("http is only for this device, use https")
	errCookie = errors.New("login: the bridge sent no cookie")
)

// record is what the store has. After a logout only the address is left.
type record struct {
	Origin string `json:"origin,omitempty"`
	Cookie string `json:"cookie,omitempty"`
	Secret string `json:"secret,omitempty"`
}

// Vault is the login of a native app.
type Vault struct {
	cell Cell // the platform's protected store

	mu     sync.Mutex
	opened bool
	rec    record // what counts; the cell has a copy
	saved  bool   // the cell took the last write
}

// NewVault returns the login that cell has. It is read at the first use, which
// may block while the system asks the user something.
func NewVault(cell Cell) *Vault { return &Vault{cell: cell} }

func (v *Vault) openLocked() {
	if v.opened {
		return
	}
	v.opened = true
	raw, err := v.cell.Get()
	if err != nil {
		return // none, or locked: what that has may be good the next time
	}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &v.rec)
		if checkOrigin(v.rec.Origin) != nil {
			v.rec = record{}
		}
	}
	if v.saved = v.rec.Secret != ""; !v.saved {
		// The login screen comes next. Whether a login will be kept is only
		// certain after a write.
		v.writeLocked()
	}
}

func (v *Vault) writeLocked() {
	b, _ := json.Marshal(v.rec)
	err := v.cell.Set(string(b))
	if v.saved = err == nil; err != nil {
		_ = v.cell.Remove() // an older login must not come back
	}
}

// Paired returns the origin of the last login, "" for none, and whether its
// login is still there.
func (v *Vault) Paired() (origin string, login bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.openLocked()
	return v.rec.Origin, v.rec.Secret != ""
}

// Saved reports whether the login outlasts the app: false where there is no
// protected store.
func (v *Vault) Saved() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.openLocked()
	return v.saved
}

// Site returns the koto-web at origin and the dialer of its socket, both with
// this login if it belongs there. A login through the Site replaces the last.
func (v *Vault) Site(origin string) (Site, Dialer, error) {
	if err := checkOrigin(origin); err != nil {
		return Site{}, nil, err
	}
	d := &net.Dialer{Timeout: dialWait}
	if strings.HasPrefix(origin, "http://") {
		d.Control = onlyThisDevice
	}
	n := &native{v: v, origin: origin, dialer: d}
	n.hc = &http.Client{
		Transport: &http.Transport{
			DialContext: d.DialContext, TLSHandshakeTimeout: dialWait, ResponseHeaderTimeout: answerWait,
			IdleConnTimeout: 90 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	s := Site{Fetch: n, Base: origin, Secrets: NewSecrets(n)}
	return s, s.Dial(n.dial), nil
}

// checkOrigin takes scheme://host[:port] and nothing after it: https, or http
// with a name of this device.
func checkOrigin(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || s != u.Scheme+"://"+u.Host {
		return errOrigin
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if ip, err := netip.ParseAddr(u.Hostname()); u.Hostname() == "localhost" || err == nil && ip.IsLoopback() {
			return nil
		}
		return errHTTP
	}
	return errOrigin
}

// onlyThisDevice stops a connection to any address but loopback.
func onlyThisDevice(_, address string, _ syscall.RawConn) error {
	if a, err := netip.ParseAddrPort(address); err != nil || !a.Addr().Unmap().IsLoopback() {
		return errDevice
	}
	return nil
}

// native is one origin's side of a Vault: its Fetcher, its dialer and the Cell
// of its secret.
type native struct {
	v      *Vault
	origin string
	hc     *http.Client
	dialer *net.Dialer

	fresh string // the cookie of an /auth answer, until the secret comes too; under v.mu
}

var (
	_ Fetcher = (*native)(nil)
	_ Cell    = (*native)(nil)
)

// login returns the halves, "" unless they are this origin's.
func (n *native) login() (cookie, secret string) {
	n.v.mu.Lock()
	defer n.v.mu.Unlock()
	n.v.openLocked()
	if n.v.rec.Origin != n.origin {
		return "", ""
	}
	return n.v.rec.Cookie, n.v.rec.Secret
}

func (n *native) Get() (string, error) {
	_, secret := n.login()
	return secret, nil
}

// Set keeps the secret with the cookie that came with it.
func (n *native) Set(secret string) error {
	n.v.mu.Lock()
	defer n.v.mu.Unlock()
	if n.fresh == "" {
		return errCookie
	}
	n.v.opened = true
	n.v.rec = record{n.origin, n.fresh, secret}
	n.fresh = ""
	n.v.writeLocked()
	return nil
}

// Remove forgets both halves. The address stays for the next login.
func (n *native) Remove() error {
	n.v.mu.Lock()
	defer n.v.mu.Unlock()
	if n.v.rec.Origin == n.origin {
		n.v.rec = record{Origin: n.origin}
		n.v.writeLocked()
	}
	return nil
}

func (n *native) Fetch(ctx context.Context, r Request) (*Response, error) {
	path, ok := strings.CutPrefix(r.URL, n.origin)
	if !ok || !strings.HasPrefix(path, "/") {
		return nil, errOrigin
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, bytes.NewReader(r.Body))
	if err != nil {
		return nil, errOrigin
	}
	req.Header.Set("Origin", n.origin)
	for k, v := range map[string]string{"Content-Type": r.ContentType, secretHeader: r.Secret, "Range": r.Range} {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	if cookie, _ := n.login(); cookie != "" && path != "/auth" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	}
	resp, err := n.hc.Do(req)
	if err != nil {
		var ue *url.Error // its text has the whole URL, a video's ticket too
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("%s: %w", req.URL.Host, err)
	}
	if path == "/auth" && resp.StatusCode == statusOK {
		// Half a login is none: Secrets would keep the secret without a word.
		fresh := ""
		for _, c := range resp.Cookies() {
			if c.Name == cookieName {
				fresh = c.Value
			}
		}
		if fresh == "" {
			resp.Body.Close()
			return nil, errCookie
		}
		n.v.mu.Lock()
		n.fresh = fresh
		n.v.mu.Unlock()
	}
	return &Response{StatusCode: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"),
		ContentLength: resp.ContentLength, Body: resp.Body}, nil
}

// dial opens /ws. The secret follows as its first frame (Site.Dial).
// The limit is for the answer to the upgrade too; an open socket has none.
func (n *native) dial(ctx context.Context) (Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialWait)
	defer cancel()
	h := http.Header{}
	if cookie, _ := n.login(); cookie != "" {
		h.Set("Cookie", (&http.Cookie{Name: cookieName, Value: cookie}).String())
	}
	return dialNative(ctx, n.dialer, WSURL(n.origin), n.origin, h)
}
