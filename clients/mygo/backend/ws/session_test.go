//go:build !js

package ws

import (
	"context"
	"errors"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

// Each call waits for its own ack: not for one of another session or verb,
// and an ack nobody asked for does nothing.
func TestSessionCalls(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	type res struct {
		made backend.Created
		err  error
	}
	made, gone := make(chan res, 1), make(chan res, 1)
	go func() {
		m, err := c.CreateSession(context.Background(), "demo", "a")
		made <- res{m, err}
	}()
	if f := p.expect(t, "session_create"); f["group"] != "demo" || f["session"] != "a" {
		t.Fatalf("create frame %v", f)
	}
	go func() { gone <- res{err: c.DeleteSession(context.Background(), "demo", "b")} }()
	if f := p.expect(t, "session_delete"); f["group"] != "demo" || f["session"] != "b" {
		t.Fatalf("delete frame %v", f)
	}
	if err := c.DeleteSession(context.Background(), "demo", "b"); err == nil {
		t.Error("a second delete of the same session went out")
	}
	p.send(t, `{"t":"session_ack","op":"delete","group":"demo","session":"a","ok":true}`)
	p.send(t, `{"t":"session_ack","op":"create","group":"other","session":"a","ok":true}`)
	p.send(t, `{"t":"session_ack","op":"delete","group":"demo","session":"b","ok":false,"error":"still in use: job j is running"}`)
	if r := <-gone; r.err == nil || r.err.Error() != "still in use: job j is running" {
		t.Errorf("delete: %v", r.err)
	}
	select {
	case r := <-made:
		t.Fatalf("create answered by another's ack: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	p.send(t, `{"t":"session_ack","op":"create","group":"demo","session":"a","ok":true,"mode":"plan","notice":"n"}`)
	if r := <-made; r.err != nil || r.made != (backend.Created{Mode: "plan", Notice: "n"}) {
		t.Errorf("create: %+v", r)
	}
}

// A socket that drops ends the wait: the client cannot know what came of it,
// and does not send it again by itself.
func TestSessionCallSocketDrops(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	res := make(chan error, 1)
	go func() { res <- c.DeleteSession(context.Background(), "demo", "b") }()
	p.expect(t, "session_delete")
	_ = p.ws.Close()
	select {
	case err := <-res:
		if !errors.Is(err, ErrAckLost) {
			t.Errorf("err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting")
	}
	p2 := fb.accept(t)
	p2.expect(t, "list")
	select {
	case f := <-p2.in:
		if f["t"] == "session_delete" {
			t.Error("the delete was sent again")
		}
	case <-time.After(50 * time.Millisecond):
	}
}
