package ws

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// The bridge wants two halves of a login: the HttpOnly koto_web cookie, which
// the browser sends by itself, and a secret from the answer to /auth, which
// the page keeps. Browsers send a cookie to every port of a hostname, but give
// localStorage to one origin only, so a server on another port gets one half.
// The secret goes out in a header (Request.Secret) and in the first frame of a
// socket (Site.Dial). It must never be in a URL, an error or a log line.

// Cell is one stored value that all tabs of this origin share: localStorage in
// the browser. Every call may fail, where the browser blocks storage.
type Cell interface {
	Get() (string, error) // "" when there is none
	Set(string) error
	Remove() error
}

// Secrets keeps the login secret in a Cell, or in memory where that fails: the
// login then lasts as long as the page.
type Secrets struct {
	cell Cell
	mu   sync.Mutex
	mem  string // what the cell did not take
}

// NewSecrets returns Secrets over c; nil means memory only.
func NewSecrets(c Cell) *Secrets { return &Secrets{cell: c} }

// Load returns the secret, "" when there is none. Other tabs change it, so ask
// each time.
func (s *Secrets) Load() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mem != "" {
		return s.mem
	}
	return s.stored()
}

func (s *Secrets) stored() string {
	if s.cell == nil {
		return ""
	}
	v, err := s.cell.Get()
	if err != nil {
		return ""
	}
	return v
}

// Save keeps the secret of a new login.
func (s *Secrets) Save(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mem = ""
	if s.cell == nil || s.cell.Set(v) != nil || s.stored() != v {
		s.mem = v
	}
}

// Drop forgets v. A secret that another tab has stored since stays.
func (s *Secrets) Drop(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mem == v {
		s.mem = ""
	}
	if v != "" && s.stored() == v {
		_ = s.cell.Remove()
	}
}

// readyWait is how long the bridge may take to accept a socket's secret.
const readyWait = 10 * time.Second

// ErrLoggedOut is what a Dialer of Site.Dial returns when the bridge does not
// know this login any more. The Client stops: dialling again cannot help.
var ErrLoggedOut = errors.New("logged out, log in again")

// Dial makes d's sockets prove the secret before anyone uses them. A browser
// does not say why a socket failed, so after a failure it asks LoggedIn. Only a
// real no is a logout; while koto-web restarts, say, the Client dials on.
func (s Site) Dial(d Dialer) Dialer {
	return func(ctx context.Context) (Conn, error) {
		conn, err := d(ctx)
		if err == nil {
			if err = prove(ctx, conn, s.Secrets.Load()); err == nil {
				return conn, nil
			}
			_ = conn.Close()
		}
		if in, probe := s.LoggedIn(ctx); probe == nil && !in {
			return nil, ErrLoggedOut
		}
		return nil, err
	}
}

// prove sends the secret and waits for the bridge's "ready".
func prove(ctx context.Context, conn Conn, secret string) error {
	ctx, cancel := context.WithTimeout(ctx, readyWait)
	defer cancel()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	b, _ := json.Marshal(map[string]string{"t": "auth", "secret": secret})
	if err := conn.Write(b); err != nil {
		return err
	}
	raw, err := conn.Read()
	if err != nil {
		return err
	}
	var f struct {
		T string `json:"t"`
	}
	if json.Unmarshal(raw, &f) != nil || f.T != "ready" {
		return errors.New("ws: the bridge did not accept the socket")
	}
	return ctx.Err()
}
