package ws

import (
	"context"
	"encoding/json"
	"errors"

	"koto/clients/mygo/backend"
)

// evSessionAck answers a session_create or session_delete.
const evSessionAck = "session_ack"

type sessionAck struct {
	Op      string `json:"op"` // "create" or "delete"
	Group   string `json:"group"`
	Session string `json:"session"`
	OK      bool   `json:"ok"`
	Mode    string `json:"mode"`
	Notice  string `json:"notice"`
	Error   string `json:"error"`
}

// sessionOp names one call on the socket; the ack repeats it.
type sessionOp struct{ op, group, session string }

type sessionResult struct {
	ack sessionAck
	err error
}

var _ backend.SessionBackend = (*Client)(nil)

// ErrAckLost: the socket dropped before the bridge answered, so nobody
// knows here whether it happened. The next list shows it.
var ErrAckLost = errors.New("the connection dropped before the answer; the list shows what came of it")

// CreateSession implements backend.SessionBackend.
func (c *Client) CreateSession(ctx context.Context, group, session string) (backend.Created, error) {
	a, err := c.sessionCall(ctx, sessionOp{"create", group, session})
	return backend.Created{Mode: a.Mode, Notice: a.Notice}, err
}

// DeleteSession implements backend.SessionBackend.
func (c *Client) DeleteSession(ctx context.Context, group, session string) error {
	_, err := c.sessionCall(ctx, sessionOp{"delete", group, session})
	return err
}

func (c *Client) sessionCall(ctx context.Context, op sessionOp) (sessionAck, error) {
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
	if err := c.writeOn(conn, frame{T: "session_" + op.op, Group: op.group, Session: op.session}); err != nil {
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
	r := sessionResult{ack: a}
	if !a.OK {
		if r.err = errors.New(a.Error); a.Error == "" {
			r.err = errors.New("the bridge refused it")
		}
	}
	op := sessionOp{a.Op, a.Group, a.Session}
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
