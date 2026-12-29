package ws

import (
	"context"
	"encoding/json"
	"errors"

	"koto/clients/mygo/backend"
)

// inbox.go: answers to the inbox. Each inbox_act carries a req number and
// waits for the inbox_result with the same one. It is written once, to the
// socket that is open: when that socket drops the wait ends in ErrLost, and
// the answer is not written to the next one.

const evInboxResult = "inbox_result"

// ErrLost: the connection dropped between an answer and its result, so the
// daemon may or may not have it. The next inbox snapshot tells.
var ErrLost = errors.New("connection lost before the daemon confirmed; if this still waits, it was not answered")

// errUnconfirmed: the bridge never said how it went.
var errUnconfirmed = errors.New("the daemon did not confirm in time; if this still waits, it was not answered")

var _ backend.InboxBackend = (*Client)(nil)

// InboxAct implements backend.InboxBackend.
func (c *Client) InboxAct(ctx context.Context, a backend.InboxAct) error {
	return c.ask(ctx, frame{T: "inbox_act", Kind: a.Kind, ID: a.ID, IDs: a.IDs, Group: a.Group, Session: a.Session,
		Allow: a.Allow, Option: a.Option, Text: a.Text})
}

// ask writes f with a req number and waits for the answer that carries it.
func (c *Client) ask(ctx context.Context, f frame) error {
	if c.ctx.Err() != nil {
		return ErrClosed
	}
	w := make(chan error, 1)
	c.mu.Lock()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return ErrOffline
	}
	c.actSeq++
	req := c.actSeq
	if c.actWait == nil {
		c.actWait = map[int]chan error{}
	}
	c.actWait[req] = w
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.actWait, req)
		c.mu.Unlock()
	}()
	f.Req = req
	if err := c.writeOn(conn, f); err != nil {
		return err
	}
	select {
	case err := <-w:
		return err
	case <-ctx.Done():
		return errUnconfirmed
	case <-c.ctx.Done():
		return ErrClosed
	}
}

// inboxResult hands an inbox_result or a sent frame to the call that waits for it.
func (c *Client) inboxResult(raw []byte) {
	var r struct {
		Req      int    `json:"req"`
		OK       bool   `json:"ok"`
		Msg      string `json:"msg"`
		Decision string `json:"decision"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	var err error
	switch {
	case r.Decision != "":
		err = backend.AnsweredError{Decision: r.Decision}
	case !r.OK:
		err = errors.New(r.Msg)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.actWait[r.Req]; w != nil {
		delete(c.actWait, r.Req)
		w <- err // buffered 1, served once
	}
}

// dropActs ends every wait for a result: the socket is gone. Caller holds mu.
func (c *Client) dropActs() {
	for req, w := range c.actWait {
		delete(c.actWait, req)
		w <- ErrLost
	}
}
