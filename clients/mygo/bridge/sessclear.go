package main

// "session_clear": forget one session's conversation and transcript and keep
// the session, empty, with its name and mode. The default session is named
// "default" in the frame; a frame without a session is refused (see the
// DANGER in sessverbs.go). Unlike a delete it is offered for the default
// session and for main.
//
// The daemon keeps the session on its list when asked to (GroupReq
// keep_listed). One from before that field drops a named session, which is
// then made again with SessionCreate.

import (
	"context"
	"errors"
	"slices"
	"time"

	"koto-protocol/pb"
)

// clearedFrame tells the other clients that a session was cleared: the
// messages on their screens are gone too.
type clearedFrame struct {
	T       string `json:"t"` // "cleared"
	Group   string `json:"group"`
	Session string `json:"session"`
}

// relistTries is how often a cleared session is put back on the list of a
// daemon that dropped it, relistPause the time between.
const relistTries = 3

var relistPause = time.Second

// sessionClear clears one session. The daemon may boot the VM for it, so it
// runs beside the socket's reader.
func (c *conn) sessionClear(group, session string) {
	cleared, err := c.emptySession(group, session)
	ack := sessionAck{T: "session_ack", Op: "clear", Group: group, Session: session, OK: err == nil}
	if err != nil {
		ack.Error, ack.Cleared = err.Error(), cleared
	}
	if cleared {
		c.h.recent.forget(group, session)
	}
	_ = c.send(ack)
	if !cleared {
		return
	}
	c.list()
	c.h.conns.Range(func(k, _ any) bool {
		if o := k.(*conn); o != c {
			go func() {
				_ = o.send(clearedFrame{T: "cleared", Group: group, Session: normSession(session)})
				o.list()
			}()
		}
		return true
	})
}

// emptySession clears the session and sees to it that a named one is still
// listed. cleared with an error: the second part failed.
func (c *conn) emptySession(group, session string) (cleared bool, err error) {
	def := session == "default"
	if session == "" {
		return false, errors.New("no session named")
	}
	if !nameRE.MatchString(group) {
		return false, errors.New("invalid group name")
	}
	if !def {
		if err := checkSessionName(group, session); err != nil {
			return false, err
		}
	}
	sa, ok := c.h.api.(sessionAPI)
	if !ok {
		return false, errors.New("not supported by this daemon")
	}
	// Not the socket's life: a phone that goes to sleep in between must not
	// leave the session off the list.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), clearTimeout)
	defer cancel()
	if _, busy := c.h.deleting.LoadOrStore(group, true); busy {
		return false, errors.New("another session of " + group + " is being deleted or cleared")
	}
	defer c.h.deleting.Delete(group)
	gi, err := c.checkIdle(ctx, group, normSession(session), true)
	if err != nil {
		return false, err
	}
	if err := callClear(ctx, sa, group, session, true); err != nil {
		return false, err
	}
	if def {
		return true, nil // it is always there
	}
	for i := range relistTries {
		if i > 0 {
			time.Sleep(relistPause)
		}
		if err = c.relist(sa, group, session, gi.GetSessionModes()[session]); err == nil {
			return true, nil
		}
	}
	return true, err
}

// relist puts a cleared session back on the daemon's list if it is not there.
// Its own time: the clear may have used up most of the other.
func (c *conn) relist(sa sessionAPI, group, session, mode string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), rpcTimeout)
	defer cancel()
	if gi, err := c.groupInfo(ctx, group); err == nil && slices.Contains(gi.GetSessions(), session) {
		return nil
	}
	r, err := sa.SessionCreate(ctx, &pb.GroupReq{Group: group, Session: session, Mode: mode})
	return callErr("session_create", r, err)
}
