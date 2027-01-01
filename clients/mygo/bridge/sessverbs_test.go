package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

// sessFake is a daemon whose groups, goals and answers a test sets. It
// records every SessionCreate and Clear.
type sessFake struct {
	fakeAPI
	groups           map[string]*pb.GroupInfo
	goals            []*pb.GoalItem
	listErr, goalErr error
	creates, clears  []*pb.GroupReq
	create           func(*pb.GroupReq) (*pb.BaseResp, error)
	clearErr         error
	states           chan *pb.StateFrame
}

func (f *sessFake) List(context.Context, *pb.ListReq, ...grpc.CallOption) (*pb.ListResp, error) {
	return &pb.ListResp{Ok: true, Groups: f.groups}, f.listErr
}

func (f *sessFake) GoalList(context.Context, *pb.GoalListReq, ...grpc.CallOption) (*pb.GoalListResp, error) {
	return &pb.GoalListResp{Ok: true, Goals: f.goals}, f.goalErr
}

func (f *sessFake) WatchState(ctx context.Context, _ *pb.WatchReq, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.StateFrame], error) {
	return &fakeStream[pb.StateFrame]{ctx: ctx, ch: f.states}, nil
}

func (f *sessFake) SessionCreate(_ context.Context, r *pb.GroupReq, _ ...grpc.CallOption) (*pb.BaseResp, error) {
	f.mu.Lock()
	f.creates = append(f.creates, r)
	f.mu.Unlock()
	if f.create != nil {
		return f.create(r)
	}
	return &pb.BaseResp{Ok: true}, nil
}

func (f *sessFake) Clear(_ context.Context, r *pb.GroupReq, _ ...grpc.CallOption) (*pb.BaseResp, error) {
	f.mu.Lock()
	f.clears = append(f.clears, r)
	f.mu.Unlock()
	return &pb.BaseResp{Ok: f.clearErr == nil}, f.clearErr
}

func (f *sessFake) clearCalls() []*pb.GroupReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.clears)
}

// idleFake is a running group demo with the sessions side and other, all
// idle, plus main.
func idleFake() *sessFake {
	return &sessFake{groups: map[string]*pb.GroupInfo{
		"demo": {Running: true, Provider: "claude", Sessions: []string{"other", "side"}},
		"main": {Running: true, Provider: "claude", Sessions: []string{"triage"}},
	}}
}

// sessConn is a recConn with an activity hub that sees demo and main idle.
func sessConn(api daemonAPI) (*conn, func() []map[string]any) {
	c, frames := recConn(api)
	c.h.activity = newActivityHub(api)
	for _, g := range []string{"demo", "main"} {
		c.h.activity.turnReset(g, true)
	}
	return c, frames
}

// ackOf waits for the session_ack frame.
func ackOf(t *testing.T, frames func() []map[string]any) map[string]any {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		for _, f := range frames() {
			if f["t"] == "session_ack" {
				return f
			}
		}
	}
	t.Fatalf("no session_ack in %v", frames())
	return nil
}

func activity(phase, session string) *pb.Event {
	return &pb.Event{Event: "activity", Name: phase, Session: session}
}

