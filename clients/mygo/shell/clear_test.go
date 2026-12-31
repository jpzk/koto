package shell

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// askClear opens the dialog as the operator does: the header's menu on the
// desktop, the session's sheet on the phone.
func (h *harness) askClear(ref Ref) {
	h.t.Helper()
	h.app.Select(ref)
	h.tt.Frame()
	if h.app.mobile {
		h.app.OpenChat()
		h.tt.Frame()
		h.click("Context")
		h.measure()
		if r := h.app.rects["panel/clear"]; r[1]+r[3] > 600 {
			h.tt.Wheel(160, 400, 0, 4000)
			h.tt.Advance(time.Second)
			h.measure()
		}
		h.click("Clear session")
	} else {
		h.click("Session menu")
		h.tt.Frame()
		if err := h.tt.ChooseMenuItem("Clear session"); err != nil {
			h.t.Fatalf("menu %q: %v", h.tt.Menu(), err)
		}
	}
	h.measure()
	if d := h.app.Snapshot().Clear; d == nil || d.Ref != ref.String() {
		h.t.Fatalf("dialog %+v, want %s", d, ref)
	}
}

// confirmClear clicks the dialog's own button: the sheet behind it has a row
// of the same name.
func (h *harness) confirmClear() {
	h.t.Helper()
	h.measure()
	r := h.app.rects["clr/clear"]
	if r[2] == 0 {
		h.t.Fatal("no button to clear")
	}
	h.tt.ClickAt(r[0]+r[2]/2, r[1]+r[3]/2)
	h.tt.Frame()
}

// texts are the messages the client has of ref.
func (h *harness) texts(ref Ref) (out []string) {
	if ch := h.app.chats[ref]; ch != nil {
		for _, it := range ch.items {
			if it.T == backend.EvMsg {
				out = append(out, it.Text)
			}
		}
	}
	return out
}

// A named and a default session, main's too: Cancel and Escape change
// nothing; nothing changes before the daemon has answered; then the session is
// empty and still in the list with its name and mode, and the others have what
// they had, also after a reload.
func TestClearSession(t *testing.T) {
	for _, sz := range bothLayouts {
		for _, ref := range []Ref{{"main", "triage"}, {"main", "default"}, {"researcher", "review"}} {
			t.Run(sz.name+" "+ref.String(), func(t *testing.T) {
				gate := make(chan error)
				var calls []string
				h, settle := sessHarness(t, sz.w, sz.h, func(op, g, s string) error {
					if op == "create" {
						return nil
					}
					calls = append(calls, op+" "+g+"/"+s)
					return <-gate
				})
				a := h.app
				a.OpenAll()
				if ref.Session == "review" {
					a.NewSession(ref.Group)
					a.newSess.name = ref.Session
					a.createSession()
					h.drainUntil("review", func() bool { return a.selected == ref })
					if err := a.be.Send(context.Background(), ref.Group, ref.Session, "old secret plan", nil); err != nil {
						t.Fatal(err)
					}
				}
				a.node(Ref{"main", "triage"}).s.Pending = 0
				a.Select(ref)
				h.drainUntil("messages", func() bool { return len(h.texts(ref)) > 1 && !a.running() })
				had := h.texts(ref)
				rows, mode := h.rowKeys(), a.node(ref).s.Mode
				others := map[Ref]int{}
				for _, r := range a.Sessions() {
					if r != ref {
						m, _ := a.be.History(context.Background(), r.Group, r.Session, 0)
						others[r] = len(m)
					}
				}
				same := func(what string) {
					t.Helper()
					if !slices.Equal(h.texts(ref), had) || a.selected != ref || a.node(ref).s.Mode != mode || a.draft != "a draft" {
						t.Fatalf("%s: texts %q, selected %v, mode %q, draft %q", what, h.texts(ref), a.selected, a.node(ref).s.Mode, a.draft)
					}
				}

				a.SetDraft("a draft")
				h.askClear(ref)
				h.want("Clear " + ref.String() + "?")
				h.want("The agent forgets the conversation, and its messages are gone from the chat. This cannot be undone.")
				h.want("The session stays in the list with its name and mode. Files in the workspace and the other sessions stay too.")
				if bad := h.layoutProblems(); len(bad) > 0 {
					t.Error(strings.Join(bad, "\n"))
				}
				for _, close := range []struct {
					name string
					do   func()
				}{
					{"Enter on Cancel", func() { h.tt.Key(0, ui.KeyEnter) }},
					{"Cancel", func() { h.click("Cancel") }},
					{"Escape", func() { h.tt.Key(0, ui.KeyEscape) }},
				} {
					if !a.clr.open {
						a.AskClear(ref)
						h.measure()
					}
					close.do()
					h.measure()
					h.tt.Frame()
					if a.clr.open || len(calls) > 0 || len(a.changes) > 0 && ref.Session != "review" {
						t.Fatalf("%s: dialog %v, calls %q", close.name, a.clr.open, calls)
					}
					same(close.name)
				}

				// Under way, and refused: everything is as before.
				a.mSheet = false
				h.askClear(ref)
				h.confirmClear()
				h.tt.Frame()
				h.want("Clearing")
				same("under way")
				gate <- errors.New("still in use: 1 queued in main")
				h.drainUntil("the error", func() bool { return a.clr.err != "" })
				h.want("still in use: 1 queued in main")
				same("refused")

				stale := a.rawGroups()
				h.confirmClear()
				gate <- nil
				h.drainUntil("the clear", func() bool { return !a.clr.open })
				h.drainUntil("the new subscription", func() bool { return a.current() != nil && a.current().hasStats })
				h.measure()
				empty := func(what string) {
					t.Helper()
					if n := a.node(ref); n == nil || n.s.Gone || n.s.Mode != mode || n.s.Title != "" || n.s.Unread != 0 {
						t.Fatalf("%s: row %+v, want it empty in %q", what, n, mode)
					}
					if got := h.texts(ref); len(got) != 0 {
						t.Fatalf("%s: still has %q", what, got)
					}
				}
				empty("cleared")
				if a.selected != ref || a.draft != "a draft" || a.errText != "" || a.mSheet {
					t.Errorf("selected %v, draft %q, error %q, sheet %v", a.selected, a.draft, a.errText, a.mSheet)
				}
				if got := h.rowKeys(); !a.mobile && len(got) != len(rows) {
					t.Errorf("rows %q, had %q", got, rows)
				}
				// A list from before the clear, and the one after it.
				for i := range stale {
					for j := range stale[i].Sessions {
						if stale[i].Name == ref.Group && stale[i].Sessions[j].Name == ref.Session {
							stale[i].Sessions[j].Title = "old secret plan"
						}
					}
				}
				a.setGroups(stale)
				empty("a late list")
				close(settle)
				h.drainUntil("settled", func() bool { return len(a.changes) == 0 })
				empty("settled")
				if want := "clear " + ref.String(); !slices.Equal(calls, []string{want, want}) {
					t.Errorf("calls %q", calls)
				}
				for r, n := range others {
					if m, err := a.be.History(context.Background(), r.Group, r.Session, 0); err != nil || len(m) != n {
						t.Errorf("%v has %d messages (%v), had %d", r, len(m), err, n)
					}
				}

				// The next message begins a new conversation.
				if err := a.be.Send(context.Background(), ref.Group, ref.Session, "hello again", nil); err != nil {
					t.Fatal(err)
				}
				h.drainUntil("the reply", func() bool { return len(h.texts(ref)) == 2 && !a.running() })
				if got := h.texts(ref); got[0] != "hello again" {
					t.Errorf("messages %q", got)
				}
			})
		}
	}
}

