package shell

import (
	"strings"
	"testing"

	"koto/clients/mygo/backend"
)

// More output of a tool goes behind what is there, of which the last 64 KiB
// stay, from the start of a character. Of a tool that is not there it is nothing.
func TestToolOutputGrows(t *testing.T) {
	a := New(nil, func(fn func()) { fn() })
	ch := &chat{byID: map[string]*item{}}
	a.apply(ch, backend.Event{T: backend.EvTool, ID: "t", Name: "bash", Summary: "make", Out: "one"})
	a.apply(ch, backend.Event{T: backend.EvToolGrow, ID: "t", Text: "\ntwo"})
	a.apply(ch, backend.Event{T: backend.EvToolGrow, ID: "other", Text: "x"})
	it := ch.byID["t"]
	if len(ch.items) != 1 || it.Out != "one\ntwo" || it.Name != "bash" || it.T != backend.EvTool {
		t.Fatalf("%d entries, %+v", len(ch.items), it.Event)
	}
	all := strings.Repeat("é", 32<<10) // 64 KiB
	a.apply(ch, backend.Event{T: backend.EvToolGrow, ID: "t", Text: all + "z"})
	if it.Out != all[2:]+"z" {
		t.Fatalf("%d bytes", len(it.Out))
	}
}
