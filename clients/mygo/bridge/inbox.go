package main

// The inbox: what waits for the operator (tool approvals, asks, goal plans)
// and the notifications, as the TUI shows them. One WatchInbox stream per
// socket pushes full "inbox" snapshots; "inbox_act" answers through the
// daemon's existing RPCs (Approve, GoalDecide, InboxDismiss), all
// operator-only on the daemon side, and "inbox_result" says how it went.

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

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
	ID       string   `json:"id"` // approval/ask id, goal id, notification id
	Group    string   `json:"group"`
	Session  string   `json:"session"`
	Title    string   `json:"title"` // tool name, question, goal text, note title
	Body     string   `json:"body,omitempty"`
	Input    string   `json:"input,omitempty"` // approval: the tool input, all the daemon holds of it (64 KiB)
	Options  []string `json:"options,omitempty"`
	Severity string   `json:"severity,omitempty"` // note: normal | high
	TS       float64  `json:"ts"`
	Deadline float64  `json:"deadline,omitempty"` // approval/ask: denied at
	// A note's Source is who raised it: guest (the group's own agent),
	// daemon, or "" where the daemon does not know. A plan's Mode and
	// MaxIter are the goal's permission mode and iteration cap.
	Source  string `json:"source,omitempty"`
	Mode    string `json:"mode,omitempty"`
	MaxIter int    `json:"max_iter,omitempty"`
}

type inboxFrame struct {
	T     string      `json:"t"`
	Items []inboxItem `json:"items"`
}

// maxInboxBody bounds a note's text. What waits for a decision is not cut:
// the operator has to see all of it, and the daemon bounds it already.
const maxInboxBody = 4000

// clip cuts s to n bytes, never inside a character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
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
				Title: a.GetTool(), Body: a.GetSummary(), Input: a.GetInputJson(), TS: a.GetCreated(), Deadline: a.GetDeadline()}
			if a.GetKind() == "ask" {
				i.Kind, i.Title, i.Body, i.Input, i.Options = "ask", a.GetSummary(), "", "", a.GetOptions()
			}
			out = append(out, i)
		case it.GetGoalPlan() != nil:
			g := it.GetGoalPlan()
			// Answered by id, not by name: a later goal can take the name,
			// and an answer to this plan must not reach that one.
			slug := g.GetName()
			if slug == "" {
				slug = g.GetId()
			}
			out = append(out, inboxItem{Kind: "plan", ID: g.GetId(), Group: g.GetGroup(), Session: "goal-" + slug,
				Title: g.GetText(), Body: g.GetCriteria(), TS: g.GetUpdatedAt(), Mode: g.GetMode(), MaxIter: int(g.GetMaxIterations())})
		case it.GetNotification() != nil:
			n := it.GetNotification()
			out = append(out, inboxItem{Kind: "note", ID: n.GetId(), Group: n.GetGroup(), Session: normSession(n.GetSession()),
				Title: n.GetTitle(), Body: clip(n.GetBody(), maxInboxBody), Severity: n.GetSeverity(), TS: n.GetTs(), Source: n.GetSource()})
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
// choice), approve or re-plan a goal plan, dismiss notes (ids). The outcome
// goes back as an inbox_result with the frame's req, so the client can tell
// which card it is about; a client that sent no req gets an err frame.
func (c *conn) inboxAct(f inFrame) {
	r := c.inboxAnswer(f)
	r.T, r.Req = "inbox_result", f.Req
	if f.Req != 0 {
		_ = c.send(r)
		return
	}
	switch {
	case r.Decision != "":
		c.errf("inbox: already answered (" + r.Decision + ")")
	case !r.OK:
		c.errf("inbox: " + r.Msg)
	}
}

// inboxResult is the outcome of an inbox_act. Decision is set when an
// earlier answer stands instead: allow, deny, timeout, replan, cancel.
type inboxResult struct {
	T        string `json:"t"`
	Req      int    `json:"req"`
	OK       bool   `json:"ok"`
	Msg      string `json:"msg,omitempty"`
	Decision string `json:"decision,omitempty"`
}

// The daemon cuts longer texts without a word, so they are refused here:
// maxAnswer is approvals.go's limit, maxPlanNote goalSteerTextMax. Runes.
const (
	maxAnswer   = 2000
	maxPlanNote = 1000
)

func (c *conn) inboxAnswer(f inFrame) inboxResult {
	fail := func(msg string) inboxResult { return inboxResult{Msg: msg} }
	outcome := func(err error, ok bool, msg string) inboxResult {
		switch {
		case err != nil:
			return fail(err.Error())
		case !ok:
			return fail(msg)
		}
		return inboxResult{OK: true}
	}
	ia, ok := c.h.api.(inboxAPI)
	if !ok {
		return fail("not supported by this daemon")
	}
	limit := maxAnswer
	if f.Kind == "plan" {
		limit = maxPlanNote
	}
	if n := utf8.RuneCountInString(f.Text); n > limit {
		return fail(fmt.Sprintf("the text has %d characters, the daemon takes %d", n, limit))
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	switch f.Kind {
	case "approval", "ask":
		r, err := ia.Approve(ctx, &pb.ApproveReq{Group: f.Group, Session: f.Session, Id: f.ID,
			Allow: f.Allow, Msg: f.Text, Option: f.Option})
		if err == nil && r.GetOk() && r.GetAlreadyAnswered() {
			return inboxResult{Decision: r.GetDecision()}
		}
		return outcome(err, r.GetOk(), r.GetError())
	case "plan":
		// The daemon reads an empty name as "the only plan that waits".
		if f.ID == "" {
			return fail("the plan has no id")
		}
		r, err := ia.GoalDecide(ctx, &pb.GoalDecideReq{Group: f.Group, Name: f.ID, Allow: f.Allow, Msg: f.Text})
		if err == nil && !r.GetOk() {
			if d := planDecision(r.GetError()); d != "" {
				return inboxResult{Decision: d}
			}
		}
		return outcome(err, r.GetOk(), r.GetError())
	case "note":
		ids := f.IDs
		if f.ID != "" {
			ids = append(ids, f.ID)
		}
		if len(ids) == 0 || len(ids) > 500 {
			return fail("dismiss wants 1..500 ids")
		}
		r, err := ia.InboxDismiss(ctx, &pb.InboxDismissReq{Ids: ids})
		return outcome(err, r.GetOk(), r.GetError())
	}
	return fail("unknown kind " + f.Kind)
}

// planDecision reads what became of a plan from the daemon's refusal, "goal
// <id> is <status>": it has no "already answered" for plans.
func planDecision(msg string) string {
	if !strings.HasPrefix(msg, "goal ") {
		return ""
	}
	for status, d := range map[string]string{" is running": "allow", " is planning": "replan", " is cancelled": "cancel"} {
		if strings.HasSuffix(msg, status) {
			return d
		}
	}
	return ""
}
