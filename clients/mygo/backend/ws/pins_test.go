//go:build !js

package ws

import (
	"context"
	"testing"
)

func TestPinCalls(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	for _, x := range []struct {
		op, session, ack string
		on               bool
		call             func(on bool) error
	}{
		{"pin_group", "", "", true, func(on bool) error { return c.PinGroup(context.Background(), "demo", on) }},
		{"pin_group", "", "", false, func(on bool) error { return c.PinGroup(context.Background(), "demo", on) }},
		{"pin_session", "a", "a", true, func(on bool) error { return c.PinSession(context.Background(), "demo", "a", on) }},
		{"pin_session", "", "", true, func(on bool) error { return c.PinSession(context.Background(), "demo", "default", on) }},
	} {
		res := make(chan error, 1)
		go func() { res <- x.call(x.on) }()
		f := p.expect(t, x.op)
		on, _ := f["on"].(bool)
		if s, _ := f["session"].(string); f["group"] != "demo" || s != x.session || on != x.on {
			t.Fatalf("frame %v, want %+v", f, x)
		}
		p.send(t, `{"t":"session_ack","op":"`+x.op+`","group":"demo","session":"`+x.ack+`","ok":true}`)
		if err := <-res; err != nil {
			t.Fatal(err)
		}
	}
}
