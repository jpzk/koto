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
	go func() { gone <- res{err: c.DeleteSession(context.Background(), "demo", "b", false)} }()
	if f := p.expect(t, "session_delete"); f["group"] != "demo" || f["session"] != "b" {
		t.Fatalf("delete frame %v", f)
	}
	if err := c.DeleteSession(context.Background(), "demo", "b", false); err == nil {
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

// The default session goes out by its name, an ack without a session answers
// nothing, and a clear whose second step failed says so.
func TestClearCalls(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	res := make(chan error, 1)
	for _, tc := range []struct {
		session, sent, ack, want string
		off                      bool
	}{
		{"", "default", `"ok":true`, "", false},
		{"default", "default", `"ok":true`, "", false},
		{"b", "b", `"ok":false,"error":"guest is gone"`, "guest is gone", false},
		{"b", "b", `"ok":false,"cleared":true,"error":"registry is full"`, "registry is full", true},
	} {
		go func() { res <- c.ClearSession(context.Background(), "demo", tc.session) }()
		if f := p.expect(t, "session_clear"); f["group"] != "demo" || f["session"] != tc.sent {
			t.Fatalf("clear frame %v", f)
		}
		p.send(t, `{"t":"session_ack","op":"clear","group":"demo","ok":false,"error":"no session"}`)
		p.send(t, `{"t":"session_ack","op":"clear","group":"demo","session":"`+tc.sent+`",`+tc.ack+`}`)
		err := <-res
		var off backend.ErrNotListed
		if got := errors.As(err, &off); got != tc.off || (err == nil) != (tc.want == "") || err != nil && err.Error() != tc.want {
			t.Errorf("%q %s: %v", tc.session, tc.ack, err)
		}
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
	go func() { res <- c.DeleteSession(context.Background(), "demo", "b", false) }()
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

// A mode goes out with its session, "" for the default one, and only its own
// ack answers it.
func TestSetSessionMode(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	type res struct {
		made backend.Created
		err  error
	}
	got := make(chan res, 1)
	for _, session := range []string{"", "b"} {
		for _, ack := range []string{`"ok":true,"mode":"plan","notice":"n"`, `"ok":false,"error":"no"`} {
			go func() {
				m, err := c.SetSessionMode(context.Background(), "demo", session, "plan")
				got <- res{m, err}
			}()
			if f := p.expect(t, "session_mode"); f["group"] != "demo" || f["mode"] != "plan" || session != "" && f["session"] != session {
				t.Fatalf("frame %v", f)
			}
			p.send(t, `{"t":"session_ack","op":"mode","group":"demo","session":"other","ok":true,"mode":"yolo"}`)
			p.send(t, `{"t":"session_ack","op":"mode","group":"demo","session":"`+session+`",`+ack+`}`)
			r := <-got
			if ok := ack[5] == 't'; ok && (r.err != nil || r.made != (backend.Created{Mode: "plan", Notice: "n"})) || !ok && (r.err == nil || r.err.Error() != "no") {
				t.Errorf("%q %s: %+v", session, ack, r)
			}
		}
	}
}
