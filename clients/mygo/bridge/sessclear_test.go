package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

// clearFake is a daemon that really clears: its transcript and its list
// change. An old one does not know keep_listed and drops the session.
type clearFake struct {
	*sessFake
	old    bool
	events []*pb.Event
}

func (f *clearFake) Clear(ctx context.Context, r *pb.GroupReq, o ...grpc.CallOption) (*pb.BaseResp, error) {
	if resp, err := f.sessFake.Clear(ctx, r, o...); err != nil {
		return resp, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := normSession(r.Session)
	f.events = slices.DeleteFunc(slices.Clone(f.events), func(e *pb.Event) bool { return e.Session == s })
	if f.old || !r.KeepListed {
		f.relisted(r.Group, func(ss []string) []string { return slices.DeleteFunc(ss, func(x string) bool { return x == s }) })
	}
	return &pb.BaseResp{Ok: true}, nil
}

// relisted replaces a group's session list. Caller holds mu.
func (f *clearFake) relisted(group string, fn func([]string) []string) {
	gi := f.groups[group]
	f.groups[group] = &pb.GroupInfo{Running: gi.Running, Provider: gi.Provider, SessionModes: gi.SessionModes, Sessions: fn(slices.Clone(gi.Sessions))}
}

func (f *clearFake) List(context.Context, *pb.ListReq, ...grpc.CallOption) (*pb.ListResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	gs := map[string]*pb.GroupInfo{}
	for n, g := range f.groups {
		gs[n] = g
	}
	return &pb.ListResp{Ok: true, Groups: gs}, nil
}

func (f *clearFake) SessionCreate(ctx context.Context, r *pb.GroupReq, o ...grpc.CallOption) (*pb.BaseResp, error) {
	resp, err := f.sessFake.SessionCreate(ctx, r, o...)
	if err == nil && resp.Ok {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.relisted(r.Group, func(ss []string) []string { return append(ss, r.Session) })
	}
	return resp, err
}

func (f *clearFake) History(context.Context, *pb.HistoryReq, ...grpc.CallOption) (*pb.HistoryResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &pb.HistoryResp{Ok: true, Events: slices.Clone(f.events)}, nil
}

func newClearFake(old bool) *clearFake {
	f := &clearFake{sessFake: idleFake(), old: old}
	for _, s := range []string{"", "side", "other"} {
		f.events = append(f.events, &pb.Event{Event: "prompt", Session: s, Msg: "prompt of " + s, Ts: 1})
	}
	for _, g := range f.groups {
		g.SessionModes = map[string]string{"side": "confirm", "": "plan", "triage": "plan"}
	}
	return f
}

// groupsOf waits for a groups frame and returns demo's sessions by name.
func groupsOf(t *testing.T, group string, frames func() []map[string]any) map[string]map[string]any {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		for _, f := range frames() {
			if f["t"] != "groups" {
				continue
			}
			for _, g := range f["groups"].([]any) {
				if g := g.(map[string]any); g["name"] == group {
					out := map[string]map[string]any{}
					for _, s := range g["sessions"].([]any) {
						s := s.(map[string]any)
						out[s["name"].(string)] = s
					}
					return out
				}
			}
		}
	}
	t.Fatalf("no groups frame in %v", frames())
	return nil
}

