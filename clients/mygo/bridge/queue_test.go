package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

// fakeQueue is a daemon with the Queue RPC. steer, if set, answers Steer.
type fakeQueue struct {
	fakeAPI
	list   []*pb.QueuedPrompt
	err    error
	steer  *pb.SteerResp
	steers []*pb.SendReq
	refuse string // Send's refusal
}

func (f *fakeQueue) Queue(_ context.Context, r *pb.QueueReq, _ ...grpc.CallOption) (*pb.QueueResp, error) {
	f.call("Queue " + r.Group + "/" + r.Session)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return &pb.QueueResp{Ok: true, Prompts: f.list, More: 2}, nil
}

func (f *fakeQueue) Send(ctx context.Context, r *pb.SendReq, o ...grpc.CallOption) (*pb.BaseResp, error) {
	if f.refuse != "" {
		return &pb.BaseResp{Error: f.refuse}, nil
	}
	return f.fakeAPI.Send(ctx, r, o...)
}

func (f *fakeQueue) Steer(_ context.Context, r *pb.SendReq, _ ...grpc.CallOption) (*pb.SteerResp, error) {
	f.steers = append(f.steers, r)
	return f.steer, nil
}

func (f *fakeQueue) set(list ...*pb.QueuedPrompt) {
	f.mu.Lock()
	f.list = list
	f.mu.Unlock()
}

// waitFrames waits until n frames came and returns them.
func waitFrames(t *testing.T, frames func() []map[string]any, n int) []map[string]any {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if f := frames(); len(f) >= n {
			return f
		}
	}
	t.Fatalf("%d frames, want %d: %v", len(frames()), n, frames())
	return nil
}

