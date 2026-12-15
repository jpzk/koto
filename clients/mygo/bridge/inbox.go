package main

// The inbox: what waits for the operator (tool approvals, asks, goal plans)
// and the notifications, as the TUI shows them. One WatchInbox stream per
// socket pushes full "inbox" snapshots; "inbox_act" answers through the
// daemon's existing RPCs (Approve, GoalDecide, InboxDismiss), all
// operator-only on the daemon side.

import (
	"context"
	"log"
	"time"

	"google.golang.org/grpc"

	"koto-protocol/pb"
)

type inboxAPI interface {
	WatchInbox(ctx context.Context, in *pb.InboxReq, opts ...grpc.CallOption) (grpc.ServerStreamingClient[pb.InboxResp], error)
	Approve(ctx context.Context, in *pb.ApproveReq, opts ...grpc.CallOption) (*pb.ApproveResp, error)
	GoalDecide(ctx context.Context, in *pb.GoalDecideReq, opts ...grpc.CallOption) (*pb.GoalResp, error)
	InboxDismiss(ctx context.Context, in *pb.InboxDismissReq, opts ...grpc.CallOption) (*pb.InboxDismissResp, error)
}

// inboxItem is one entry. Kind: approval (a tool call), ask (a decision
// with options), plan (a goal plan to approve), note (a notification).
type inboxItem struct {
	Kind     string   `json:"kind"`
	ID       string   `json:"id"` // approval/ask id, goal name, notification id
	Group    string   `json:"group"`
	Session  string   `json:"session"`
	Title    string   `json:"title"` // tool name, question, goal text, note title
	Body     string   `json:"body,omitempty"`
	Options  []string `json:"options,omitempty"`
	Severity string   `json:"severity,omitempty"` // note: normal | high
	TS       float64  `json:"ts"`
	Deadline float64  `json:"deadline,omitempty"` // approval/ask: denied at
}

type inboxFrame struct {
	T     string      `json:"t"`
	Items []inboxItem `json:"items"`
}

const maxInboxBody = 4000

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func inboxItems(r *pb.InboxResp) []inboxItem {
	out := []inboxItem{}
	for _, it := range r.GetItems() {
		switch {
		case it.GetApproval() != nil:
			a := it.GetApproval()
			i := inboxItem{Kind: "approval", ID: a.GetId(), Group: a.GetGroup(), Session: normSession(a.GetSession()),
				Title: a.GetTool(), Body: clip(a.GetSummary(), maxInboxBody), TS: a.GetCreated(), Deadline: a.GetDeadline()}
			if a.GetKind() == "ask" {
				i.Kind, i.Title, i.Body, i.Options = "ask", clip(a.GetSummary(), maxInboxBody), "", a.GetOptions()
			} else if i.Body == "" {
				i.Body = clip(a.GetInputJson(), maxInboxBody)
			}
			out = append(out, i)
		case it.GetGoalPlan() != nil:
			g := it.GetGoalPlan()
			out = append(out, inboxItem{Kind: "plan", ID: g.GetName(), Group: g.GetGroup(), Session: "goal-" + g.GetName(),
				Title: clip(g.GetText(), maxInboxBody), Body: clip(g.GetCriteria(), maxInboxBody), TS: g.GetUpdatedAt()})
		case it.GetNotification() != nil:
			n := it.GetNotification()
			out = append(out, inboxItem{Kind: "note", ID: n.GetId(), Group: n.GetGroup(), Session: normSession(n.GetSession()),
				Title: n.GetTitle(), Body: clip(n.GetBody(), maxInboxBody), Severity: n.GetSeverity(), TS: n.GetTs()})
		}
	}
	return out
}

// startInbox streams the inbox to this socket until it closes, redialing
// the watch with backoff when it drops.
func (c *conn) startInbox() {
	ia, ok := c.h.api.(inboxAPI)
	if !ok {
		return
	}
	go func() {
		back := time.Second
		for c.ctx.Err() == nil {
			st, err := ia.WatchInbox(c.ctx, &pb.InboxReq{})
			if err == nil {
				for {
					r, err := st.Recv()
					if err != nil {
						break
					}
					back = time.Second
					if c.send(inboxFrame{T: "inbox", Items: inboxItems(r)}) != nil {
						return
					}
				}
			} else {
				log.Printf("ws: WatchInbox: %v", err)
			}
			select {
			case <-c.ctx.Done():
				return
			case <-time.After(back):
			}
			back = min(back*2, 30*time.Second)
		}
	}()
}

// inboxAct answers one item: allow/deny an approval (option picks an ask's
// choice), approve or re-plan a goal plan, dismiss notes (ids).
func (c *conn) inboxAct(f inFrame) {
	ia, ok := c.h.api.(inboxAPI)
	if !ok {
		c.errf("inbox: not supported by this daemon")
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	switch f.Kind {
	case "approval", "ask":
		r, err := ia.Approve(ctx, &pb.ApproveReq{Group: f.Group, Session: f.Session, Id: f.ID,
			Allow: f.Allow, Msg: clip(f.Text, maxInboxBody), Option: f.Option})
		if err == nil && r.GetOk() && r.GetAlreadyAnswered() {
			c.errf("inbox: already answered (" + r.GetDecision() + ")")
			return
		}
		c.result("approve", err, r.GetOk(), r.GetError())
	case "plan":
		r, err := ia.GoalDecide(ctx, &pb.GoalDecideReq{Group: f.Group, Name: f.ID, Allow: f.Allow, Msg: clip(f.Text, maxInboxBody)})
		c.result("goal decide", err, r.GetOk(), r.GetError())
	case "note":
		ids := f.IDs
		if f.ID != "" {
			ids = append(ids, f.ID)
		}
		if len(ids) == 0 || len(ids) > 500 {
			c.errf("inbox: dismiss wants 1..500 ids")
			return
		}
		r, err := ia.InboxDismiss(ctx, &pb.InboxDismissReq{Ids: ids})
		c.result("dismiss", err, r.GetOk(), r.GetError())
	default:
		c.errf("inbox: unknown kind " + f.Kind)
	}
}
