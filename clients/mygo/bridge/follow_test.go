package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"koto-protocol/pb"
)

// pagedAPI is a daemon whose streams and histories the test gives.
type pagedAPI struct {
	*fakeAPI
	mu      sync.Mutex
	streams []chan *pb.Event
	reqs    []*pb.HistoryReq
	history func(*pb.HistoryReq) (*pb.HistoryResp, error)
}

func (p *pagedAPI) SubscribeGroup(ctx context.Context, _ *pb.SubscribeReq, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.Event], error) {
	ch := make(chan *pb.Event)
	p.mu.Lock()
	p.streams = append(p.streams, ch)
	p.mu.Unlock()
	return &fakeStream[pb.Event]{ctx: ctx, ch: ch}, nil
}

func (p *pagedAPI) History(_ context.Context, r *pb.HistoryReq, _ ...grpc.CallOption) (*pb.HistoryResp, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, r)
	p.mu.Unlock()
	return p.history(r)
}

func (p *pagedAPI) stream(t *testing.T, n int) chan *pb.Event {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		p.mu.Lock()
		if len(p.streams) > n {
			defer p.mu.Unlock()
			return p.streams[n]
		}
		p.mu.Unlock()
	}
	t.Fatalf("no stream %d", n)
	return nil
}

func quickFollow(t *testing.T) {
	a, b := followMin, followMax
	followMin, followMax = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { followMin, followMax = a, b })
}

// only are the frames of these kinds.
func only(fs []map[string]any, kinds ...string) (out []map[string]any) {
	for _, f := range fs {
		for _, k := range kinds {
			if f["t"] == k {
				out = append(out, f)
			}
		}
	}
	return
}

func waitKinds(t *testing.T, frames func() []map[string]any, n int, kinds ...string) []map[string]any {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if f := only(frames(), kinds...); len(f) >= n {
			return f
		}
	}
	t.Fatalf("want %d of %v, got %v", n, kinds, frames())
	return nil
}

// TestFollow: the history is one frame with each message once and whole, a
// send does not wait for it, and the live events go on where it ends.
func TestFollow(t *testing.T) {
	answer := make(chan struct{})
	api := &pagedAPI{fakeAPI: &fakeAPI{}}
	api.history = func(*pb.HistoryReq) (*pb.HistoryResp, error) {
		<-answer
		return &pb.HistoryResp{Ok: true, Events: []*pb.Event{
			{Event: "prompt", Ts: 10, Msg: "look"},
			{Event: "done", Ts: 10, Text: "[image: .cs/uploads/img-1-ab.png]"},
			{Event: "done", Ts: 11, Text: "elsewhere", Session: "side"},
			{Event: "tool", Ts: 13, Name: "bash", Input: "ls"},
			{Event: "tool_result_done", Ts: 13, Body: "a\nb"},
			{Event: "done", Ts: 14, Text: "one"},
			{Event: "done", Ts: 14, Text: "two"},
		}}, nil
	}
	c, frames := recConn(api)
	c.handle([]byte(`{"t":"sub","group":"demo","session":"","hold":true}`))
	c.handle([]byte(`{"t":"history","group":"demo","session":"","batch":true}`))
	st := api.stream(t, 0)
	for _, ev := range []*pb.Event{
		{Event: "stream", Text: "tw"},
		{Event: "done", Ts: 14, Text: "two"}, // the history has it
		{Event: "done", Ts: 14, Text: "three"},
		{Event: "stream", Text: "fo"},
		{Event: "stream", Text: "foo"}, // the one before is held by now
	} {
		st <- ev
	}
	c.handle([]byte(`{"t":"send","group":"demo","session":"","text":"x"}`))
	if len(api.sends) != 1 {
		t.Fatal("the send waits for the history")
	}
	if f := only(frames(), "msg", "delta", "history"); len(f) != 0 {
		t.Fatalf("before the history: %v", f)
	}
	close(answer)
	f := waitKinds(t, frames, 4, "msg", "delta", "history")
	if f[0]["t"] != "history" {
		t.Fatalf("first %v", f[0])
	}
	evs := f[0]["events"].([]any)
	at := func(i int) map[string]any { return evs[i].(map[string]any) }
	if len(evs) != 3 || at(0)["image_mime"] != "image/png" || at(1)["out"] != "a\nb" || at(2)["text"] != "one\ntwo" {
		t.Fatalf("history %v", evs)
	}
	if f[1]["id"] != at(2)["id"] || f[1]["text"] != "\nthree" || f[2]["id"] != at(2)["id"] || f[2]["text"] != "\nfo" || f[3]["text"] != "o" {
		t.Fatalf("live %v", f[1:])
	}
	c.stopSub()
	if len(api.reqs) != 1 || api.reqs[0].Session == nil {
		t.Fatalf("requests %v", api.reqs)
	}
}

