package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/ws"
)

// subConn is the bridge's side of a socket: it notes the "sub" frames.
type subConn struct {
	in   chan []byte
	subs chan string
}

func (c *subConn) Read() ([]byte, error) {
	b, ok := <-c.in
	if !ok {
		return nil, errors.New("closed")
	}
	return b, nil
}
func (c *subConn) Close() error { return nil }
func (c *subConn) Write(b []byte) error {
	var f struct{ T, Session string }
	_ = json.Unmarshal(b, &f)
	if f.T == "sub" {
		c.subs <- f.Session
	}
	return nil
}

// Two sessions picked right after each other (#293): the second one is the
// subscription, its messages arrive, and the first one's end is no error.
func TestQuickSwitchKeepsSubscription(t *testing.T) {
	for _, procs := range []int{1, 2} {
		t.Run(fmt.Sprintf("procs%d", procs), func(t *testing.T) {
			defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
			for try := range 100 {
				quickSwitch(t, try)
			}
		})
	}
}

func quickSwitch(t *testing.T, try int) {
	c := &subConn{in: make(chan []byte, 4), subs: make(chan string, 16)}
	cl := ws.New(func(context.Context) (ws.Conn, error) { return c, nil }, ws.Options{})
	defer func() { close(c.in); cl.Close() }()
	posts := make(chan func(), 64)
	a := New(cl, func(f func()) { posts <- f })
	for !cl.Connected() {
		time.Sleep(50 * time.Microsecond)
	}
	one, two := Ref{"main", "one"}, Ref{"main", "two"}
	a.Select(one)
	a.Select(two)

	// The bridge streams the session of the last "sub" it got.
	late := time.After(10 * time.Second)
	last := ""
	for last != "two" {
		select {
		case last = <-c.subs:
		case <-late:
			t.Fatalf("try %d: no sub for the second session", try)
		}
	}
	settled := time.After(5 * time.Millisecond) // a late first pick shows up now
	for wait := true; wait; {
		select {
		case last = <-c.subs:
		case <-settled:
			wait = false
		}
	}
	if last != "two" {
		t.Fatalf("try %d: the bridge was left on session %q", try, last)
	}
	b, _ := json.Marshal(backend.Event{T: backend.EvMsg, Group: "main", Session: "two", ID: "x", Text: "hello"})
	c.in <- b
	for a.chatOf(two).byID["x"] == nil {
		select {
		case f := <-posts:
			f()
		case <-late:
			t.Fatalf("try %d: the message for the second session never arrived", try)
		}
	}
	for len(posts) > 0 {
		(<-posts)()
	}
	if a.errText != "" {
		t.Fatalf("try %d: the screen says %q", try, a.errText)
	}
}
