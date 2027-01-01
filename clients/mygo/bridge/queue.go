package main

// queue.go: the prompts that wait in the open session. The daemon says with
// a "queue" event on the group's stream that the list changed, and the Queue
// RPC has it. Both are read by the subscription's own goroutine (pump), so a
// "queue" frame never overtakes the "msg" of a prompt that started.
//
// Here too: the outcome of a send, a steer and a "send now" goes back with
// the frame's req, so that the client can put a refused text back in its box.

import (
	"context"
	"encoding/base64"
	"log"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

type queueAPI interface {
	Queue(ctx context.Context, in *pb.QueueReq, opts ...grpc.CallOption) (*pb.QueueResp, error)
}

// queuedOut is a waiting prompt. Cut: the text is only the first part of
// Bytes. Starting: its turn has begun, its msg comes next.
type queuedOut struct {
	ID       string  `json:"id"`
	Text     string  `json:"text"`
	Cut      bool    `json:"cut,omitempty"`
	Bytes    int64   `json:"bytes,omitempty"`
	Ts       float64 `json:"ts,omitempty"`
	Steer    bool    `json:"steer,omitempty"`
	Image    bool    `json:"image,omitempty"`
	Video    bool    `json:"video,omitempty"`
	By       string  `json:"by,omitempty"`
	Starting bool    `json:"starting,omitempty"`
}

// queueFrame is a session's whole list, in the order the prompts run. More
// wait past the ones listed.
type queueFrame struct {
	T       string      `json:"t"`
	Group   string      `json:"group"`
	Session string      `json:"session"`
	Queue   []queuedOut `json:"queue"`
	More    int32       `json:"more,omitempty"`
}

// queueFeed sends one subscription its session's list. It belongs to pump.
type queueFeed struct {
	c              *conn
	group, session string
	starting       string // the id of the prompt whose msg comes next
	shown          bool   // the client has a list that is not empty
}

// refresh reads the list and sends it. A daemon without the RPC, or a role
// that may not read the session, gives no list and no error.
func (q *queueFeed) refresh(ctx context.Context) error {
	api, ok := q.c.h.api.(queueAPI)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	r, err := api.Queue(ctx, &pb.QueueReq{Group: q.group, Session: q.session})
	if err != nil || !r.GetOk() {
		if c := status.Code(err); c != codes.Unimplemented && c != codes.PermissionDenied && ctx.Err() == nil {
			log.Printf("ws: Queue %s: %v %s", q.group, err, r.GetError())
		}
		return nil
	}
	f := queueFrame{T: "queue", Group: q.group, Session: q.session, Queue: []queuedOut{}, More: r.GetMore()}
	q.starting = ""
	for _, p := range r.GetPrompts() {
		text, video := queuedText(p)
		f.Queue = append(f.Queue, queuedOut{ID: p.GetId(), Text: text, Cut: p.GetTruncated(), Bytes: p.GetBytes(),
			Ts: p.GetTs(), Steer: p.GetSteer(), Image: p.GetImage() && !video, Video: video, By: p.GetBy(), Starting: p.GetStarting()})
		if p.GetStarting() {
			q.starting = p.GetId()
		}
	}
	q.shown = len(f.Queue) > 0
	return q.c.send(f)
}

// mark names the waiting prompt that a live user msg was, so that the client
// takes it off its list in the same step.
func (q *queueFeed) mark(ev *pb.Event, frames []any) {
	if ev.GetEvent() != "prompt" || q.starting == "" {
		return
	}
	for i, f := range frames {
		if m, ok := f.(msgFrame); ok && m.Role == "user" {
			m.QID = q.starting
			frames[i] = m
		}
	}
	q.starting = ""
}

// lost takes the list away: the stream that kept it true is gone.
func (q *queueFeed) lost() {
	if q.shown {
		_ = q.c.send(queueFrame{T: "queue", Group: q.group, Session: q.session, Queue: []queuedOut{}})
	}
}

// queuedText is the prompt without the line the daemon adds for its image or
// video, and says whether it was a video.
func queuedText(p *pb.QueuedPrompt) (text string, video bool) {
	s := p.GetText()
	i := strings.LastIndex(s, "\n") + 1
	switch {
	case !p.GetImage():
		return s, false
	case sentVideoLine(s[i:]):
		return strings.TrimSuffix(s[:i], "\n"), true
	case promptImageMime(s) == "":
		return s, false
	}
	return strings.TrimSuffix(s[:strings.LastIndex(s, "[image: ")], "\n"), false
}

// ---- send, steer, send now ----

// sentFrame answers a send, steer or steer_queued frame that had a req.
// Queued: the text could not steer and waits in the queue instead.
type sentFrame struct {
	T      string `json:"t"`
	Req    int    `json:"req"`
	OK     bool   `json:"ok"`
	Msg    string `json:"msg,omitempty"`
	Queued bool   `json:"queued,omitempty"`
}

// sent reports how it went; why is empty when it went. Without a req only a
// failure is told, as an err frame.
func (c *conn) sent(f inFrame, why string, queued bool) {
	switch {
	case f.Req != 0:
		if why != "" {
			op, _, _ := strings.Cut(why, ":")
			c.logErr(op, nil)
		}
		_ = c.send(sentFrame{T: "sent", Req: f.Req, OK: why == "", Msg: why, Queued: queued})
	case why != "":
		c.errf(why)
	}
}

func outcome(op string, err error, ok bool, msg string) string {
	switch {
	case err != nil:
		return op + ": " + err.Error()
	case !ok:
		return op + ": " + msg
	}
	return ""
}

func (c *conn) sendMsg(f inFrame) {
	req := &pb.SendReq{Group: f.Group, Session: f.Session, Msg: f.Text}
	if f.Image != "" {
		img, err := base64.StdEncoding.DecodeString(f.Image)
		if err != nil {
			c.sent(f, "send: image is not valid base64", false)
			return
		}
		if !strings.HasPrefix(f.ImageMime, "image/") {
			c.sent(f, "send: image_mime must be image/*", false)
			return
		}
		req.Image, req.ImageMime = img, f.ImageMime
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := c.h.api.Send(ctx, req)
	c.sent(f, outcome("send", err, r.GetOk(), r.GetError()), false)
}

// steer redirects the running turn. A steer that is refused only for want of
// room in the steer lane is sent as a prompt, which waits.
func (c *conn) steer(f inFrame) {
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := c.h.api.Steer(ctx, &pb.SendReq{Group: f.Group, Session: f.Session, Msg: f.Text})
	if err == nil && !r.GetOk() && r.GetQueueable() {
		s, err := c.h.api.Send(ctx, &pb.SendReq{Group: f.Group, Session: f.Session, Msg: f.Text})
		c.sent(f, outcome("send", err, s.GetOk(), s.GetError()), true)
		return
	}
	c.sent(f, outcome("steer", err, r.GetOk(), r.GetError()), false)
}

// steerQueued sends a waiting prompt now. The id says which; the text rides
// along because a daemon that knows no ids goes by it, and must not take
// another prompt.
func (c *conn) steerQueued(f inFrame) {
	if f.ID == "" || f.Text == "" {
		c.sent(f, "send now: which prompt?", false)
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := c.h.api.Steer(ctx, &pb.SendReq{Group: f.Group, Session: f.Session, Msg: f.Text, Queued: true, QueueId: f.ID})
	c.sent(f, outcome("send now", err, r.GetOk(), r.GetError()), false)
}