// TestFollowGoesOn: a stream that ends is begun again with its history, and a
// history that fails is said once and asked for again.
func TestFollowGoesOn(t *testing.T) {
	quickFollow(t)
	var mu sync.Mutex
	n := 0
	api := &pagedAPI{fakeAPI: &fakeAPI{}}
	api.history = func(*pb.HistoryReq) (*pb.HistoryResp, error) {
		mu.Lock()
		defer mu.Unlock()
		if n++; n <= 3 {
			return nil, errors.New("no daemon")
		}
		return &pb.HistoryResp{Ok: true, Events: []*pb.Event{{Event: "prompt", Ts: 1, Msg: "hi"}}}, nil
	}
	c, frames := recConn(api)
	c.follow("demo", "", false, 0)
	f := waitKinds(t, frames, 2, "history")
	if f[0]["msg"] != "history: no daemon" || f[1]["msg"] != nil || len(f[1]["events"].([]any)) != 1 {
		t.Fatalf("histories %v", f)
	}
	close(api.stream(t, 3)) // the daemon drops a subscriber that fell behind
	st := api.stream(t, 4)
	waitKinds(t, frames, 3, "history")
	st <- &pb.Event{Event: "done", Ts: 2, Text: "back"}
	if m := waitKinds(t, frames, 1, "delta"); m[0]["text"] != "back" {
		t.Fatalf("after the loss %v", m)
	}
	if e := only(frames(), "err"); len(e) != 0 {
		t.Fatalf("errors %v", e)
	}
	c.stopSub()
}

// TestOlderPieces: pieces read one after the other have every line once, also
// of a turn longer than a page.
func TestOlderPieces(t *testing.T) {
	var all []*pb.Event
	var want []string
	line := func(s string, ts float64) {
		all = append(all, &pb.Event{Event: "done", Ts: ts, Text: s})
		want = append(want, s)
	}
	for turn := range 4 {
		all = append(all, &pb.Event{Event: "prompt", Ts: float64(100 * turn), Msg: "q"})
		want = append(want, "q")
		for i := range 23 {
			line(strings.Repeat("x", turn+1)+string(rune('a'+i)), float64(100*turn+1+i/6))
		}
	}
	all[0].Ts = 0.5
	const page = 9
	api := &pagedAPI{fakeAPI: &fakeAPI{}}
	api.history = func(r *pb.HistoryReq) (*pb.HistoryResp, error) {
		evs := all
		for r.Before > 0 && len(evs) > 0 && evs[len(evs)-1].Ts >= r.Before {
			evs = evs[:len(evs)-1]
		}
		more := len(evs) > page
		if more {
			evs = evs[len(evs)-page:]
		}
		return &pb.HistoryResp{Ok: true, Events: evs, More: more}, nil
	}
	c, _ := recConn(api)
	var got []string
	before := 0.0
	for range 40 {
		fr, _, _, err := c.historyPiece(context.Background(), "demo", "", before)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, e := range fr.Events {
			lines = append(lines, strings.Split(e.(msgFrame).Text, "\n")...)
		}
		got = append(lines, got...)
		if before = fr.Older; before == 0 {
			break
		}
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("lines\n%v\nwant\n%v", got, want)
	}
}

// TestNoShell: without a terminal the client hears so, and an open ends.
func TestNoShell(t *testing.T) {
	c, frames := recConn(&fakeAPI{})
	c.list()
	c.handle([]byte(`{"t":"sh_open","group":"demo","session":"koto-shell","cols":80,"rows":24}`))
	c.handle([]byte(`{"t":"sh_in","data":"YQ=="}`))
	f := frames()
	if f[0]["no_shell"] != true || len(only(f, "sh_end")) != 1 || len(only(f, "err")) != 0 {
		t.Fatalf("frames %v", f)
	}
}
