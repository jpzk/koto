package shell

import (
	"context"
	"slices"
	"strings"
	"testing"

	"koto/clients/mygo/backend"
)

// quietBackend sends nothing on a subscription, so the inbox holds only what
// the test pushes.
type quietBackend struct{ gateBackend }

func (quietBackend) Subscribe(context.Context, string, string) (<-chan backend.Event, error) {
	return make(chan backend.Event), nil
}

// A session goes, deleted in another browser, while an answer to its question
// is half typed in the open inbox: the inbox, its filter and the text stay
// until the question goes too, which then says what was not sent. The text
// for another session's question is not touched.
func TestSessionGoneWithInboxDraft(t *testing.T) {
	for _, sz := range inboxSizes {
		h, g := gateHarness(t, sz[0], sz[1])
		a := h.app
		a.be = quietBackend{g}
		gone, home := Ref{"main", "triage"}, Ref{"main", "default"}
		a.show(gone)
		ask, other := question("q1", 1), question("q2", 2)
		ask.Group, ask.Session = gone.Group, gone.Session
		other.Group, other.Session = "researcher", "btc-signal"
		h.push([]backend.InboxItem{ask, other})
		*a.askDraft(ask), *a.askDraft(other) = "half an answer", "keep me"
		a.FilterInbox("main")
		h.frames(2)
		layout := a.Layout()

		groups := a.rawGroups()
		for i := range groups {
			groups[i].Sessions = slices.DeleteFunc(groups[i].Sessions, func(s backend.Session) bool { return groups[i].Name == gone.Group && s.Name == gone.Session })
		}
		a.setGroups(groups)
		h.frames(2)
		if a.selected != home || a.Layout() != layout || a.inboxOnly != "main" {
			t.Errorf("%v: selected %v, layout %s, filter %q after the session went", sz, a.selected, a.Layout(), a.inboxOnly)
		}
		if got := *a.askDraft(ask); got != "half an answer" {
			t.Errorf("%v: the typed text is %q while its question is open", sz, got)
		}
		h.wantDrawn("main", "q1")

		h.push([]backend.InboxItem{other})
		if n := a.inboxNotice; !strings.Contains(n, "not sent: half an answer") {
			t.Errorf("%v: notice %q", sz, n)
		}
		if a.inboxText[inboxKey(ask)] != nil {
			t.Errorf("%v: text kept for a question that is gone", sz)
		}
		if got := *a.askDraft(other); got != "keep me" {
			t.Errorf("%v: the other question's text is %q", sz, got)
		}
	}
}

// A note outlives its session. It then opens nothing: a message sent there
// would create the session again.
func TestNoteOfDeletedSessionIsNoLink(t *testing.T) {
	h, _ := gateHarness(t, 1440, 900)
	a := h.app
	note := func(session, id string) backend.InboxItem {
		return backend.InboxItem{Kind: "note", Group: "main", Session: session, ID: id, Title: id}
	}
	h.push([]backend.InboxItem{note("no-such", "n1"), note("triage", "n2")})
	a.OpenInbox()
	h.frames(2)
	h.want("main/no-such (deleted)")
	h.want("main/triage")
}
