package main

// "session_mode": change one session's permission mode, answered with one
// "session_ack". The daemon's verb is Config with mode and session; the mode
// of a running turn changes with it: the daemon stops the work, denies the
// open approvals and begins the turn again (daemon/mode_live.go).
//
// The daemon does that also for a mode the group's harness does not have,
// which it then refuses, so a mode that is not offered never gets there.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"koto-protocol/pb"
)

// modeTimeout bounds a change: the daemon kills the running work in the guest
// and waits up to 10 s for its turn to end.
const modeTimeout = time.Minute

// modePending is the daemon's mode_apply when the old turn has not ended yet.
const modePending = "old turn still running"

const modePendingNotice = "the old turn has not stopped yet; it is begun again in the new mode once it has"

// sessionModes are the modes the provider's harness has.
func sessionModes(provider string) []string {
	if newSessionMode(provider) == "" {
		return []string{"yolo"}
	}
	return []string{"plan", "confirm", "yolo"}
}

// sessionMode changes the mode. named is the session as the frame has it: the
// ack repeats it. It runs beside the socket's reader.
func (c *conn) sessionMode(group, named, mode string) {
	got, notice, err := c.setMode(group, normSession(named), mode)
	ack := sessionAck{T: "session_ack", Op: "mode", Group: group, Session: named, OK: err == nil, Mode: got, Notice: notice}
	if err != nil {
		ack.Error = err.Error()
	}
	_ = c.send(ack)
	if err != nil {
		return
	}
	c.list()
	c.h.conns.Range(func(k, _ any) bool {
		if o := k.(*conn); o != c {
			go o.list()
		}
		return true
	})
}

// setMode asks the daemon for the mode and returns the one it says it has
// stored. session "" is the default one.
func (c *conn) setMode(group, session, mode string) (got, notice string, err error) {
	switch {
	case !nameRE.MatchString(group):
		return "", "", errors.New("invalid group name")
	case session != "":
		if err := checkSessionName(group, session); err != nil {
			return "", "", err
		}
	}
	if !slices.Contains(sessionModes(""), mode) {
		return "", "", errors.New("the mode is plan, confirm or yolo")
	}
	api, ok := c.h.api.(configAPI)
	if !ok {
		return "", "", errors.New("not supported by this daemon")
	}
	// Not the socket's life: a phone that goes to sleep must not cut it short.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), modeTimeout)
	defer cancel()
	key := group + "/" + session
	if _, busy := c.h.moding.LoadOrStore(key, true); busy {
		return "", "", errors.New("the mode of this session is being changed")
	}
	defer c.h.moding.Delete(key)
	gi, err := c.groupInfo(ctx, group)
	if err != nil {
		return "", "", err
	}
	if session != "" && !slices.Contains(gi.GetSessions(), session) {
		return "", "", fmt.Errorf("%s has no session %s", group, session)
	}
	if has := sessionModes(gi.GetProvider()); !slices.Contains(has, mode) {
		return "", "", fmt.Errorf("%s runs on %s, which has only %s", group, gi.GetProvider(), strings.Join(has, ", "))
	}
	r, err := api.Config(ctx, &pb.ConfigReq{Group: group, Session: session, Mode: &mode})
	if err := callErr("config", r, err); err != nil {
		return "", "", err
	}
	cfg := r.GetConfig().AsMap()
	if got, _ = cfg["mode"].(string); got != mode {
		return "", "", errors.New("the daemon did not take the mode")
	}
	if cfg["mode_apply"] == modePending {
		notice = modePendingNotice
	}
	return got, notice, nil
}