// A page loaded after the clear shows the session, empty.
func TestClearedAfterReload(t *testing.T) {
	be := mock.New(mock.Options{})
	for _, s := range []string{"triage", "default"} {
		if err := be.ClearSession(context.Background(), "main", s); err != nil {
			t.Fatal(err)
		}
	}
	h := newHarnessOn(t, be)
	for _, ref := range []Ref{{"main", "triage"}, {"main", "default"}} {
		h.app.Select(ref)
		h.drainUntil("the subscription", func() bool { return h.app.current() != nil && h.app.current().hasStats })
		if h.app.node(ref) == nil || len(h.texts(ref)) != 0 {
			t.Errorf("%v: node %v, texts %q", ref, h.app.node(ref), h.texts(ref))
		}
	}
	if m := h.app.node(Ref{"main", "triage"}).s.Mode; m != "confirm" {
		t.Errorf("mode %q", m)
	}
}

// Every session but a goal's can be cleared.
func TestClearOffered(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	a := h.app
	for _, tc := range []struct {
		ref  Ref
		want bool
	}{
		{Ref{"researcher", "papers"}, true}, {Ref{"codex", "default"}, true},
		{Ref{"main", "triage"}, true}, {Ref{"main", "default"}, true}, {Ref{"codex", "nope"}, false},
		{Ref{"researcher", "goal-btc-signal"}, false}, {Ref{"researcher", "goal-btc-signal-judge"}, false},
	} {
		a.clr = clrSession{}
		if a.AskClear(tc.ref); a.clr.open != tc.want {
			t.Errorf("%v: dialog %v, want %v", tc.ref, a.clr.open, tc.want)
		}
	}
	a.clr = clrSession{}
	a.panelOpen = true
	a.Select(Ref{"researcher", "goal-btc-signal"})
	h.measure()
	h.wantNoLabel("Clear session")
	a.Select(Ref{"main", "default"})
	h.measure()
	h.want("Clear session")
	h.wantNoLabel("Delete session")
}