// A refused delete never reaches the daemon's Clear: an empty session there
// wipes the whole group.
func TestDeleteRefusals(t *testing.T) {
	side := `{"t":"session_delete","group":"demo","session":"side"}`
	for _, c := range []struct {
		name, frame, want string
		set               func(*sessFake, *conn)
	}{
		{"session missing", `{"t":"session_delete","group":"demo"}`, "default session", nil},
		{"session empty", `{"t":"session_delete","group":"demo","session":""}`, "default session", nil},
		{"session -", `{"t":"session_delete","group":"demo","session":"-"}`, "default session", nil},
		{"session default", `{"t":"session_delete","group":"demo","session":"default"}`, "default session", nil},
		{"session null", `{"t":"session_delete","group":"demo","session":null}`, "default session", nil},
		{"goal session", `{"t":"session_delete","group":"demo","session":"goal-x"}`, "goal loop", nil},
		{"judge session", `{"t":"session_delete","group":"demo","session":"goal-x-judge"}`, "goal loop", nil},
		{"goal session that is listed", `{"t":"session_delete","group":"demo","session":"goal-x"}`, "goal loop", func(f *sessFake, _ *conn) {
			f.groups["demo"].Sessions = append(f.groups["demo"].Sessions, "goal-x")
		}},
		{"unknown session", `{"t":"session_delete","group":"demo","session":"nope"}`, "no session nope", nil},
		{"other case", `{"t":"session_delete","group":"demo","session":"Side"}`, "no session Side", nil},
		{"blank", `{"t":"session_delete","group":"demo","session":" "}`, "1 to 32", nil},
		{"path", `{"t":"session_delete","group":"demo","session":"../side"}`, "1 to 32", nil},
		{"trailing newline", `{"t":"session_delete","group":"demo","session":"side\n"}`, "1 to 32", nil},
		{"group missing", `{"t":"session_delete","session":"side"}`, "invalid group", nil},
		{"unknown group", `{"t":"session_delete","group":"gone","session":"side"}`, "no group gone", nil},
		{"main", `{"t":"session_delete","group":"main","session":"triage"}`, "main cannot", nil},

		{"turn", side, "its turn is running", func(_ *sessFake, c *conn) { c.h.activity.turnEvent("demo", activity("work", "side")) }},
		{"a turn, no telling whose", side, "not clear in which session", func(_ *sessFake, c *conn) { c.h.activity.turnEvent("demo", activity("work", "")) }},
		{"stream down", side, "not clear in which session", func(_ *sessFake, c *conn) { c.h.activity.turnReset("demo", false) }},
		{"no hub", side, "not clear in which session", func(_ *sessFake, c *conn) { c.h.activity = nil }},
		{"queue", side, "2 queued in demo", func(f *sessFake, _ *conn) { f.groups["demo"].Queued = 2 }},
		{"decision", side, "a decision is open", func(f *sessFake, _ *conn) {
			f.groups["demo"].PendingApprovals = map[string]int32{"side": 1}
		}},
		{"job", side, "job j1 is running", func(f *sessFake, _ *conn) {
			f.groups["demo"].Jobs = []*pb.JobInfo{{Id: "j1", Session: "side", Status: "running"}}
		}},
		{"goal", side, "goal g1 is running", func(f *sessFake, _ *conn) {
			f.goals = []*pb.GoalItem{{Group: "demo", Name: "g1", Status: "running", OriginSession: "side"}}
		}},
		{"goal waiting for approval", side, "goal g1 is awaiting approval", func(f *sessFake, _ *conn) {
			f.goals = []*pb.GoalItem{{Group: "demo", Name: "g1", Status: "awaiting_approval", OriginSession: "side"}}
		}},
		{"goal in a state of a later daemon", side, "goal g1 is resting", func(f *sessFake, _ *conn) {
			f.goals = []*pb.GoalItem{{Group: "demo", Name: "g1", Status: "resting", OriginSession: "side"}}
		}},
		{"list fails", side, "down", func(f *sessFake, _ *conn) { f.listErr = errors.New("down") }},
		{"goal list fails", side, "down", func(f *sessFake, _ *conn) { f.goalErr = errors.New("down") }},
		{"delete under way", side, "is being deleted", func(_ *sessFake, c *conn) { c.h.deleting.Store("demo", true) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := idleFake()
			cn, frames := sessConn(api)
			if c.set != nil {
				c.set(api, cn)
			}
			cn.handle([]byte(c.frame))
			ack := ackOf(t, frames)
			msg, _ := ack["error"].(string)
			if ack["ok"] != false || ack["op"] != "delete" || !strings.Contains(msg, c.want) {
				t.Errorf("ack %v, want a refusal with %q", ack, c.want)
			}
			if n := len(api.clearCalls()); n != 0 {
				t.Fatalf("Clear was called %d times: %v", n, api.clears)
			}
			// Force is for live work and for nothing else.
			busy := strings.HasPrefix(msg, "still in use: ")
			if b, _ := ack["busy"].(bool); b != busy {
				t.Errorf("busy %v with %q", b, msg)
			}
			cn.handle([]byte(strings.TrimSuffix(c.frame, "}") + `,"force":true}`))
			for end := time.Now().Add(5 * time.Second); len(only(frames(), "session_ack")) < 2 && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
			if f := only(frames(), "session_ack"); len(f) != 2 || f[1]["ok"] != busy || (len(api.clearCalls()) == 1) != busy {
				t.Errorf("forced: %v, Clear calls %v", f, api.clears)
			}
		})
	}
}