// A cleared session stays on the list, empty and with its mode, and the
// others keep everything, with a daemon that keeps it and with one that has
// to be told to list it again. The second is asked once and with the old mode.
func TestClear(t *testing.T) {
	for _, tc := range []struct {
		name, group, session string
		old                  bool
		creates              int
		mode                 string
	}{
		{"named", "demo", "side", false, 0, "confirm"},
		{"named, old daemon", "demo", "side", true, 1, "confirm"},
		{"default", "demo", "default", false, 0, "plan"},
		{"default, old daemon", "demo", "default", true, 0, "plan"},
		{"main", "main", "triage", false, 0, "plan"},
		{"default of main", "main", "default", false, 0, "plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newClearFake(tc.old)
			before := slices.Clone(api.groups[tc.group].Sessions)
			cn, frames := sessConn(api)
			cn.h.recent.get(context.Background(), api, tc.group) // the old title is cached
			other, heard := recConn(api)
			other.h = cn.h
			cn.h.conns.Store(cn, true)
			cn.h.conns.Store(other, true)
			cn.handle([]byte(`{"t":"session_clear","group":"` + tc.group + `","session":"` + tc.session + `"}`))
			if ack := ackOf(t, frames); ack["ok"] != true || ack["op"] != "clear" || ack["session"] != tc.session || ack["group"] != tc.group {
				t.Fatalf("ack %v", ack)
			}
			calls := api.clearCalls()
			if len(calls) != 1 || calls[0].Group != tc.group || calls[0].Session != tc.session || !calls[0].KeepListed {
				t.Errorf("Clear calls %v", calls)
			}
			if len(api.creates) != tc.creates || tc.creates == 1 && (api.creates[0].Session != tc.session || api.creates[0].Mode != tc.mode) {
				t.Errorf("SessionCreate calls %v", api.creates)
			}
			name := normSession(tc.session)
			for _, fr := range []func() []map[string]any{frames, heard} {
				got := groupsOf(t, tc.group, fr)
				if len(got) != len(before)+1 {
					t.Errorf("sessions %v, had %q and the default one", got, before)
				}
				for _, s := range append(before, "") {
					if s == name {
						if got[s]["mode"] != tc.mode || got[s]["title"] != nil && got[s]["title"] != "" {
							t.Errorf("cleared session %v, want it empty in %s", got[s], tc.mode)
						}
					} else if tc.group == "demo" && got[s]["title"] != strings.TrimSpace("prompt of "+s) {
						t.Errorf("%q lost its title: %v", s, got[s])
					}
				}
			}
			var told []map[string]any
			for _, f := range heard() {
				if f["t"] == "cleared" {
					told = append(told, f)
				}
			}
			if len(told) != 1 || told[0]["group"] != tc.group || told[0]["session"] != name {
				t.Errorf("the other client heard %v", told)
			}
			// A reload: the transcript has the others' messages only.
			fresh, page := recConn(api)
			for _, s := range []string{"", "side", "other"} {
				fresh.handle([]byte(`{"t":"history","group":"demo","session":"` + s + `"}`))
			}
			var texts []string
			for _, f := range page() {
				texts = append(texts, f["text"].(string))
			}
			want := slices.DeleteFunc([]string{"prompt of ", "prompt of side", "prompt of other"}, func(s string) bool { return s == "prompt of "+name })
			if !slices.Equal(texts, want) {
				t.Errorf("history %q, want %q", texts, want)
			}
		})
	}
}

// A refused clear never reaches the daemon. Above all no frame can make it
// Clear with an empty session, which wipes the whole group.
func TestClearRefusals(t *testing.T) {
	side := `{"t":"session_clear","group":"demo","session":"side"}`
	def := `{"t":"session_clear","group":"demo","session":"default"}`
	for _, c := range []struct {
		name, frame, want string
		set               func(*sessFake, *conn)
	}{
		{"session missing", `{"t":"session_clear","group":"demo"}`, "no session named", nil},
		{"session empty", `{"t":"session_clear","group":"demo","session":""}`, "no session named", nil},
		{"session null", `{"t":"session_clear","group":"demo","session":null}`, "no session named", nil},
		{"session -", `{"t":"session_clear","group":"demo","session":"-"}`, "default session", nil},
		{"goal session", `{"t":"session_clear","group":"demo","session":"goal-x"}`, "goal loop", nil},
		{"unknown session", `{"t":"session_clear","group":"demo","session":"nope"}`, "no session nope", nil},
		{"blank", `{"t":"session_clear","group":"demo","session":" "}`, "1 to 32", nil},
		{"path", `{"t":"session_clear","group":"demo","session":"../side"}`, "1 to 32", nil},
		{"group missing", `{"t":"session_clear","session":"default"}`, "invalid group", nil},
		{"unknown group", `{"t":"session_clear","group":"gone","session":"default"}`, "no group gone", nil},

		{"turn", side, "its turn is running", func(_ *sessFake, c *conn) { c.h.activity.turnEvent("demo", activity("work", "side")) }},
		{"turn of the default session", def, "its turn is running", func(_ *sessFake, c *conn) {
			c.h.activity.turnEvent("demo", activity("work", ""))
			c.h.activity.turnEvent("demo", &pb.Event{Event: "prompt"})
		}},
		{"default session's turn before its prompt", def, "not clear in which session", func(_ *sessFake, c *conn) {
			c.h.activity.turnEvent("demo", activity("", ""))
			c.h.activity.turnEvent("demo", activity("boot", ""))
		}},
		{"queue", side, "2 queued in demo", func(f *sessFake, _ *conn) {
			f.groups["demo"].Queued, f.groups["demo"].QueuedSessions = 3, map[string]int32{"side": 2, "other": 1}
		}},
		{"queue of an old daemon", def, "1 queued in demo", func(f *sessFake, _ *conn) { f.groups["demo"].Queued = 1 }},
		{"decision", def, "a decision is open", func(f *sessFake, _ *conn) {
			f.groups["demo"].PendingApprovals = map[string]int32{"": 1}
		}},
		{"goal", def, "goal g1 is running", func(f *sessFake, _ *conn) {
			f.goals = []*pb.GoalItem{{Group: "demo", Name: "g1", Status: "running"}}
		}},
		{"list fails", side, "down", func(f *sessFake, _ *conn) { f.listErr = errors.New("down") }},
		{"delete under way", side, "is being deleted or cleared", func(_ *sessFake, c *conn) { c.h.deleting.Store("demo", true) }},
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
			if ack["ok"] != false || ack["op"] != "clear" || ack["cleared"] != nil || !strings.Contains(msg, c.want) {
				t.Errorf("ack %v, want a refusal with %q", ack, c.want)
			}
			if n := len(api.clearCalls()); n != 0 {
				t.Fatalf("Clear was called %d times: %v", n, api.clears)
			}
		})
	}
	// The last guard, whoever calls it.
	api := idleFake()
	if err := callClear(context.Background(), api, "demo", "", true); err == nil || len(api.clears) != 0 {
		t.Fatalf("an empty session went out: %v, %v", err, api.clears)
	}
}

