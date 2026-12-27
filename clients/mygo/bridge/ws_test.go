package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/structpb"
	"koto-protocol/pb"
)

// fakeStream is a server stream fed from a channel; closing ch ends it.
type fakeStream[T any] struct {
	grpc.ClientStream
	ctx context.Context
	ch  chan *T
}

// Header: the real daemon sends headers once the subscriber is registered.
func (s *fakeStream[T]) Header() (metadata.MD, error) { return metadata.MD{}, nil }

func (s *fakeStream[T]) Recv() (*T, error) {
	select {
	case v, ok := <-s.ch:
		if !ok {
			return nil, io.EOF
		}
		return v, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

type fakeAPI struct {
	mu     sync.Mutex
	calls  []string
	sends  []*pb.SendReq
	events chan *pb.Event
	metric map[string]any
}

func (f *fakeAPI) call(n string) {
	f.mu.Lock()
	f.calls = append(f.calls, n)
	f.mu.Unlock()
}

func (f *fakeAPI) List(context.Context, *pb.ListReq, ...grpc.CallOption) (*pb.ListResp, error) {
	f.call("List")
	return &pb.ListResp{Ok: true, Groups: map[string]*pb.GroupInfo{
		"demo": {Running: true, Model: "claude-opus-5", Effort: "high", Sessions: []string{"side"},
			Jobs: []*pb.JobInfo{{Id: "j1", Session: "side", Status: "running", Cmd: "make"}}},
	}}, nil
}

func (f *fakeAPI) WatchState(ctx context.Context, _ *pb.WatchReq, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.StateFrame], error) {
	f.call("WatchState")
	return &fakeStream[pb.StateFrame]{ctx: ctx, ch: make(chan *pb.StateFrame)}, nil
}

func (f *fakeAPI) GoalList(context.Context, *pb.GoalListReq, ...grpc.CallOption) (*pb.GoalListResp, error) {
	f.call("GoalList")
	return &pb.GoalListResp{Ok: true, Goals: []*pb.GoalItem{
		{Group: "demo", Name: "g1", Status: "running", Iteration: 2, MaxIterations: 5, OriginSession: "side"},
	}}, nil
}

func (f *fakeAPI) SubscribeGroup(ctx context.Context, _ *pb.SubscribeReq, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.Event], error) {
	f.call("SubscribeGroup")
	return &fakeStream[pb.Event]{ctx: ctx, ch: f.events}, nil
}

func (f *fakeAPI) History(context.Context, *pb.HistoryReq, ...grpc.CallOption) (*pb.HistoryResp, error) {
	f.call("History")
	return &pb.HistoryResp{Ok: true, Events: []*pb.Event{
		{Event: "prompt", Ts: 10, Msg: "hi"},
		{Event: "prompt", Ts: 11, Msg: "other session", Session: "side"},
		{Event: "done", Ts: 12, Text: "hello"},
	}}, nil
}

func (f *fakeAPI) Send(_ context.Context, r *pb.SendReq, _ ...grpc.CallOption) (*pb.BaseResp, error) {
	f.call("Send")
	f.mu.Lock()
	f.sends = append(f.sends, r)
	f.mu.Unlock()
	return &pb.BaseResp{Ok: true}, nil
}

func (f *fakeAPI) Steer(context.Context, *pb.SendReq, ...grpc.CallOption) (*pb.SteerResp, error) {
	f.call("Steer")
	return &pb.SteerResp{Ok: true}, nil
}

func (f *fakeAPI) Interrupt(context.Context, *pb.GroupReq, ...grpc.CallOption) (*pb.BaseResp, error) {
	f.call("Interrupt")
	return &pb.BaseResp{Ok: false, Error: "idle"}, nil
}

func (f *fakeAPI) Metrics(context.Context, *pb.MetricsReq, ...grpc.CallOption) (*pb.MetricsResp, error) {
	f.call("Metrics")
	if f.metric == nil {
		return &pb.MetricsResp{Ok: true}, nil
	}
	s, err := structpb.NewStruct(f.metric)
	if err != nil {
		return nil, err
	}
	return &pb.MetricsResp{Ok: true, Metric: s}, nil
}