// texts is a queue frame as one line, "id:text", "*" for one that starts.
func texts(t *testing.T, f map[string]any) string {
	t.Helper()
	if f["t"] != "queue" {
		t.Fatalf("not a queue frame: %v", f)
	}
	var out []string
	for _, x := range f["queue"].([]any) {
		m := x.(map[string]any)
		s := fmt.Sprintf("%v:%v", m["id"], m["text"])
		if m["starting"] == true {
			s = "*" + s
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// The list goes out on sub, on each change and on the sub of the next
// connection, and the msg of a prompt that started names it.
func TestQueueFrames(t *testing.T) {
	img := &pb.QueuedPrompt{Id: "2", Text: "look\n[image: .cs/uploads/img-1-0a.png]", Image: true, Bytes: 40, Ts: 7}
	api := &fakeQueue{fakeAPI: fakeAPI{events: make(chan *pb.Event)}}
	api.set(&pb.QueuedPrompt{Id: "1", Text: "one", Steer: true}, img)
	c, frames := recConn(api)
	c.sub("demo", "side")
	f := waitFrames(t, frames, 1)
	if got := texts(t, f[0]); got != "1:one 2:look" || f[0]["group"] != "demo" || f[0]["session"] != "side" || f[0]["more"] != float64(2) {
		t.Fatalf("on sub: %v", f[0])
	}
	api.set(&pb.QueuedPrompt{Id: "1", Text: "one", Steer: true, Starting: true}, img)
	api.events <- &pb.Event{Event: "queue", Session: "other"}
	api.events <- &pb.Event{Event: "queue", Session: "side"}
	if got := texts(t, waitFrames(t, frames, 2)[1]); got != "*1:one 2:look" {
		t.Fatalf("on start: %s", got)
	}
	api.set(img)
	api.events <- &pb.Event{Event: "prompt", Session: "side", Msg: "one", Ts: 9}
	api.events <- &pb.Event{Event: "queue", Session: "side"}
	f = waitFrames(t, frames, 5)
	if f[2]["t"] != "turn" || f[3]["t"] != "msg" || f[3]["qid"] != "1" || texts(t, f[4]) != "2:look" {
		t.Fatalf("started: %v", f[2:])
	}
	// The next prompt was never listed: its msg names none.
	api.events <- &pb.Event{Event: "prompt", Session: "side", Msg: "x", Ts: 10}
	if f = waitFrames(t, frames, 7); f[6]["t"] != "msg" || f[6]["qid"] != nil {
		t.Fatalf("unlisted: %v", f[6])
	}
	c.stopSub()

	c2, frames2 := recConn(api) // the browser came back
	c2.sub("demo", "side")
	if got := texts(t, waitFrames(t, frames2, 1)[0]); got != "2:look" {
		t.Fatalf("on reconnect: %s", got)
	}
	close(api.events) // the daemon went away: nothing keeps the list true
	f = waitFrames(t, frames2, 3)
	if texts(t, f[1]) != "" || f[2]["t"] != "err" {
		t.Fatalf("stream lost: %v", f)
	}
}

// A daemon without the RPC, and one that refuses it: no list and no error,
// and the chat goes on.
func TestQueueOlderDaemon(t *testing.T) {
	for _, err := range []error{status.Error(codes.Unimplemented, "unknown method Queue"), status.Error(codes.PermissionDenied, "no")} {
		api := &fakeQueue{fakeAPI: fakeAPI{events: make(chan *pb.Event)}, err: err}
		c, frames := recConn(api)
		c.sub("demo", "")
		api.events <- &pb.Event{Event: "prompt", Msg: "hi", Ts: 1}
		f := waitFrames(t, frames, 2)
		if len(f) != 2 || f[0]["t"] != "turn" || f[1]["t"] != "msg" || f[1]["qid"] != nil {
			t.Fatalf("%v: %v", err, f)
		}
		c.stopSub()
	}
}

func TestQueuedCountInGroups(t *testing.T) {
	g := buildGroups(map[string]*pb.GroupInfo{"demo": {Sessions: []string{"side"},
		QueuedSessions: map[string]int32{"": 1, "side": 3, "gone": 4}}}, nil)
	if s := g[0].Sessions; len(s) != 2 || s[0].Queued != 1 || s[1].Queued != 3 {
		t.Fatalf("%+v", s)
	}
}

// handle runs one frame and returns the one frame it was answered with.
func answer(t *testing.T, api daemonAPI, raw string) sentFrame {
	t.Helper()
	c, frames := recConn(api)
	c.handle([]byte(raw))
	f := frames()
	if len(f) != 1 || f[0]["t"] != "sent" {
		t.Fatalf("%s -> %v", raw, f)
	}
	b, _ := json.Marshal(f[0])
	var s sentFrame
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Every message with a req hears how it went. A steer without room in the
// lane is queued, any other refusal is not.
func TestSentAnswers(t *testing.T) {
	api := &fakeQueue{steer: &pb.SteerResp{Ok: true}}
	if s := answer(t, api, `{"t":"send","req":4,"group":"demo","text":"x"}`); !s.OK || s.Req != 4 || s.Queued {
		t.Fatalf("send: %+v", s)
	}
	if s := answer(t, api, `{"t":"send","req":4,"group":"demo","text":"x","image":"!!"}`); s.OK || !strings.Contains(s.Msg, "base64") {
		t.Fatalf("bad image: %+v", s)
	}
	if s := answer(t, api, `{"t":"steer","req":5,"group":"demo","text":"go"}`); !s.OK || s.Queued || len(api.sends) != 1 {
		t.Fatalf("steer: %+v, sends %v", s, api.sends)
	}
	api.steer = &pb.SteerResp{Error: "8 steers pending", Queueable: true}
	if s := answer(t, api, `{"t":"steer","req":6,"group":"demo","session":"s","text":"go"}`); !s.OK || !s.Queued || len(api.sends) != 2 ||
		api.sends[1].Msg != "go" || api.sends[1].Session != "s" {
		t.Fatalf("steer without room: %+v, sends %v", s, api.sends)
	}
	api.refuse = "queue full"
	if s := answer(t, api, `{"t":"steer","req":6,"group":"demo","text":"go"}`); s.OK || s.Msg != "send: queue full" {
		t.Fatalf("no room at all: %+v", s)
	}
	api.steer = &pb.SteerResp{Error: "goal sessions are steered with goal_steer"}
	if s := answer(t, api, `{"t":"steer","req":7,"group":"demo","text":"go"}`); s.OK || s.Queued || s.Msg != "steer: goal sessions are steered with goal_steer" {
		t.Fatalf("goal session: %+v", s)
	}
	c, frames := recConn(api)
	c.rateLimited([]byte(`{"t":"steer","req":8}`))
	if f := frames(); f[0]["t"] != "sent" || f[0]["ok"] != false || f[0]["req"] != float64(8) {
		t.Fatalf("rate limited: %v", f)
	}
}

// Send now names the prompt by id, with its text for a daemon that has no ids.
func TestSendNow(t *testing.T) {
	api := &fakeQueue{steer: &pb.SteerResp{Ok: true}}
	if s := answer(t, api, `{"t":"steer_queued","req":1,"group":"demo","session":"side","id":"a-7","text":"same"}`); !s.OK {
		t.Fatalf("%+v", s)
	}
	if r := api.steers[0]; !r.Queued || r.QueueId != "a-7" || r.Msg != "same" || r.Group != "demo" || r.Session != "side" {
		t.Fatalf("SendReq %v", r)
	}
	// Without an id or a text the daemon would take the latest prompt.
	for _, raw := range []string{`{"t":"steer_queued","req":1,"group":"demo","text":"same"}`, `{"t":"steer_queued","req":1,"group":"demo","id":"a-7"}`} {
		if s := answer(t, api, raw); s.OK || len(api.steers) != 1 {
			t.Fatalf("%s: %+v, steers %v", raw, s, api.steers)
		}
	}
	api.steer = &pb.SteerResp{Error: "no queued prompt"}
	if s := answer(t, api, `{"t":"steer_queued","req":2,"group":"demo","id":"a-7","text":"same"}`); s.OK || s.Msg != "send now: no queued prompt" {
		t.Fatalf("%+v", s)
	}
}
