package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	"koto-protocol/pb"
)

// modeFake is a daemon that stores modes as the real one does, and records
// every Config.
type modeFake struct {
	*sessFake
	sets   []*pb.ConfigReq
	refuse string         // its answer is not ok
	err    error          // the call fails
	answer map[string]any // instead of the truth
	hold   chan struct{}
}

func (f *modeFake) Config(ctx context.Context, r *pb.ConfigReq, _ ...grpc.CallOption) (*pb.ConfigResp, error) {
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, r)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if f.err != nil || f.refuse != "" {
		return &pb.ConfigResp{Error: f.refuse}, f.err
	}
	cfg := map[string]any{"mode": r.GetMode(), "mode_apply": "next turn"}
	if f.answer != nil {
		cfg = f.answer
	} else {
		gi := f.groups[r.Group]
		f.groups[r.Group] = &pb.GroupInfo{Running: true, Provider: gi.Provider, Sessions: gi.Sessions, SessionModes: map[string]string{r.Session: r.GetMode()}}
	}
	s, err := structpb.NewStruct(cfg)
	return &pb.ConfigResp{Ok: true, Config: s}, err
}

func (f *modeFake) List(context.Context, *pb.ListReq, ...grpc.CallOption) (*pb.ListResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	gs := map[string]*pb.GroupInfo{}
	for n, g := range f.groups {
		gs[n] = g
	}
	return &pb.ListResp{Ok: true, Groups: gs}, f.listErr
}

func (f *modeFake) Restart(context.Context, *pb.GroupReq, ...grpc.CallOption) (*pb.SpawnResp, error) {
	return nil, errors.New("not to be called")
}

func (f *modeFake) Models(context.Context, *pb.ModelsReq, ...grpc.CallOption) (*pb.ModelsResp, error) {
	return nil, errors.New("not to be called")
}

func (f *modeFake) Providers(context.Context, *pb.ProvidersReq, ...grpc.CallOption) (*pb.ProvidersResp, error) {
	return nil, errors.New("not to be called")
}

func modeDaemon() *modeFake {
	f := &modeFake{sessFake: idleFake()}
	f.groups["codex"] = &pb.GroupInfo{Running: true, Provider: "openai", Sessions: []string{"side"}}
	return f
}