// A turn, a decision and a goal block the clear and are named. Jobs go on.
func TestClearBlocked(t *testing.T) {
	ref := Ref{"researcher", "btc-signal"}
	for _, tc := range []struct {
		name, want string
		set        func(a *App, s *backend.Session)
	}{
		{"nothing", "", func(*App, *backend.Session) {}},
		{"decision", "a decision is open", func(_ *App, s *backend.Session) { s.Pending = 1 }},
		{"turn", "its turn is running", func(a *App, _ *backend.Session) {
			a.activity["researcher"] = actInfo{phase: "work", session: "btc-signal"}
		}},
		{"goal", "goal x is running", func(_ *App, s *backend.Session) {
			s.Goals = []backend.Goal{{Name: "x", Status: "running"}}
		}},
		{"job", "", func(_ *App, s *backend.Session) { s.Jobs = []backend.Job{{ID: "j1", Status: "running"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := make(chan string, 4)
			h, _ := sessHarness(t, 390, 844, func(op, _, _ string) error { sent <- op; return errors.New("no") })
			a := h.app
			s := &a.node(ref).s
			s.Goals, s.Jobs, s.Pending = nil, nil, 0
			tc.set(a, s)
			a.AskClear(ref)
			h.measure()
			if tc.want != "" {
				h.want("Still in use: " + tc.want + ".")
			}
			if tc.name == "job" {
				h.want("Its background jobs keep running.")
			}
			h.confirmClear() // a disabled button ignores it
			a.clearSession()
			h.tt.Frame()
			if a.clearing[ref] != (tc.want == "") || tc.want != "" && len(sent) != 0 {
				t.Errorf("under way %v, sent %d", a.clearing[ref], len(sent))
			}
		})
	}
}

// Cleared, but not back on the daemon's list: the dialog stays and says both,
// and the row goes, since the daemon has it no more.
func TestClearSecondStepFails(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			h, _ := sessHarness(t, sz.w, sz.h, func(op, _, _ string) error {
				if op == "clear" {
					return backend.ErrNotListed{Why: "session registry is full"}
				}
				return nil
			})
			a := h.app
			a.OpenAll()
			ref := Ref{"main", "triage"}
			a.node(ref).s.Pending = 0
			h.askClear(ref)
			h.confirmClear()
			h.drainUntil("the error", func() bool { return a.clr.err != "" })
			h.measure()
			h.want("The conversation is cleared, but the session is off the list: session registry is full. Create a session of the same name to have it back.")
			h.want("Files in the workspace and the other sessions stay.") // and not that this one does
			if bad := h.layoutProblems(); len(bad) > 0 {
				t.Error(strings.Join(bad, "\n"))
			}
			if a.listed(ref) || a.chats[ref] != nil || !a.listed(Ref{"main", "default"}) {
				t.Errorf("listed %v, chat %v", a.listed(ref), a.chats[ref] != nil)
			}
			h.click("Close")
			h.measure()
			if a.clr.open || a.errText != "" {
				t.Errorf("dialog %v, error %q", a.clr.open, a.errText)
			}
		})
	}
}

// A clear goes on when the dialog is closed: a list without the session, from
// a daemon that is about to list it again, does not take the row, and an
// error is told above the message box.
func TestClearInBackground(t *testing.T) {
	gate := make(chan error)
	h, _ := sessHarness(t, 1440, 900, func(string, string, string) error { return <-gate })
	a := h.app
	ref := Ref{"main", "triage"}
	a.node(ref).s.Pending = 0
	h.askClear(ref)
	h.confirmClear()
	h.tt.Frame()
	h.click("Close")
	h.tt.Frame()
	gs := a.rawGroups()
	for i := range gs {
		gs[i].Sessions = slices.DeleteFunc(gs[i].Sessions, func(s backend.Session) bool { return s.Name == "triage" })
	}
	a.setGroups(gs)
	if !a.listed(ref) || a.selected != ref || a.node(ref).s.Mode != "confirm" {
		t.Fatalf("listed %v, selected %v", a.listed(ref), a.selected)
	}
	gate <- errors.New("guest is gone")
	h.drainUntil("the error", func() bool { return a.errText != "" })
	if a.errText != "clear main/triage: guest is gone" || a.clearing[ref] || a.clr.open {
		t.Errorf("error %q, under way %v, dialog %v", a.errText, a.clearing[ref], a.clr.open)
	}
}

// Another client cleared the open session: its messages go here too.
func TestClearedElsewhere(t *testing.T) {
	h, _ := sessHarness(t, 390, 844, nil)
	a := h.app
	ref := Ref{"main", "triage"}
	a.Select(ref)
	h.drainUntil("messages", func() bool { return len(h.texts(ref)) > 0 })
	if err := a.be.(*mock.Mock).ClearSession(context.Background(), "main", "triage"); err != nil {
		t.Fatal(err)
	}
	a.apply(a.current(), backend.Event{T: backend.EvCleared, Group: "main", Session: "triage"})
	h.drainUntil("the new subscription", func() bool { return a.current().hasStats })
	if len(h.texts(ref)) != 0 || !a.listed(ref) || a.selected != ref {
		t.Errorf("texts %q, listed %v, selected %v", h.texts(ref), a.listed(ref), a.selected)
	}
}

// Clearing says when it has to start a stopped VM.
func TestClearStoppedVM(t *testing.T) {
	h := layoutHarness(t, 320, 640)
	h.app.AskClear(Ref{"builder", "kernel"})
	h.measure()
	h.want("The VM of builder is stopped. Clearing starts it, which takes a while.")
	if bad := h.layoutProblems(); len(bad) > 0 {
		t.Error(strings.Join(bad, "\n"))
	}
}