// recConn is a conn whose frames are captured instead of written.
func recConn(api daemonAPI) (*conn, func() []map[string]any) {
	var mu sync.Mutex
	var got []map[string]any
	c := &conn{h: &wsHandler{api: api}, ctx: context.Background(), models: map[string]string{}}
	c.out = func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
		return nil
	}
	return c, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), got...)
	}
}

func TestUnknownFrameIgnored(t *testing.T) {
	api := &fakeAPI{}
	c, frames := recConn(api)
	c.handle([]byte(`{"t":"future_thing","group":"demo","x":1}`))
	c.handle([]byte(`{"t":""}`))
	if f := frames(); len(f) != 0 {
		t.Fatalf("unknown t produced frames: %v", f)
	}
	if len(api.calls) != 0 {
		t.Fatalf("unknown t made RPCs: %v", api.calls)
	}
	c.handle([]byte(`not json`))
	if f := frames(); len(f) != 1 || f[0]["t"] != "err" {
		t.Fatalf("bad json: want one err frame, got %v", f)
	}
}

// wsDial logs in through the real HTTP layer and opens /ws.
func wsDial(t *testing.T, api daemonAPI) *websocket.Conn {
	t.Helper()
	a := newAuthStore(nil)
	code := a.rotate()
	ts := httptest.NewServer(newServer(a, t.TempDir(), newWSHandler(api)).handler())
	t.Cleanup(ts.Close)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth", strings.NewReader(`{"code":"`+code+`"}`))
	req.Header.Set("Origin", ts.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var ck *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			ck = c
		}
	}
	if ck == nil {
		t.Fatalf("auth status %d, no cookie", resp.StatusCode)
	}
	cfg, err := websocket.NewConfig("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Header = http.Header{"Cookie": {ck.Name + "=" + ck.Value}}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	_ = ws.SetDeadline(time.Now().Add(10 * time.Second))
	return ws
}

func recv(t *testing.T, ws *websocket.Conn) map[string]any {
	t.Helper()
	var m map[string]any
	if err := websocket.JSON.Receive(ws, &m); err != nil {
		t.Fatalf("receive: %v", err)
	}
	return m
}

func TestWSUnknownFrameThenList(t *testing.T) {
	ws := wsDial(t, &fakeAPI{})
	for _, s := range []string{`{"t":"nope"}`, `{"t":"list"}`} {
		if err := websocket.Message.Send(ws, s); err != nil {
			t.Fatal(err)
		}
	}
	m := recv(t, ws)
	if m["t"] != "groups" {
		t.Fatalf("first frame after unknown+list = %v, want groups", m)
	}
	gs := m["groups"].([]any)
	g := gs[0].(map[string]any)
	if g["name"] != "demo" || g["running"] != true || g["model"] != "claude-opus-5" || g["effort"] != "high" {
		t.Fatalf("group = %v", g)
	}
	sess := g["sessions"].([]any)
	if len(sess) != 2 || sess[0].(map[string]any)["name"] != "" {
		t.Fatalf("sessions = %v", sess)
	}
	side := sess[1].(map[string]any)
	goal := side["goals"].([]any)[0].(map[string]any)
	job := side["jobs"].([]any)[0].(map[string]any)
	if side["name"] != "side" || goal["name"] != "g1" || goal["max"] != float64(5) || job["id"] != "j1" {
		t.Fatalf("side session = %v", side)
	}
}

func TestWSFrameTooLarge(t *testing.T) {
	ws := wsDial(t, &fakeAPI{})
	big := `{"t":"send","text":"` + strings.Repeat("a", maxFrameBytes) + `"}`
	// The server stops reading after the frame header and closes, so the
	// write may fail with a reset part-way; only the reply matters.
	go func() { _ = websocket.Message.Send(ws, big) }()
	m := recv(t, ws)
	if m["t"] != "err" || !strings.Contains(m["msg"].(string), "too large") {
		t.Fatalf("got %v, want too-large err", m)
	}
	// The oversized payload is discarded, the socket stays usable.
	if err := websocket.Message.Send(ws, `{"t":"list"}`); err != nil {
		t.Fatal(err)
	}
	if m := recv(t, ws); m["t"] != "groups" {
		t.Fatalf("after oversized frame got %v, want groups", m)
	}
}

