package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"google.golang.org/grpc"

	"koto-protocol/pb"
)

// follow.go: a session as the client shows it. Its recent transcript goes out
// in one frame, each message once and whole, as koto-tui shows a page; then
// what happens, from where the transcript ends. A stream that ends (the daemon
// restarts, or drops a subscriber that fell behind) is begun again.

// historyFrame is a piece of a session's transcript. Before is the request's;
// Older asks for the piece before this one, 0: there is none. Msg says why the
// transcript did not come.
type historyFrame struct {
	T       string  `json:"t"`
	Group   string  `json:"group"`
	Session string  `json:"session"`
	Before  float64 `json:"before,omitempty"`
	Older   float64 `json:"older,omitempty"`
	Events  []any   `json:"events"`
	Msg     string  `json:"msg,omitempty"`
}

// historyPage is how many events, mostly lines, one piece has.
const historyPage = 500

// historyRecv: the daemon bounds a page to 8 MiB of text, and grpc's own limit
// is 4 MiB.
var historyRecv = grpc.MaxCallRecvMsgSize(32 << 20)

// Between tries of a session's stream; swapped in tests.
var followMin, followMax = time.Second, 15 * time.Second

// followFrame is raw, if it is a sub that follow serves.
func followFrame(raw []byte) (f inFrame, ok bool) {
	return f, json.Unmarshal(raw, &f) == nil && f.T == "sub" && f.Hold
}

// follow makes (group, session) the socket's subscription, after wait. It does
// not hold up the socket's other frames: a message sent meanwhile is in the
// history, which is asked for once the stream is there.
func (c *conn) follow(group, session string, grow bool, wait time.Duration) {
	c.stopSub()
	ctx, cancel := context.WithCancel(c.ctx)
	c.mu.Lock()
	c.subCan = cancel
	c.mu.Unlock()
	if c.h.activity != nil {
		c.startStats(ctx, group, session)
	}
	go func() {
		said, next := false, followMin
		for {
			if wait > 0 {
				select {
				case <-time.After(wait):
				case <-ctx.Done():
					return
				}
			}
			began := time.Now()
			shown, err := c.followOnce(ctx, group, session, grow)
			if ctx.Err() != nil || errors.Is(err, errUnsent) {
				return
			}
			c.logErr("stream", err)
			switch {
			case shown:
				said = false
				if time.Since(began) > time.Minute {
					next = followMin
				}
			case !said: // once, not with every try
				said = true
				_ = c.send(historyFrame{T: "history", Group: group, Session: session, Events: []any{}, Msg: "history: " + err.Error()})
			}
			wait, next = next, min(2*next, followMax)
		}
	}()
}

// errUnsent: the browser is gone.
var errUnsent = errors.New("not sent")

// followOnce follows the session until its stream ends; shown: the history
// went out.
func (c *conn) followOnce(ctx context.Context, group, session string, grow bool) (shown bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	late := time.AfterFunc(rpcTimeout, cancel)
	st, err := c.h.api.SubscribeGroup(ctx, &pb.SubscribeReq{Group: group})
	if err == nil {
		// Headers come once the subscriber is registered: from here on
		// nothing is missed.
		_, err = st.Header()
	}
	if !late.Stop() {
		return false, context.DeadlineExceeded
	}
	if err != nil {
		return false, err
	}
	l := &liveFeed{c: c, q: &queueFeed{c: c, group: group, session: session}}
	if l.q.refresh(ctx) != nil {
		return false, errUnsent
	}
	ended := make(chan error, 1)
	go func() { ended <- l.pump(ctx, st) }()

	fr, evs, tr, err := c.historyPiece(ctx, group, session, 0)
	if err == nil {
		tr.grow = grow
		err = l.begin(fr, evs, tr)
	}
	if err != nil {
		cancel()
		<-ended
		l.q.lost()
		return false, err
	}
	err = <-ended
	if ctx.Err() == nil {
		l.q.lost()
	}
	return true, err
}

// historyBefore answers a request for older messages, one at a time.
func (c *conn) historyBefore(f inFrame) {
	c.older.Lock()
	defer c.older.Unlock()
	fr, _, _, err := c.historyPiece(c.ctx, f.Group, f.Session, f.Before)
	if err != nil {
		c.logErr("history", err)
		fr = historyFrame{T: "history", Group: f.Group, Session: f.Session, Before: f.Before, Events: []any{}, Msg: "history: " + err.Error()}
	}
	_ = c.send(fr)
}

// historyPiece is the newest piece before a time, with its events and the
// translator as it is after them.
func (c *conn) historyPiece(ctx context.Context, group, session string, before float64) (historyFrame, []*pb.Event, *translator, error) {
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	r, err := c.h.api.History(ctx, &pb.HistoryReq{Group: group, Session: &session, Limit: historyPage, Before: before}, historyRecv)
	if err == nil && !r.GetOk() {
		err = errors.New(r.GetError())
	}
	if err != nil {
		return historyFrame{}, nil, nil, err
	}
	var evs []*pb.Event
	for _, ev := range r.GetEvents() { // a daemon from before HistoryReq.session sends all
		if normSession(ev.GetSession()) == session {
			evs = append(evs, ev)
		}
	}
	older := 0.0
	if r.GetMore() {
		if len(evs) > 0 {
			evs, older = wholeTurns(evs)
		} else if all := r.GetEvents(); len(all) > 0 {
			older = all[0].GetTs()
		}
	}
	frames, tr := finalFrames(group, session, evs)
	return historyFrame{T: "history", Group: group, Session: session, Before: before, Older: older, Events: frames}, evs, tr, nil
}

