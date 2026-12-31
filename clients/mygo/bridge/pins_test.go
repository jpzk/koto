package main

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

// pinFake is a daemon with pins, or with err one that has none.
type pinFake struct {
	*sessFake
	pins []*pb.PinReq
	err  error
}

func (f *pinFake) Pin(_ context.Context, r *pb.PinReq, _ ...grpc.CallOption) (*pb.BaseResp, error) {
	f.pins = append(f.pins, r)
	return &pb.BaseResp{Ok: f.err == nil}, f.err
}

func TestPinFrames(t *testing.T) {
	for _, c := range []struct {
		frame, session, refused string
		on                      bool
	}{
		{`{"t":"pin_group","group":"demo","on":true}`, "", "", true},
		{`{"t":"pin_group","group":"demo"}`, "", "", false},
		{`{"t":"pin_session","group":"demo","session":"side","on":true}`, "side", "", true},
		{`{"t":"pin_session","group":"demo","session":"default","on":true}`, "-", "", true},
		{`{"t":"pin_session","group":"demo","on":true}`, "-", "", true},
		{`{"t":"pin_group","group":"demo","session":"side","on":true}`, "", "takes no session", false},
		{`{"t":"pin_group","group":"../x","on":true}`, "", "invalid group", false},
		{`{"t":"pin_session","group":"demo","session":"goal-x","on":true}`, "", "cannot be pinned", false},
		{`{"t":"pin_session","group":"demo","session":"a b","on":true}`, "", "cannot be pinned", false},
	} {
		f := &pinFake{sessFake: idleFake()}
		co, frames := sessConn(f)
		co.handle([]byte(c.frame))
		ack := ackOf(t, frames)
		if c.refused != "" {
			if e, _ := ack["error"].(string); ack["ok"] != false || !strings.Contains(e, c.refused) || len(f.pins) != 0 {
				t.Errorf("%s: ack %v, calls %v", c.frame, ack, f.pins)
			}
			continue
		}
		if ack["ok"] != true || len(f.pins) != 1 || f.pins[0].Group != "demo" || f.pins[0].Session != c.session || f.pins[0].On != c.on {
			t.Errorf("%s: ack %v, calls %v", c.frame, ack, f.pins)
		}
		if got := frames(); got[0]["t"] != "groups" {
			t.Errorf("%s: the list does not come before the ack: %v", c.frame, got)
		}
	}
}

// A daemon without rpc Pin: the list offers none, and a call says why.
func TestPinOldDaemon(t *testing.T) {
	for _, g := range buildGroups(idleFake().groups, nil) {
		if g.CanPin || g.Pin != 0 {
			t.Errorf("%s offers pins", g.Name)
		}
	}
	f := &pinFake{sessFake: idleFake(), err: status.Error(codes.Unimplemented, "unknown method Pin")}
	for _, api := range []daemonAPI{f, f.sessFake} {
		co, frames := sessConn(api)
		co.handle([]byte(`{"t":"pin_group","group":"demo","on":true}`))
		if e, _ := ackOf(t, frames)["error"].(string); !strings.Contains(e, "daemon") {
			t.Errorf("error %q", e)
		}
	}
}

func TestBuildGroupsPins(t *testing.T) {
	g := buildGroups(map[string]*pb.GroupInfo{"g": {Sessions: []string{"side"}, CanPin: true, Pin: 3,
		SessionPins: map[string]int64{"": 1, "side": 2, "ghost": 4}}}, nil)[0]
	if !g.CanPin || g.Pin != 3 || len(g.Sessions) != 2 || g.Sessions[0].Pin != 1 || g.Sessions[1].Pin != 2 {
		t.Fatalf("%+v", g)
	}
}
