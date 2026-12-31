package main

// Pins: "pin_group" and "pin_session" keep a group or a session at the top of
// the lists or let it go ("on"), for every client. Each is answered with a
// "session_ack" of that op, after the groups frame that has the change.

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

type pinAPI interface {
	Pin(ctx context.Context, in *pb.PinReq, opts ...grpc.CallOption) (*pb.BaseResp, error)
}

func (c *conn) pin(f inFrame) {
	err := c.setPin(f)
	ack := sessionAck{T: "session_ack", Op: f.T, Group: f.Group, Session: f.Session, OK: err == nil}
	if err != nil {
		ack.Error = err.Error()
	} else {
		c.list()
	}
	_ = c.send(ack)
}

func (c *conn) setPin(f inFrame) error {
	req := &pb.PinReq{Group: f.Group, On: f.On}
	switch {
	case !nameRE.MatchString(f.Group):
		return errors.New("invalid group name")
	case f.T == "pin_group":
		if f.Session != "" { // a session's pin must not become its group's
			return errors.New("pin_group takes no session")
		}
	case f.Session == "": // the default one: to the daemon "" is the group
		req.Session = "-"
	case strings.HasPrefix(f.Session, goalPrefix) || !nameRE.MatchString(f.Session):
		return errors.New("this session cannot be pinned")
	default:
		req.Session = f.Session
	}
	pa, ok := c.h.api.(pinAPI)
	if !ok {
		return errors.New("not supported by this daemon")
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := pa.Pin(ctx, req)
	if status.Code(err) == codes.Unimplemented {
		return errors.New("this daemon is too old to keep pins")
	}
	return callErr("pin", r, err)
}