// Without live work the delete clears exactly this session, once. Finished
// work and what other sessions do are no reason to refuse.
func TestDelete(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*sessFake, *conn)
	}{
		{"idle", nil},
		{"finished work", func(f *sessFake, _ *conn) {
			f.groups["demo"].Jobs = []*pb.JobInfo{{Id: "j1", Session: "side", Status: "done"}}
			f.goals = []*pb.GoalItem{{Group: "demo", Name: "a", Status: "met", OriginSession: "side"},
				{Group: "demo", Name: "b", Status: "cancelled", OriginSession: "side"},
				{Group: "demo", Name: "c", Status: "exhausted", OriginSession: "side"}}
		}},
		{"others wait", func(f *sessFake, _ *conn) {
			f.groups["demo"].Queued = 3
			f.groups["demo"].QueuedSessions = map[string]int32{"other": 2, "": 1}
		}},
		{"others work", func(f *sessFake, c *conn) {
			f.groups["demo"].Jobs = []*pb.JobInfo{{Id: "j1", Session: "other", Status: "running"}, {Id: "j2", Status: "running"}}
			f.groups["demo"].PendingApprovals = map[string]int32{"other": 1, "": 1}
			f.goals = []*pb.GoalItem{{Group: "demo", Name: "a", Status: "running", OriginSession: "other"},
				{Group: "main", Name: "b", Status: "running", OriginSession: "side"}}
			c.h.activity.turnEvent("demo", activity("work", "other"))
		}},
		{"stopped VM, a job died with it", func(f *sessFake, _ *conn) {
			f.groups["demo"].Running = false
			f.groups["demo"].Jobs = []*pb.JobInfo{{Id: "j1", Session: "side", Status: "running"}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := idleFake()
			cn, frames := sessConn(api)
			if c.set != nil {
				c.set(api, cn)
			}
			cn.handle([]byte(`{"t":"session_delete","group":"demo","session":"side"}`))
			if ack := ackOf(t, frames); ack["ok"] != true || ack["group"] != "demo" || ack["session"] != "side" {
				t.Errorf("ack %v", ack)
			}
			if got := api.clearCalls(); len(got) != 1 || got[0].Group != "demo" || got[0].Session != "side" {
				t.Errorf("Clear calls %v, want one of demo/side", got)
			}
			if _, busy := cn.h.deleting.Load("demo"); busy {
				t.Error("the group is still marked as deleting")
			}
		})
	}
}

// A daemon failure reaches the user as an ack; a missing grant names the verb.
func TestDeleteFails(t *testing.T) {
	for want, err := range map[string]error{
		"may not call clear": status.Error(codes.PermissionDenied, `roles agent may not call clear on "demo"`),
		"guest is gone":      status.Error(codes.Unknown, "guest is gone"),
		"may still finish":   status.Error(codes.DeadlineExceeded, "x"),
	} {
		api := idleFake()
		api.clearErr = err
		cn, frames := sessConn(api)
		cn.sessionDelete("demo", "side", false)
		if ack := ackOf(t, frames); ack["ok"] != false || !strings.Contains(ack["error"].(string), want) {
			t.Errorf("ack %v, want %q", ack, want)
		}
	}
}

func TestCreate(t *testing.T) {
	long := strings.Repeat("a", 33)
	for _, c := range []struct {
		name, provider, group, session string
		create                         func(*pb.GroupReq) (*pb.BaseResp, error)
		err                            string // "" = created
		modes                          []string
		mode                           string
		notice                         bool
	}{
		{name: "claude starts in plan", provider: "claude", session: "new", modes: []string{"plan"}, mode: "plan"},
		{name: "no provider is claude", session: "new", modes: []string{"plan"}, mode: "plan"},
		{name: "codex has no plan", provider: "openai", session: "new", modes: []string{""}, notice: true},
		{name: "longest name", session: long[:32], modes: []string{"plan"}, mode: "plan"},
		{name: "provider changed", provider: "claude", session: "new", modes: []string{"plan", ""}, notice: true,
			create: func(r *pb.GroupReq) (*pb.BaseResp, error) {
				if r.Mode != "" {
					return &pb.BaseResp{Error: "mode plan is not supported for this harness yet"}, nil
				}
				return &pb.BaseResp{Ok: true}, nil
			}},
		{name: "daemon refuses", session: "new", modes: []string{"plan"}, err: "registry is full",
			create: func(*pb.GroupReq) (*pb.BaseResp, error) { return &pb.BaseResp{Error: "registry is full"}, nil }},
		{name: "no grant", session: "new", modes: []string{"plan"}, err: "may not call session_create",
			create: func(*pb.GroupReq) (*pb.BaseResp, error) { return nil, status.Error(codes.PermissionDenied, "no") }},
		{name: "empty", session: "", err: "default session"},
		{name: "dash", session: "-", err: "default session"},
		{name: "default", session: "default", err: "default session"},
		{name: "goal", session: "goal-x", err: "goal loop"},
		{name: "exists", session: "side", err: "already has a session side"},
		{name: "too long", session: long, err: "1 to 32"},
		{name: "space", session: "a b", err: "1 to 32"},
		{name: "leading dash", session: "-a", err: "1 to 32"},
		{name: "not ascii", session: "über", err: "1 to 32"},
		{name: "unknown group", group: "gone", session: "new", err: "no group gone"},
		{name: "bad group", group: "../x", session: "new", err: "invalid group"},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := idleFake()
			api.groups["demo"].Provider = c.provider
			api.create = c.create
			cn, frames := sessConn(api)
			group := c.group
			if group == "" {
				group = "demo"
			}
			cn.handle([]byte(`{"t":"session_create","group":"` + group + `","session":"` + c.session + `"}`))
			ack := ackOf(t, frames)
			msg, _ := ack["error"].(string)
			if ack["op"] != "create" || ack["ok"] != (c.err == "") || !strings.Contains(msg, c.err) {
				t.Errorf("ack %v, want error %q", ack, c.err)
			}
			if mode, _ := ack["mode"].(string); mode != c.mode {
				t.Errorf("mode %q, want %q", mode, c.mode)
			}
			if _, ok := ack["notice"]; ok != c.notice {
				t.Errorf("notice in %v, want %v", ack, c.notice)
			}
			var modes []string
			for _, r := range api.creates {
				if r.Group != "demo" || r.Session != c.session {
					t.Errorf("created %s/%s", r.Group, r.Session)
				}
				modes = append(modes, r.Mode)
			}
			if !slices.Equal(modes, c.modes) {
				t.Errorf("SessionCreate modes %q, want %q", modes, c.modes)
			}
			if len(api.clears) != 0 {
				t.Errorf("a create cleared: %v", api.clears)
			}
		})
	}
}

