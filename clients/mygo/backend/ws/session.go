package ws

import (
	"context"
	"encoding/json"
	"errors"

	"koto/clients/mygo/backend"
)

// evSessionAck answers a session_create, session_delete, session_clear
// or session_mode.
const evSessionAck = "session_ack"

type sessionAck struct {
	Op      string `json:"op"` // "create", "delete", "clear" or "mode"
	Group   string `json:"group"`
	Session string `json:"session"`
	OK      bool   `json:"ok"`
	Mode    string `json:"mode"`
	Notice  string `json:"notice"`
	Error   string `json:"error"`
	Cleared bool   `json:"cleared"` // with an error: the clear itself worked
	Busy    bool   `json:"busy"`    // with an error: force deletes it

	Provider string `json:"provider"` // config_ack of "models": whose
	raw      []byte // the whole frame
}

// sessionOp names one call on the socket; the ack repeats it.
type sessionOp struct{ op, group, session, provider string }

type sessionResult struct {
	ack sessionAck
	err error
}

var _ backend.SessionBackend = (*Client)(nil)

// ErrAckLost: the socket dropped before the bridge answered, so nobody
// knows here whether it happened. The next list shows it.
var ErrAckLost = errors.New("the connection dropped before the answer; the list shows what came of it")

var errClearLost = errors.New("the connection dropped before the answer; reload to see whether it was cleared")

// CreateSession implements backend.SessionBackend.
func (c *Client) CreateSession(ctx context.Context, group, session string) (backend.Created, error) {
	a, err := c.sessionCall(ctx, sessionOp{op: "create", group: group, session: session}, frame{T: "session_create"})
	return backend.Created{Mode: a.Mode, Notice: a.Notice}, err
}

// DeleteSession implements backend.SessionBackend.
func (c *Client) DeleteSession(ctx context.Context, group, session string, force bool) error {
	a, err := c.sessionCall(ctx, sessionOp{op: "delete", group: group, session: session}, frame{T: "session_delete", Force: force})
	if err != nil && a.Busy {
		return backend.ErrBusy{Why: err.Error()}
	}
	return err
}

// ClearSession implements backend.SessionBackend. The default session goes out
// by name: the bridge refuses an empty one.
func (c *Client) ClearSession(ctx context.Context, group, session string) error {
	if session == "" {
		session = "default"
	}
	a, err := c.sessionCall(ctx, sessionOp{op: "clear", group: group, session: session}, frame{T: "session_clear"})
	switch {
	case err != nil && a.Cleared:
		return backend.ErrNotListed{Why: err.Error()}
	case errors.Is(err, ErrAckLost): // the list looks the same either way
		return errClearLost
	}
	return err
}

var _ backend.ModeBackend = (*Client)(nil)

// SetSessionMode implements backend.ModeBackend.
func (c *Client) SetSessionMode(ctx context.Context, group, session, mode string) (backend.Created, error) {
	a, err := c.sessionCall(ctx, sessionOp{op: "mode", group: group, session: session}, frame{T: "session_mode", Mode: mode})
	return backend.Created{Mode: a.Mode, Notice: a.Notice}, err
}

// sessionCall sends f for op and waits for the ack that names op.
func (c *Client) sessionCall(ctx context.Context, op sessionOp, f frame) (sessionAck, error) {
	f.Group, f.Session, f.Provider = op.group, op.session, op.provider
	w := make(chan sessionResult, 1)
	c.mu.Lock()
	if c.conn == nil {
		c.mu.Unlock()
		return sessionAck{}, ErrOffline
	}
	if c.sessOps[op] != nil {
		c.mu.Unlock()
		return sessionAck{}, errors.New("already under way")
	}
	if c.sessOps == nil {
		c.sessOps = map[sessionOp]chan sessionResult{}
	}
	c.sessOps[op] = w
	conn := c.conn
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.sessOps[op] == w {
			delete(c.sessOps, op)
		}
		c.mu.Unlock()
	}()
	if err := c.writeOn(conn, f); err != nil {
		return sessionAck{}, err
	}
	select {
	case r := <-w:
		return r.ack, r.err
	case <-ctx.Done():
		return sessionAck{}, ctx.Err()
	case <-c.ctx.Done():
		return sessionAck{}, ErrClosed
	}
}

// sessionAcked hands an ack to its caller; one nobody waits for is dropped.
func (c *Client) sessionAcked(raw []byte) {
	var a sessionAck
	if json.Unmarshal(raw, &a) != nil {
		return
	}
	a.raw = raw
	r := sessionResult{ack: a}
	if !a.OK {
		if r.err = errors.New(a.Error); a.Error == "" {
			r.err = errors.New("the bridge refused it")
		}
	}
	op := sessionOp{a.Op, a.Group, a.Session, a.Provider}
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.sessOps[op]; w != nil {
		delete(c.sessOps, op)
		w <- r // buffered 1, each waiter served once
	}
}

// dropSessionOps ends the calls whose socket is gone. Caller holds mu.
func (c *Client) dropSessionOps() {
	for op, w := range c.sessOps {
		w <- sessionResult{err: ErrAckLost}
		delete(c.sessOps, op)
	}
}