// wholeTurns leaves out the start of a page that was cut anywhere, which comes
// whole with the page before older. The lines of a reply have one time, and a
// page ends before a time: cut inside them, the rest would never come.
func wholeTurns(evs []*pb.Event) (rest []*pb.Event, older float64) {
	for i, ev := range evs[:(len(evs)+1)/2] {
		if ev.GetEvent() == "prompt" {
			return evs[i:], ev.GetTs()
		}
	}
	for i, ev := range evs { // one long turn
		if ev.GetTs() > evs[0].GetTs() {
			return evs[i:], ev.GetTs()
		}
	}
	return evs, evs[0].GetTs()
}

// finalFrames are the frames of a session's events without the steps between:
// an id keeps its first place and its last content.
func finalFrames(group, session string, evs []*pb.Event) ([]any, *translator) {
	tr := &translator{group: group, session: session}
	out, at := []any{}, map[string]int{}
	add := func(frames []any) {
		for _, fr := range frames {
			id := ""
			switch f := fr.(type) {
			case msgFrame:
				id = f.ID
			case toolFrame:
				id = f.ID
			default:
				continue
			}
			if i, ok := at[id]; ok {
				out[i] = fr
				continue
			}
			at[id] = len(out)
			out = append(out, fr)
		}
	}
	for _, ev := range evs {
		add(tr.apply(ev))
	}
	last := *tr // tr goes on with the reply where it is
	add(last.flushSegment())
	return out, tr
}

// liveFeed is the live events of a session. They wait until begin.
type liveFeed struct {
	c *conn
	q *queueFeed

	mu   sync.Mutex
	tr   *translator // nil: they wait
	held []*pb.Event
}

func (l *liveFeed) pump(ctx context.Context, st grpc.ServerStreamingClient[pb.Event]) error {
	for {
		ev, err := st.Recv()
		if err != nil {
			return err
		}
		if normSession(ev.GetSession()) != l.q.session {
			continue
		}
		if ev.GetEvent() == "queue" {
			if l.q.refresh(ctx) != nil {
				return errUnsent
			}
			continue
		}
		l.mu.Lock()
		if l.tr == nil {
			l.held = append(l.held, ev)
		} else {
			err = l.pass(ev)
		}
		l.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

func (l *liveFeed) pass(ev *pb.Event) error {
	frames := l.tr.apply(ev)
	l.q.mark(ev, frames)
	for _, f := range frames {
		if l.c.send(f) != nil {
			return errUnsent
		}
	}
	if ev.GetEvent() == "turn_end" {
		l.c.usage(l.q.group, l.q.session)
	}
	return nil
}

// begin sends the history and lets the events that waited go, without those
// that the history has.
func (l *liveFeed) begin(fr historyFrame, evs []*pb.Event, tr *translator) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.c.send(fr) != nil {
		return errUnsent
	}
	tr.live = true
	n := overlap(evs, l.held)
	state := ""
	for _, ev := range l.held[:n] {
		switch ev.GetEvent() {
		case "prompt":
			state = "running"
		case "turn_end":
			state = "idle"
		}
	}
	if state != "" && l.c.send(turnFrame{T: "turn", Group: fr.Group, Session: fr.Session, State: state}) != nil {
		return errUnsent
	}
	l.tr = tr
	for _, ev := range l.held[n:] {
		if err := l.pass(ev); err != nil {
			return err
		}
	}
	l.held = nil
	return nil
}

// lasting reports whether a history has such events too.
func lasting(ev *pb.Event) bool {
	switch ev.GetEvent() {
	case "prompt", "done", "response", "tool", "tool_result_done", "err":
		return true
	}
	return false
}

// overlap is how many of the first held events the history ends with. Their
// times do not tell: a line has the time of its reply.
func overlap(past, held []*pb.Event) int {
	var p, h []*pb.Event
	var at []int
	for _, ev := range past {
		if lasting(ev) {
			p = append(p, ev)
		}
	}
	for i, ev := range held {
		if lasting(ev) {
			h, at = append(h, ev), append(at, i)
		}
	}
	same := func(a, b *pb.Event) bool {
		return a.GetEvent() == b.GetEvent() && a.GetText() == b.GetText() && a.GetMsg() == b.GetMsg() &&
			a.GetName() == b.GetName() && a.GetInput() == b.GetInput() && a.GetBody() == b.GetBody()
	}
next:
	for n := min(len(p), len(h)); n > 0; n-- {
		for i, ev := range p[len(p)-n:] {
			if !same(ev, h[i]) {
				continue next
			}
		}
		return at[n-1] + 1
	}
	return 0
}