// The create is answered before the next frame of the socket is read.
func TestCreateBeforeSend(t *testing.T) {
	api := idleFake()
	cn, _ := sessConn(api)
	cn.handle([]byte(`{"t":"session_create","group":"demo","session":"new"}`))
	if len(api.creates) != 1 || len(api.sends) != 0 {
		t.Fatalf("creates %d sends %d after the create's frame", len(api.creates), len(api.sends))
	}
}

// Which session a turn runs in, from the daemon's stream.
func TestTurnOf(t *testing.T) {
	ev := func(kind, session string) *pb.Event { return &pb.Event{Event: kind, Session: session} }
	for _, c := range []struct {
		name string
		evs  []*pb.Event
		want turnState
	}{
		{"nothing", nil, turnIdle},
		{"named", []*pb.Event{activity("work", "side")}, turnRuns},
		{"another one", []*pb.Event{activity("work", "other")}, turnIdle},
		{"ended", []*pb.Event{activity("work", "side"), activity("", "")}, turnIdle},
		{"joined by another", []*pb.Event{activity("boot", "side"), activity("work", "")}, turnRuns},
		{"joined another", []*pb.Event{activity("work", "other"), ev("prompt", "side"), activity("llm", "")}, turnRuns},
		{"joined and ended", []*pb.Event{activity("work", "other"), ev("prompt", "side"), activity("llm", ""), ev("turn_end", "side")}, turnIdle},
		{"two before we looked", []*pb.Event{activity("work", "")}, turnUnknown},
		{"two others", []*pb.Event{activity("", ""), ev("prompt", ""), activity("work", ""), ev("prompt", "other")}, turnIdle},
		{"a late prompt line", []*pb.Event{activity("work", "side"), activity("", ""), ev("prompt", "side")}, turnIdle},
		{"history", []*pb.Event{{Event: "activity", Name: "work", Session: "side", Historical: true}}, turnIdle},
	} {
		hub := newActivityHub(nil)
		hub.turnReset("demo", true)
		for _, e := range c.evs {
			hub.turnEvent("demo", e)
		}
		if got := (&wsHandler{activity: hub}).turnOf("demo", "side"); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The last of a burst of state changes reaches the client: a second browser
// drops a deleted session's row though the daemon sends nothing after it.
func TestWatchKeepsTheLastState(t *testing.T) {
	api := idleFake()
	api.states = make(chan *pb.StateFrame, 3)
	cn, frames := recConn(api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cn.ctx = ctx
	cn.startWatch()
	for _, s := range [][]string{{"other", "side"}, {"other", "side"}, {"other"}} {
		api.states <- &pb.StateFrame{Groups: map[string]*pb.GroupInfo{"demo": {Sessions: s}}}
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		fs := frames()
		if len(fs) == 0 {
			continue
		}
		g := fs[len(fs)-1]["groups"].([]any)[0].(map[string]any)
		if len(g["sessions"].([]any)) == 2 { // the default session and other
			return
		}
	}
	t.Fatalf("the last state never came: %v", frames())
}

// Clear with an empty session wipes a group: one place calls it, and
// nothing calls Destroy.
func TestOneClearCaller(t *testing.T) {
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	clears := map[string]int{}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), ".Clear("); n > 0 {
			clears[e.Name()] = n
		}
		if strings.Contains(string(b), ".Destroy(") {
			t.Errorf("%s calls Destroy", e.Name())
		}
	}
	if len(clears) != 1 || clears["sessverbs.go"] != 1 {
		t.Errorf("Clear callers %v, want one in sessverbs.go", clears)
	}
}