func TestRateLimit(t *testing.T) {
	var b bucket
	now := time.Unix(100, 0)
	n := 0
	for i := 0; i < 100; i++ {
		if b.allow(now) {
			n++
		}
	}
	if n != int(rateBurst) {
		t.Fatalf("burst allowed %d, want %d", n, int(rateBurst))
	}
	if !b.allow(now.Add(100 * time.Millisecond)) { // 0.1s * 20/s = 2 tokens
		t.Fatal("bucket did not refill")
	}
}

func TestWSRateLimitErr(t *testing.T) {
	ws := wsDial(t, &fakeAPI{})
	for i := 0; i < int(rateBurst)+5; i++ {
		if err := websocket.Message.Send(ws, `{"t":"ignored"}`); err != nil {
			t.Fatal(err)
		}
	}
	m := recv(t, ws)
	if m["t"] != "err" || m["msg"] != "rate limited" {
		t.Fatalf("got %v, want rate limited err", m)
	}
}

func TestSubStreamsTurn(t *testing.T) {
	api := &fakeAPI{events: make(chan *pb.Event, 16), metric: map[string]any{
		"usage": map[string]any{"input_tokens": 1000.0, "cache_read_input_tokens": 19000.0, "output_tokens": 50.0},
	}}
	c, frames := recConn(api)
	c.models["demo"] = "claude-opus-5"
	c.handle([]byte(`{"t":"sub","group":"demo","session":"default"}`))
	for _, ev := range []*pb.Event{
		{Event: "prompt", Ts: 1, Msg: "hi"},
		{Event: "prompt", Ts: 1, Msg: "other", Session: "side"}, // filtered out
		{Event: "stream", Ts: 2, Text: "Hel"},
		{Event: "stream", Ts: 2, Text: "Hello"},
		{Event: "done", Ts: 3, Text: "Hello"},
		{Event: "turn_end", Ts: 3},
	} {
		api.events <- ev
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(frames()) < 7 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	f := frames()
	want := []string{"turn", "msg", "delta", "delta", "msg", "turn", "usage"}
	if len(f) != len(want) {
		t.Fatalf("frames %v", f)
	}
	for i, w := range want {
		if f[i]["t"] != w {
			t.Fatalf("frame %d = %v, want t=%s", i, f[i], w)
		}
	}
	if f[0]["state"] != "running" || f[1]["role"] != "user" || f[2]["text"] != "Hel" || f[3]["text"] != "lo" {
		t.Fatalf("head frames %v", f[:4])
	}
	if f[4]["role"] != "assistant" || f[4]["id"] != f[2]["id"] || f[5]["state"] != "idle" {
		t.Fatalf("assistant/turn frames %v", f[4:6])
	}
	if f[6]["tokens_in"] != float64(20000) || f[6]["tokens_out"] != float64(50) || f[6]["ctx_pct"] != float64(10) {
		t.Fatalf("usage %v", f[6])
	}
	c.stopSub()
}

func TestHistoryFiltersSession(t *testing.T) {
	c, frames := recConn(&fakeAPI{})
	c.handle([]byte(`{"t":"history","group":"demo","session":""}`))
	f := frames()
	if len(f) != 2 || f[0]["text"] != "hi" || f[1]["role"] != "assistant" || f[1]["text"] != "hello" {
		t.Fatalf("history frames %v", f)
	}
}

func TestSendImageSteerInterrupt(t *testing.T) {
	api := &fakeAPI{}
	c, frames := recConn(api)
	c.handle([]byte(`{"t":"send","group":"demo","session":"s","text":"look","image":"iVBORw==","image_mime":"image/png"}`))
	if len(api.sends) != 1 {
		t.Fatalf("sends %v", api.sends)
	}
	r := api.sends[0]
	if r.Group != "demo" || r.Session != "s" || r.Msg != "look" || r.ImageMime != "image/png" || string(r.Image) != "\x89PNG" {
		t.Fatalf("SendReq %+v", r)
	}
	c.handle([]byte(`{"t":"send","group":"demo","text":"x","image":"!!","image_mime":"image/png"}`))
	c.handle([]byte(`{"t":"steer","group":"demo","text":"go"}`))
	c.handle([]byte(`{"t":"interrupt","group":"demo"}`))
	f := frames()
	if len(f) != 2 || !strings.Contains(f[0]["msg"].(string), "base64") || f[1]["msg"] != "interrupt: idle" {
		t.Fatalf("frames %v", f)
	}
}

func TestAppendDeltaSlidingWindow(t *testing.T) {
	if d, ok := appendDelta("abc", "abcdef"); !ok || d != "def" {
		t.Fatalf("prefix: %q %v", d, ok)
	}
	prev := strings.Repeat("x", 300) + "0123456789"
	cur := prev[5:] + "NEW"
	if d, ok := appendDelta(prev, cur); !ok || d != "NEW" {
		t.Fatalf("slide: %q %v", d, ok)
	}
	if _, ok := appendDelta("abc", "zzz"); ok {
		t.Fatal("no overlap must report !ok")
	}
}

// A sent image reaches the transcript as the daemon's "[image: <path>]"
// prompt line; the user msg frame then carries its image_mime (contract).
func TestPromptImageMime(t *testing.T) {
	for _, c := range []struct{ msg, want string }{
		{"look\n[image: .cs/uploads/img-1765-0a1b2c3d4e5f6071.png]", "image/png"},
		{"[image: .cs/uploads/img-1-ff.jpg]", "image/jpeg"},
		{"x\n[image: .cs/uploads/img-1-ff.WEBP]", "image/webp"},
		{"x\n[image: .cs/uploads/img-1-ff.gif]", "image/gif"},
		{"x\n[image: .cs/uploads/img-1-ff.bin]", ""},
		{"x\n[image: notes/x.png]", ""},
		{"x\n[image: .cs/uploads/sub/img-1.png]", ""},
		{"[image: .cs/uploads/img-1-ff.png] and more", ""},
		{"plain hello", ""},
		{"", ""},
	} {
		if got := promptImageMime(c.msg); got != c.want {
			t.Errorf("promptImageMime(%q) = %q, want %q", c.msg, got, c.want)
		}
	}
}

// The daemon's image line after a prompt (a plain "done" line in its
// transcript) joins the user msg, which then carries image_mime; it never
// becomes an assistant segment. Any other line after the prompt is left as
// it was.
func TestTranslatorImageLine(t *testing.T) {
	ev := func(kind, text, msg string, ts float64) *pb.Event {
		return &pb.Event{Event: kind, Text: text, Msg: msg, Ts: ts}
	}
	mark := "[image: .cs/uploads/img-1-0a1b.png]"
	tr := &translator{group: "tg", session: "", live: true}
	f := tr.apply(ev("prompt", "", "what is this?", 1))
	if m, ok := f[len(f)-1].(msgFrame); !ok || m.Role != "user" || m.ImageMime != "" {
		t.Fatalf("prompt -> %+v", f)
	}
	f = tr.apply(ev("done", mark, "", 1.1))
	m, ok := f[0].(msgFrame)
	if len(f) != 1 || !ok || m.Role != "user" || m.ID != "u-"+fmtTs(1) || m.ImageMime != "image/png" || m.Text != "what is this?\n"+mark {
		t.Fatalf("image line -> %+v", f)
	}
	f = tr.apply(ev("done", "PONG", "", 1.2))
	if m, ok := f[0].(msgFrame); !ok || m.Role != "assistant" || m.Text != "PONG" {
		t.Fatalf("reply -> %+v", f)
	}
	// A second marker-looking line later is the assistant's.
	f = tr.apply(ev("done", mark, "", 1.3))
	if m, ok := f[0].(msgFrame); !ok || m.Role != "assistant" {
		t.Fatalf("late marker -> %+v", f)
	}
	// Without an image the first line after the prompt is the reply.
	tr2 := &translator{group: "tg", live: true}
	tr2.apply(ev("prompt", "", "hello", 2))
	f = tr2.apply(ev("done", "hi there", "", 2.1))
	if m, ok := f[0].(msgFrame); !ok || m.Role != "assistant" || m.Text != "hi there" {
		t.Fatalf("plain reply -> %+v", f)
	}
}
