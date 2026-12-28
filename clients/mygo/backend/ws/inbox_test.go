//go:build !js

package ws

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

// answer sends act and returns its outcome on a channel.
func answer(ctx context.Context, c *Client, act backend.InboxAct) chan error {
	res := make(chan error, 1)
	go func() { res <- c.InboxAct(ctx, act) }()
	return res
}

func outcome(t *testing.T, res chan error) error {
	t.Helper()
	select {
	case err := <-res:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("InboxAct did not return")
	}
	return nil
}

// TestInboxActOutcome: InboxAct returns what the inbox_result with its own
// req says, whatever order the results come in.
func TestInboxActOutcome(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list") // connected
	ctx := context.Background()

	a := answer(ctx, c, backend.InboxAct{Kind: "ask", ID: "a", Group: "demo", Session: "s", Allow: true, Option: 2, Text: "why not"})
	fa := p.expect(t, "inbox_act")
	b := answer(ctx, c, backend.InboxAct{Kind: "approval", ID: "b", Group: "demo"})
	fbf := p.expect(t, "inbox_act")
	for k, want := range map[string]any{"kind": "ask", "id": "a", "group": "demo", "session": "s", "allow": true, "option": 2.0, "text": "why not"} {
		if fa[k] != want {
			t.Errorf("frame %s = %v, want %v", k, fa[k], want)
		}
	}
	if fa["req"] == nil || fa["req"] == fbf["req"] {
		t.Fatalf("req %v and %v, want two different ones", fa["req"], fbf["req"])
	}
	p.send(t, `{"t":"inbox_result","req":9999,"ok":true}`) // nobody's
	p.send(t, fmt.Sprintf(`{"t":"inbox_result","req":%v,"ok":false,"msg":"no such approval"}`, fbf["req"]))
	if err := outcome(t, b); err == nil || err.Error() != "no such approval" {
		t.Errorf("b: %v, want the daemon's refusal", err)
	}
	select {
	case err := <-a:
		t.Fatalf("a returned (%v) on another answer's result", err)
	case <-time.After(50 * time.Millisecond):
	}
	p.send(t, fmt.Sprintf(`{"t":"inbox_result","req":%v,"ok":true}`, fa["req"]))
	if err := outcome(t, a); err != nil {
		t.Errorf("a: %v, want nil", err)
	}

	d := answer(ctx, c, backend.InboxAct{Kind: "approval", ID: "d"})
	p.send(t, fmt.Sprintf(`{"t":"inbox_result","req":%v,"ok":false,"decision":"deny"}`, p.expect(t, "inbox_act")["req"]))
	var old backend.AnsweredError
	if err := outcome(t, d); !errors.As(err, &old) || old.Decision != "deny" {
		t.Errorf("d: %v, want AnsweredError deny", err)
	}
}

// TestInboxActNotResent: when the socket drops before the result, the wait
// ends in ErrLost and the next socket never sees the answer.
func TestInboxActNotResent(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list") // connected
	res := answer(context.Background(), c, backend.InboxAct{Kind: "approval", ID: "x", Group: "demo", Allow: true})
	p.expect(t, "inbox_act")
	_ = p.ws.Close()
	if err := outcome(t, res); !errors.Is(err, ErrLost) {
		t.Fatalf("after the drop: %v, want ErrLost", err)
	}
	p2 := fb.accept(t)
	p2.expect(t, "list") // the client is back and has spoken
	for end := time.After(300 * time.Millisecond); ; {
		select {
		case m := <-p2.in:
			if m["t"] == "inbox_act" {
				t.Fatalf("the answer was sent again after the reconnect: %v", m)
			}
			continue
		case <-end:
		}
		break
	}
	// A new tap works on the new socket.
	res = answer(context.Background(), c, backend.InboxAct{Kind: "approval", ID: "x", Group: "demo", Allow: true})
	p2.send(t, fmt.Sprintf(`{"t":"inbox_result","req":%v,"ok":true}`, p2.expect(t, "inbox_act")["req"]))
	if err := outcome(t, res); err != nil {
		t.Fatalf("the second tap: %v", err)
	}
}

// TestInboxActUnconfirmed: a bridge that never answers ends the wait with
// the context, and the error says the outcome is open.
func TestInboxActUnconfirmed(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list") // connected
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	res := answer(ctx, c, backend.InboxAct{Kind: "approval", ID: "x"})
	p.expect(t, "inbox_act")
	if err := outcome(t, res); err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatalf("%v, want an unconfirmed error", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.actWait) != 0 {
		t.Fatalf("%d waits left behind", len(c.actWait))
	}
}
