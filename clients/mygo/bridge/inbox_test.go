package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/grpc"

	"koto-protocol/pb"
)

// inboxFake is a daemon with an inbox: it records the answers and gives back
// what the test set.
type inboxFake struct {
	fakeAPI
	err       error
	approve   *pb.ApproveResp
	goal      *pb.GoalResp
	approves  []*pb.ApproveReq
	decides   []*pb.GoalDecideReq
	dismisses []*pb.InboxDismissReq
}

func (f *inboxFake) WatchInbox(ctx context.Context, _ *pb.InboxReq, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.InboxResp], error) {
	return &fakeStream[pb.InboxResp]{ctx: ctx, ch: make(chan *pb.InboxResp)}, nil
}

func (f *inboxFake) Approve(_ context.Context, r *pb.ApproveReq, _ ...grpc.CallOption) (*pb.ApproveResp, error) {
	f.approves = append(f.approves, r)
	return f.approve, f.err
}

func (f *inboxFake) GoalDecide(_ context.Context, r *pb.GoalDecideReq, _ ...grpc.CallOption) (*pb.GoalResp, error) {
	f.decides = append(f.decides, r)
	return f.goal, f.err
}

func (f *inboxFake) InboxDismiss(_ context.Context, r *pb.InboxDismissReq, _ ...grpc.CallOption) (*pb.InboxDismissResp, error) {
	f.dismisses = append(f.dismisses, r)
	return &pb.InboxDismissResp{Ok: true}, f.err
}

func (f *inboxFake) sent() int { return len(f.approves) + len(f.decides) + len(f.dismisses) }

func TestInboxActResult(t *testing.T) {
	ok := &pb.ApproveResp{Ok: true}
	goalOK := &pb.GoalResp{Ok: true}
	refused := func(msg string) *pb.GoalResp { return &pb.GoalResp{Error: msg} }
	for _, c := range []struct {
		name  string
		api   *inboxFake
		in    inFrame
		calls int
		want  map[string]any
	}{
		{"allowed", &inboxFake{approve: ok}, inFrame{Kind: "approval", ID: "a", Allow: true}, 1, map[string]any{"ok": true}},
		{"refused", &inboxFake{approve: &pb.ApproveResp{Error: "no such approval"}}, inFrame{Kind: "ask", ID: "a"}, 1, map[string]any{"ok": false, "msg": "no such approval"}},
		{"unreachable", &inboxFake{err: errors.New("daemon gone")}, inFrame{Kind: "ask", ID: "a"}, 1, map[string]any{"ok": false, "msg": "daemon gone"}},
		{"answered before", &inboxFake{approve: &pb.ApproveResp{Ok: true, AlreadyAnswered: true, Decision: "deny"}}, inFrame{Kind: "approval", ID: "a", Allow: true}, 1, map[string]any{"ok": false, "decision": "deny"}},
		{"plan", &inboxFake{goal: goalOK}, inFrame{Kind: "plan", ID: "g1", Allow: true}, 1, map[string]any{"ok": true}},
		{"plan approved before", &inboxFake{goal: refused("goal g1 is running")}, inFrame{Kind: "plan", ID: "g1"}, 1, map[string]any{"ok": false, "decision": "allow"}},
		{"plan sent back before", &inboxFake{goal: refused("goal g1 is planning")}, inFrame{Kind: "plan", ID: "g1"}, 1, map[string]any{"ok": false, "decision": "replan"}},
		{"plan refused", &inboxFake{goal: refused("group is stopping")}, inFrame{Kind: "plan", ID: "g1"}, 1, map[string]any{"ok": false, "msg": "group is stopping"}},
		{"plan without id", &inboxFake{goal: goalOK}, inFrame{Kind: "plan", Allow: true}, 0, map[string]any{"ok": false, "msg": "the plan has no id"}},
		{"note", &inboxFake{}, inFrame{Kind: "note", IDs: []string{"n1", "n2"}}, 1, map[string]any{"ok": true}},
		{"no notes", &inboxFake{}, inFrame{Kind: "note"}, 0, map[string]any{"ok": false, "msg": "dismiss wants 1..500 ids"}},
		{"unknown", &inboxFake{}, inFrame{Kind: "x"}, 0, map[string]any{"ok": false, "msg": "unknown kind x"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn, got := recConn(c.api)
			c.in.Req = 7
			conn.inboxAct(c.in)
			c.want["t"], c.want["req"] = "inbox_result", 7.0
			if f := got(); len(f) != 1 || !reflect.DeepEqual(f[0], c.want) {
				t.Errorf("frames %v, want one %v", f, c.want)
			}
			if n := c.api.sent(); n != c.calls {
				t.Errorf("%d calls to the daemon, want %d", n, c.calls)
			}
		})
	}
}