// Work of other sessions, and jobs, which go on, do not hold up a clear.
func TestClearBesideWork(t *testing.T) {
	api := idleFake()
	g := api.groups["demo"]
	g.Queued, g.QueuedSessions = 1, map[string]int32{"other": 1}
	g.Jobs = []*pb.JobInfo{{Id: "j1", Session: "side", Status: "running"}}
	g.PendingApprovals = map[string]int32{"other": 1}
	cn, frames := sessConn(api)
	cn.h.activity.turnEvent("demo", activity("work", "other"))
	cn.handle([]byte(`{"t":"session_clear","group":"demo","session":"side"}`))
	if ack := ackOf(t, frames); ack["ok"] != true {
		t.Errorf("ack %v", ack)
	}
}

// If an old daemon drops the session and will not list it again, the ack says
// both: that it was cleared, and what failed. A clear that fails says only that.
func TestClearFails(t *testing.T) {
	relistPause = 0
	defer func() { relistPause = time.Second }()
	api := newClearFake(true)
	api.create = func(*pb.GroupReq) (*pb.BaseResp, error) { return &pb.BaseResp{Error: "registry is full"}, nil }
	cn, frames := sessConn(api)
	cn.sessionClear("demo", "side")
	if ack := ackOf(t, frames); ack["ok"] != false || ack["cleared"] != true || !strings.Contains(ack["error"].(string), "registry is full") {
		t.Errorf("ack %v", ack)
	}
	if len(api.creates) != relistTries || len(api.clearCalls()) != 1 {
		t.Errorf("%d creates, %d clears", len(api.creates), len(api.clearCalls()))
	}

	api = newClearFake(false)
	api.clearErr = status.Error(codes.Unknown, "guest is gone")
	cn, frames = sessConn(api)
	cn.sessionClear("demo", "side")
	if ack := ackOf(t, frames); ack["ok"] != false || ack["cleared"] != nil || !strings.Contains(ack["error"].(string), "guest is gone") {
		t.Errorf("ack %v", ack)
	}
	if len(api.creates) != 0 || len(api.events) != 3 {
		t.Errorf("creates %v, %d events", api.creates, len(api.events))
	}
}

// A phone that goes away while the daemon clears does not leave the session
// off the list.
func TestClearOutlivesSocket(t *testing.T) {
	api := newClearFake(true)
	cn, _ := sessConn(api)
	ctx, cancel := context.WithCancel(context.Background())
	cn.ctx = ctx
	cancel()
	cn.sessionClear("demo", "side")
	if !slices.Contains(api.groups["demo"].Sessions, "side") || len(api.clearCalls()) != 1 {
		t.Errorf("sessions %q, clears %v", api.groups["demo"].Sessions, api.clearCalls())
	}
}