// One Config with mode and session and nothing else, then the ack, then the
// list, for the other browsers too.
func TestSessionMode(t *testing.T) {
	for _, tc := range []struct{ group, session, wire, mode string }{
		{"demo", "side", "side", "plan"}, {"demo", "side", "side", "confirm"}, {"demo", "side", "side", "yolo"},
		{"demo", "", "", "plan"}, {"demo", "default", "", "plan"}, {"demo", "-", "", "confirm"},
		{"main", "triage", "triage", "yolo"}, {"main", "default", "", "yolo"}, {"codex", "side", "side", "yolo"},
	} {
		t.Run(tc.group+"/"+tc.session+" "+tc.mode, func(t *testing.T) {
			f := modeDaemon()
			c, frames := sessConn(f)
			other, otherFrames := sessConn(f)
			other.h = c.h
			c.h.conns.Store(c, true)
			c.h.conns.Store(other, true)
			c.handle([]byte(fmt.Sprintf(`{"t":"session_mode","group":%q,"session":%q,"mode":%q}`, tc.group, tc.session, tc.mode)))
			ack := ackOf(t, frames)
			if ack["op"] != "mode" || ack["ok"] != true || ack["group"] != tc.group || ack["session"] != tc.session || ack["mode"] != tc.mode || ack["notice"] != nil {
				t.Fatalf("ack %v", ack)
			}
			if len(f.sets) != 1 {
				t.Fatalf("%d calls", len(f.sets))
			}
			if got, _ := json.Marshal(f.sets[0]); f.sets[0].Session != tc.wire || f.sets[0].GetMode() != tc.mode || string(got) != string(must(json.Marshal(&pb.ConfigReq{Group: tc.group, Session: tc.wire, Mode: &tc.mode}))) {
				t.Errorf("call %s", got)
			}
			want := any(tc.mode)
			if tc.mode == "yolo" {
				want = nil
			}
			for who, fr := range map[string]func() []map[string]any{"this browser": frames, "the other": otherFrames} {
				if got := groupsOf(t, tc.group, fr)[tc.wire]["mode"]; got != want {
					t.Errorf("%s: mode %v, want %v", who, got, want)
				}
			}
			if fs := frames(); fs[0]["t"] != "session_ack" {
				t.Errorf("first frame %v, want the ack", fs[0])
			}
		})
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// What is refused here never reaches the daemon, which stops a running turn
// even for a mode the harness does not have.
func TestSessionModeRefusals(t *testing.T) {
	for _, tc := range []struct{ name, group, session, mode, want string }{
		{"no mode", "demo", "side", "", "plan, confirm or yolo"},
		{"unknown mode", "demo", "side", "root", "plan, confirm or yolo"},
		{"the daemon's alias", "demo", "side", "default", "plan, confirm or yolo"},
		{"other case", "demo", "side", "Plan", "plan, confirm or yolo"},
		{"codex plan", "codex", "side", "plan", "has only yolo"},
		{"codex confirm", "codex", "default", "confirm", "has only yolo"},
		{"goal session", "demo", "goal-x", "plan", "goal loop"},
		{"judge session", "demo", "goal-x-judge", "yolo", "goal loop"},
		{"unknown session", "demo", "nope", "plan", "no session nope"},
		{"path", "demo", "../side", "plan", "1 to 32"},
		{"no group", "", "side", "plan", "invalid group"},
		{"bad group", "../demo", "side", "plan", "invalid group"},
		{"unknown group", "gone", "side", "plan", "no group gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := modeDaemon()
			f.groups["demo"].Sessions = append(f.groups["demo"].Sessions, "goal-x", "goal-x-judge")
			c, frames := sessConn(f)
			c.sessionMode(tc.group, tc.session, tc.mode)
			ack := ackOf(t, frames)
			if e, _ := ack["error"].(string); ack["ok"] != false || !strings.Contains(e, tc.want) || ack["mode"] != nil {
				t.Errorf("ack %v, want %q", ack, tc.want)
			}
			if len(f.sets) != 0 {
				t.Errorf("the daemon was asked: %v", f.sets)
			}
		})
	}
}

// The daemon's refusals and a mode it did not take are errors; an old turn
// that has not ended is a remark.
func TestSessionModeAnswers(t *testing.T) {
	for _, tc := range []struct {
		name, err, notice string
		set               func(*modeFake)
	}{
		{"refused", "registry is full", "", func(f *modeFake) { f.refuse = "registry is full" }},
		{"no grant", "may not call config", "", func(f *modeFake) { f.err = status.Error(codes.PermissionDenied, "admin only") }},
		{"away", "gone", "", func(f *modeFake) { f.err = status.Error(codes.Unavailable, "gone") }},
		{"another mode", "did not take", "", func(f *modeFake) { f.answer = map[string]any{"mode": "yolo"} }},
		{"no mode, an older daemon", "did not take", "", func(f *modeFake) { f.answer = map[string]any{} }},
		{"still running", "", modePendingNotice, func(f *modeFake) { f.answer = map[string]any{"mode": "plan", "mode_apply": modePending} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := modeDaemon()
			tc.set(f)
			c, frames := sessConn(f)
			c.sessionMode("demo", "side", "plan")
			ack := ackOf(t, frames)
			e, _ := ack["error"].(string)
			n, _ := ack["notice"].(string)
			if ack["ok"] != (tc.err == "") || !strings.Contains(e, tc.err) || n != tc.notice {
				t.Errorf("ack %v", ack)
			}
		})
	}
}

// One change of a session at a time, and it does not hold up the socket or
// end with it.
func TestSessionModeSlow(t *testing.T) {
	f := modeDaemon()
	f.hold = make(chan struct{})
	c, frames := sessConn(f)
	ctx, cancel := context.WithCancel(context.Background())
	c.ctx = ctx
	c.handle([]byte(`{"t":"session_mode","group":"demo","session":"side","mode":"plan"}`))
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, on := c.h.moding.Load("demo/side"); on {
			break
		}
		if time.Now().After(end) {
			t.Fatal("not under way")
		}
	}
	go c.sessionMode("demo", "side", "confirm")
	if ack := ackOf(t, frames); ack["ok"] != false || !strings.Contains(ack["error"].(string), "being changed") {
		t.Errorf("ack %v", ack)
	}
	cancel()
	close(f.hold)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		acks := slices.DeleteFunc(frames(), func(f map[string]any) bool { return f["t"] != "session_ack" })
		if len(acks) == 2 {
			if acks[1]["ok"] != true {
				t.Errorf("ack %v", acks[1])
			}
			return
		}
		if time.Now().After(end) {
			t.Fatal("no answer")
		}
	}
}

// The groups frame says which modes a group's sessions can have.
func TestGroupModes(t *testing.T) {
	for provider, want := range map[string][]string{
		"claudesdk": {"plan", "confirm", "yolo"}, "openai": {"yolo"}, "minimax": {"yolo"}, "venice": {"yolo"},
	} {
		out := buildGroups(map[string]*pb.GroupInfo{"g": {Provider: provider}}, nil)
		if !slices.Equal(out[0].Modes, want) {
			t.Errorf("%s: %q", provider, out[0].Modes)
		}
	}
}