// TestInboxActPassesAnswer: what was tapped reaches the daemon whole.
func TestInboxActPassesAnswer(t *testing.T) {
	api := &inboxFake{approve: &pb.ApproveResp{Ok: true}, goal: &pb.GoalResp{Ok: true}}
	c, _ := recConn(api)
	c.inboxAct(inFrame{Req: 1, Kind: "ask", ID: "ask-1", Group: "g", Session: "s", Allow: true, Option: 3, Text: "füße"})
	if r := api.approves[0]; r.GetId() != "ask-1" || r.GetGroup() != "g" || r.GetSession() != "s" || !r.GetAllow() || r.GetOption() != 3 || r.GetMsg() != "füße" {
		t.Errorf("Approve got %v", r)
	}
	c.inboxAct(inFrame{Req: 2, Kind: "plan", ID: "g1", Group: "g", Text: "smaller steps"})
	if r := api.decides[0]; r.GetName() != "g1" || r.GetGroup() != "g" || r.GetAllow() || r.GetMsg() != "smaller steps" {
		t.Errorf("GoalDecide got %v", r)
	}
}

// TestInboxActTooLong: the daemon would cut the text silently; the bridge
// says so instead and sends nothing. The limit counts characters, not bytes.
func TestInboxActTooLong(t *testing.T) {
	for _, c := range []struct {
		kind string
		max  int
	}{{"ask", maxAnswer}, {"plan", maxPlanNote}} {
		api := &inboxFake{approve: &pb.ApproveResp{Ok: true}, goal: &pb.GoalResp{Ok: true}}
		conn, got := recConn(api)
		conn.inboxAct(inFrame{Req: 1, Kind: c.kind, ID: "x", Allow: true, Text: strings.Repeat("ü", c.max+1)})
		if f := got()[0]; f["ok"] != false || !strings.Contains(f["msg"].(string), "characters") || api.sent() != 0 {
			t.Errorf("%s over the limit: %v, %d calls", c.kind, f, api.sent())
		}
		conn.inboxAct(inFrame{Req: 2, Kind: c.kind, ID: "x", Allow: true, Text: strings.Repeat("ü", c.max)})
		if f := got()[1]; f["ok"] != true || api.sent() != 1 {
			t.Errorf("%s at the limit: %v, %d calls", c.kind, f, api.sent())
		}
	}
}

// TestInboxActWithoutReq: an older client hears failures as err frames.
func TestInboxActWithoutReq(t *testing.T) {
	c, got := recConn(&inboxFake{approve: &pb.ApproveResp{Error: "no such approval"}})
	c.inboxAct(inFrame{Kind: "ask", ID: "a"})
	if f := got(); len(f) != 1 || f[0]["t"] != "err" || f[0]["msg"] != "inbox: no such approval" {
		t.Errorf("frames %v", f)
	}
	c, got = recConn(&inboxFake{approve: &pb.ApproveResp{Ok: true}})
	c.inboxAct(inFrame{Kind: "ask", ID: "a"})
	if f := got(); len(f) != 0 {
		t.Errorf("frames %v after a success, want none", f)
	}
}

// TestInboxActRateLimited: a refused answer hears it with its own req.
func TestInboxActRateLimited(t *testing.T) {
	c, got := recConn(&inboxFake{})
	b, _ := json.Marshal(map[string]any{"t": "inbox_act", "req": 5, "kind": "ask"})
	c.rateLimited(b)
	c.rateLimited([]byte(`{"t":"send"}`))
	f := got()
	if len(f) != 2 || f[0]["t"] != "inbox_result" || f[0]["req"] != 5.0 || f[0]["ok"] != false || f[1]["t"] != "err" {
		t.Errorf("frames %v", f)
	}
}

// TestInboxItemsWhole: a decision reaches the client uncut, a note is cut at
// a character.
func TestInboxItemsWhole(t *testing.T) {
	long := strings.Repeat("ü", maxInboxBody)
	items := inboxItems(&pb.InboxResp{Items: []*pb.InboxItem{
		{Item: &pb.InboxItem_Approval{Approval: &pb.PendingApproval{Id: "a", Tool: "Bash", Summary: "s", InputJson: long}}},
		{Item: &pb.InboxItem_Approval{Approval: &pb.PendingApproval{Id: "q", Kind: "ask", Summary: long, Options: []string{"x", "y"}}}},
		{Item: &pb.InboxItem_GoalPlan{GoalPlan: &pb.GoalItem{Id: "0a1b", Name: "slug", Group: "g", Text: long, Criteria: long, Mode: "yolo", MaxIterations: 7}}},
		{Item: &pb.InboxItem_Notification{Notification: &pb.InboxNotification{Id: "n", Body: "x" + long, Source: "guest"}}},
	}})
	if len(items) != 4 {
		t.Fatalf("%d items, want 4", len(items))
	}
	if it := items[0]; it.Kind != "approval" || it.Input != long {
		t.Errorf("approval %s: input %d bytes, want %d", it.Kind, len(it.Input), len(long))
	}
	if it := items[1]; it.Kind != "ask" || it.Title != long || len(it.Options) != 2 {
		t.Errorf("ask: title %d bytes, options %v", len(it.Title), it.Options)
	}
	if it := items[2]; it.ID != "0a1b" || it.Session != "goal-slug" || it.Title != long || it.Body != long || it.Mode != "yolo" || it.MaxIter != 7 {
		t.Errorf("plan: id %q session %q title %d body %d", it.ID, it.Session, len(it.Title), len(it.Body))
	}
	if s := items[3].Source; s != "guest" {
		t.Errorf("note source %q", s)
	}
	if b := items[3].Body; !utf8.ValidString(b) || len(b) > maxInboxBody+len("…") {
		t.Errorf("note body: %d bytes, valid %v", len(b), utf8.ValidString(b))
	}
}
