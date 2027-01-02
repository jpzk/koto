package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"koto-protocol/pb"
)

// slowTitles is a daemon whose History waits for open.
type slowTitles struct {
	*fakeAPI
	asked, open chan struct{}
}

func (s *slowTitles) History(ctx context.Context, r *pb.HistoryReq, o ...grpc.CallOption) (*pb.HistoryResp, error) {
	s.asked <- struct{}{}
	select {
	case <-s.open:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.fakeAPI.History(ctx, r, o...)
}

// TestSendWhileTitlesLoad: the list is there and a message goes out while the
// titles still load. They come after that, in a list of their own.
func TestSendWhileTitlesLoad(t *testing.T) {
	api := &slowTitles{fakeAPI: &fakeAPI{}, asked: make(chan struct{}, 9), open: make(chan struct{})}
	ws := wsDial(t, api)
	write := func(s string) {
		if _, err := ws.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	title := func(m map[string]any) any {
		return m["groups"].([]any)[0].(map[string]any)["sessions"].([]any)[1].(map[string]any)["title"]
	}
	write(`{"t":"list"}`)
	if m := recv(t, ws); m["t"] != "groups" || title(m) != nil {
		t.Fatalf("got %v, want the groups without titles", m)
	}
	<-api.asked // the titles load, and stay so
	write(`{"t":"send","group":"demo","text":"now","req":5}`)
	if m := recv(t, ws); m["t"] != "sent" || m["ok"] != true || m["req"] != 5.0 {
		t.Fatalf("got %v, want the message sent", m)
	}
	close(api.open)
	if m := recv(t, ws); m["t"] != "groups" || title(m) != "other session" {
		t.Fatalf("got %v, want the groups with titles", m)
	}
}

// TestToolOutputGrows: 1600 lines of output cost about what they are long, and
// the client has with every line what it had when all was sent again.
func TestToolOutputGrows(t *testing.T) {
	quickFollow(t)
	const lines = 1600
	line := func(i int) string {
		if i == 43 { // longer than what is kept, the cut is inside a character, and the line before ends with a byte of its own
			return strings.Repeat("é", maxToolOut/2) + "z"
		}
		return fmt.Sprintf("%4d the change keeps the old behaviour when the flag is off, the tests cover both ways, naïve → ok %s", i, strings.Repeat("·", i%7))
	}
	// run gives the outputs as the client shows them, and the bytes sent.
	run := func(grow bool) (outs []string, size int) {
		api := &pagedAPI{fakeAPI: &fakeAPI{}, history: func(*pb.HistoryReq) (*pb.HistoryResp, error) { return &pb.HistoryResp{Ok: true}, nil }}
		c, frames := recConn(api)
		defer c.stopSub()
		c.handle([]byte(fmt.Sprintf(`{"t":"sub","group":"demo","hold":true,"grow":%v}`, grow)))
		st := api.stream(t, 0)
		st <- &pb.Event{Event: "prompt", Ts: 1, Msg: "go"}
		st <- &pb.Event{Event: "tool", Ts: 2, Name: "Bash", Input: "make"}
		var body []string
		for i := range lines {
			body = append(body, line(i))
			st <- &pb.Event{Event: "tool_result", Ts: 2, Text: line(i)}
		}
		st <- &pb.Event{Event: "tool_result_done", Ts: 2, Body: strings.Join(body, "\n")}
		st <- &pb.Event{Event: "turn_end", Ts: 3}
		for end := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
			if f := only(frames(), "turn"); len(f) > 0 && f[len(f)-1]["state"] == "idle" {
				break
			} else if time.Now().After(end) {
				t.Fatal("the turn did not end")
			}
		}
		out, id := "", any(nil)
		for _, f := range only(frames(), "tool", "tool_grow") {
			b, _ := json.Marshal(f)
			size += len(b)
			if f["t"] == "tool" {
				out, id = f["out"].(string), f["id"]
			} else if out = truncTail(out+f["text"].(string), maxToolOut); f["id"] != id {
				t.Fatalf("more of %v, the tool is %v", f["id"], id)
			}
			outs = append(outs, out)
		}
		if want := truncTail(strings.Join(body, "\n"), maxToolOut); out != want {
			t.Fatalf("grow %v: the output ends with %d bytes, want %d", grow, len(out), len(want))
		}
		return outs, size
	}
	whole, before := run(false)
	grown, after := run(true)
	t.Logf("%d lines: %d bytes sent, %d when all is sent again", lines, after, before)
	if len(whole) != lines+2 || !slices.Equal(whole, grown) {
		t.Errorf("%d steps, want the same %d", len(grown), len(whole))
	}
	if after >= 2<<20 {
		t.Errorf("%d bytes for %d lines", after, lines)
	}
}

// TestTitleGoesWithItsSession: a frame that is sent again has no title that the
// cache no longer has.
func TestTitleGoesWithItsSession(t *testing.T) {
	r := recentCache{m: map[string]recentEntry{"g": {sessions: map[string]recentInfo{"s": {title: "old", last: 1}}}}}
	groups := []groupOut{{Name: "g", Sessions: []sessionOut{{Name: "s"}}}}
	r.annotate(groups)
	if groups[0].Sessions[0].Title != "old" {
		t.Fatal("no title")
	}
	r.forget("g", "s")
	r.annotate(groups)
	if s := groups[0].Sessions[0]; s.Title != "" || s.Last != 0 {
		t.Errorf("still has %q, %v", s.Title, s.Last)
	}
}
