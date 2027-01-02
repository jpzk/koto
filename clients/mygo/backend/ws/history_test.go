//go:build !js

package ws

import (
	"context"
	"testing"

	"koto/clients/mygo/backend"
)

// TestHistoryInOneEvent: the transcript is one event of the subscription, and
// so are older messages.
func TestHistoryInOneEvent(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	ch, err := c.Subscribe(context.Background(), "demo", "default")
	if err != nil {
		t.Fatal(err)
	}
	if m := p.expect(t, "sub"); m["hold"] != true || m["grow"] != true {
		t.Fatalf("sub %v", m)
	}
	if m := p.expect(t, "history"); m["batch"] != true {
		t.Fatalf("history %v", m)
	}
	p.send(t, `{"t":"history","group":"demo","session":"other","events":[{"t":"msg","id":"o"}]}`)
	p.send(t, `{"t":"history","group":"demo","session":"default","older":7.5,"events":[{"t":"msg","id":"a","text":"x"},{"t":"tool","id":"b","out":"y"}]}`)
	if ev := next(t, ch); ev.T != backend.EvHistory || ev.Older != 7.5 || len(ev.Events) != 2 || ev.Events[0].Text != "x" || ev.Events[1].Out != "y" {
		t.Fatalf("got %+v", ev)
	}
	p.send(t, `{"t":"tool_grow","group":"demo","session":"default","id":"b","text":"z"}`)
	if ev := next(t, ch); ev.T != backend.EvToolGrow || ev.ID != "b" || ev.Text != "z" {
		t.Fatalf("got %+v", ev)
	}
	if _, err := c.History(context.Background(), "demo", "default", 7.5); err != nil {
		t.Fatal(err)
	}
	if m := p.expect(t, "history"); m["batch"] != true || m["before"] != 7.5 {
		t.Fatalf("history %v", m)
	}
	if c.ShellOff() {
		t.Fatal("a shell is there until the bridge says otherwise")
	}
	p.send(t, `{"t":"groups","groups":[],"no_shell":true}`)
	p.send(t, `{"t":"history","group":"demo","session":"default","before":7.5,"events":[]}`)
	next(t, ch)
	if ev := next(t, ch); ev.Before != 7.5 || !c.ShellOff() {
		t.Fatalf("got %+v", ev)
	}
}
