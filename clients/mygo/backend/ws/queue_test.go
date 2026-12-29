//go:build !js

package ws

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"koto/clients/mygo/backend"
)

// A message hears how it went: refused with the reason, or unknown when the
// socket drops first. Send now names the prompt.
func TestMessageOutcome(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list") // connected
	ctx := context.Background()
	say := func(call func() error) chan error {
		res := make(chan error, 1)
		go func() { res <- call() }()
		return res
	}
	res := say(func() error { return c.Send(ctx, "demo", "s", "x", nil) })
	p.send(t, fmt.Sprintf(`{"t":"sent","req":%v,"ok":false,"msg":"send: queue full"}`, p.expect(t, "send")["req"]))
	if err := outcome(t, res); err == nil || err.Error() != "send: queue full" {
		t.Fatalf("refused: %v", err)
	}
	res = say(func() error { return c.SendNow(ctx, "demo", "s", backend.Queued{ID: "a-7", Text: "same"}) })
	m := p.expect(t, "steer_queued")
	if m["id"] != "a-7" || m["text"] != "same" || m["group"] != "demo" || m["session"] != "s" {
		t.Fatalf("frame %v", m)
	}
	p.send(t, fmt.Sprintf(`{"t":"sent","req":%v,"ok":true}`, m["req"]))
	if err := outcome(t, res); err != nil {
		t.Fatal(err)
	}
	res = say(func() error { return c.Steer(ctx, "demo", "s", "x") })
	p.expect(t, "steer")
	_ = p.ws.Close()
	if err := outcome(t, res); !errors.Is(err, errSentLost) {
		t.Fatalf("dropped: %v", err)
	}
}

// The list reaches the subscriber of its session, and no other.
func TestQueueEvent(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	ch, err := c.Subscribe(context.Background(), "demo", "s")
	if err != nil {
		t.Fatal(err)
	}
	p.expect(t, "sub")
	p.send(t, `{"t":"queue","group":"demo","session":"other","queue":[{"id":"9","text":"no"}]}`)
	p.send(t, `{"t":"queue","group":"demo","session":"s","queue":[{"id":"1","text":"one","steer":true},{"id":"2","text":"two","image":true}],"more":3}`)
	p.send(t, `{"t":"msg","group":"demo","session":"s","id":"u","role":"user","text":"one","qid":"1"}`)
	for {
		ev := next(t, ch)
		if ev.T == backend.EvQueue {
			if len(ev.Queue) != 2 || ev.Queue[0].ID != "1" || !ev.Queue[0].Steer || !ev.Queue[1].Image || ev.More != 3 {
				t.Fatalf("%+v", ev)
			}
			break
		}
	}
	if ev := next(t, ch); ev.QID != "1" {
		t.Fatalf("%+v", ev)
	}
}
