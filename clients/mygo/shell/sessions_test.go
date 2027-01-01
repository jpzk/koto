package shell

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// sessHarness is a harness whose changes settle only when the test says so,
// with a finger's or a mouse's layout. on answers the create and delete calls.
func sessHarness(t *testing.T, w, h int, on func(op, group, session string) error) (*harness, chan time.Time) {
	t.Helper()
	hs := newHarnessWith(t, mock.Options{OnSession: on})
	settle := make(chan time.Time)
	hs.app.settle = func(time.Duration) <-chan time.Time { return settle }
	hs.app.MeasureLayout()
	hs.tt.SetSize(w, h)
	hs.measure()
	return hs, settle
}

var bothLayouts = []struct {
	name string
	w, h int
}{{"desktop", 1440, 900}, {"phone", 390, 844}, {"small phone", 320, 640}}

func (h *harness) hasRow(key string) bool { return slices.Contains(h.rowKeys(), key) }

// askDelete opens the dialog as the operator does: the header's menu on the
// desktop, the session's sheet on the phone.
func (h *harness) askDelete(ref Ref) {
	h.t.Helper()
	h.app.Select(ref)
	h.tt.Frame()
	if h.app.mobile {
		h.app.OpenChat()
		h.tt.Frame()
		h.click("Context")
		h.measure()
		// The sheet is longer than a small phone.
		if r := h.app.rects["panel/delete"]; r[1]+r[3] > 600 {
			h.tt.Wheel(160, 400, 0, 2000)
			h.tt.Advance(time.Second)
			h.measure()
		}
		h.click("Delete session")
	} else {
		h.click("Session menu")
		h.tt.Frame()
		if err := h.tt.ChooseMenuItem("Delete session"); err != nil {
			h.t.Fatalf("menu %q: %v", h.tt.Menu(), err)
		}
	}
	h.measure()
	if d := h.app.Snapshot().Delete; d == nil || d.Ref != ref.String() {
		h.t.Fatalf("dialog %+v, want %s", d, ref)
	}
}

func TestSessionNames(t *testing.T) {
	h := newHarness(t, 0)
	for _, tc := range []struct{ name, want string }{
		{"", "Enter"}, {"default", "default"}, {"-", "default"}, {"goal-x", "goal loop"}, {"goal-", "goal loop"},
		{"triage", "already"}, {"-x", "letters"}, {"_x", "letters"}, {"a b", "letters"}, {"a/b", "letters"}, {"é", "letters"},
		{strings.Repeat("a", 33), "letters"}, {"a\n", "letters"},
		{strings.Repeat("a", 32), ""}, {"Review_2-b", ""}, {"goals", ""}, {"7", ""},
	} {
		got := h.app.nameProblem("main", tc.name)
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.name, got, tc.want)
		}
	}
	// A name that only a finished goal or a job still carries is free.
	h.app.node(Ref{"main", "triage"}).s.Gone = true
	if got := h.app.nameProblem("main", "triage"); got != "" {
		t.Errorf("a gone session's name: %q", got)
	}
}

// "+", a name and Enter make a session, which is then selected with the
// message box focused; the send that follows cannot overtake the create,
// since nothing can be written to the session before the daemon has it.
func TestCreateSession(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			gate := make(chan struct{})
			var calls []string
			h, _ := sessHarness(t, sz.w, sz.h, func(op, g, s string) error {
				calls = append(calls, op+" "+g+"/"+s)
				<-gate
				return nil
			})
			a := h.app
			was := a.selected
			a.showGroup("researcher") // the phone's "+" is its group's
			h.measure()
			h.click("New session in researcher")
			h.measure()
			h.want("Starts in plan: plans only.")
			if bad := h.layoutProblems(); len(bad) > 0 {
				t.Error(strings.Join(bad, "\n"))
			}
			// The field has the focus: typing goes there.
			h.tt.Type("goal-x")
			h.tt.Key(0, ui.KeyEnter)
			h.measure()
			if s := a.Snapshot().New; s == nil || !strings.Contains(s.Error, "goal loop") || s.Name != "goal-x" {
				t.Fatalf("form %+v, want an inline error", s)
			}
			a.newSess.name = ""
			h.measure()
			h.tt.Type("review")
			h.tt.Key(0, ui.KeyEnter)
			h.measure()
			if s := a.Snapshot().New; s == nil || !s.Busy || s.Error != "" {
				t.Fatalf("form %+v, want busy", s)
			}
			if a.selected != was || h.hasRow("s/researcher/review") {
				t.Fatalf("selected %v, rows %q before the daemon answered", a.selected, h.rowKeys())
			}
			close(gate)
			ref := Ref{"researcher", "review"}
			h.drainUntil("the new session", func() bool { return a.selected == ref })
			h.measure()
			if s := a.Snapshot(); s.New != nil || !h.hasRow("s/researcher/review") {
				t.Fatalf("form %+v, rows %q", s.New, h.rowKeys())
			}
			if a.mobile && a.Layout() != "mobile-chat" {
				t.Fatalf("layout %s", a.Layout())
			}
			if a.node(ref).s.Mode != "plan" {
				t.Errorf("mode %q", a.node(ref).s.Mode)
			}
			h.tt.Type("hello")
			h.tt.Frame()
			if a.draft != "hello" {
				t.Errorf("draft %q: the message box has no focus", a.draft)
			}
			if !slices.Equal(calls, []string{"create researcher/review"}) {
				t.Errorf("calls %q", calls)
			}
		})
	}
}

// A create that fails keeps the form and the name, and changes nothing.
func TestCreateFails(t *testing.T) {
	h, _ := sessHarness(t, 390, 844, func(string, string, string) error { return errors.New("session registry is full") })
	a, was := h.app, h.app.selected
	a.NewSession("main")
	a.newSess.name = " review "
	a.createSession()
	h.drainUntil("the error", func() bool { return a.newSess.err != "" })
	if f := a.newSess; !f.open || f.busy || f.name != "review" {
		t.Fatalf("form %+v", f)
	}
	h.want("session registry is full")
	if a.selected != was || h.hasRow("s/main/review") {
		t.Errorf("selected %v, rows %q", a.selected, h.rowKeys())
	}
	h.click("Cancel")
	h.measure()
	if a.newSess.open {
		t.Error("Cancel leaves the form open")
	}
}

// A group without plan says that the session runs tools unasked.
func TestCreateYoloNotice(t *testing.T) {
	h := layoutHarness(t, 390, 844)
	h.app.NewSession("codex")
	h.measure()
	h.want("Starts in yolo: tools run without asking. This group has no plan mode yet.")
}

// The delete is offered for a named session only; the rest is refused
// wherever it is asked for.
func TestDeleteOffered(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	a := h.app
	for _, tc := range []struct {
		ref  Ref
		want bool
	}{
		{Ref{"researcher", "papers"}, true}, {Ref{"codex", "tests"}, true},
		{Ref{"codex", "default"}, false}, {Ref{"codex", ""}, false}, {Ref{"codex", "nope"}, false},
		{Ref{"main", "triage"}, false}, {Ref{"main", "default"}, false},
		{Ref{"researcher", "goal-btc-signal"}, false}, {Ref{"researcher", "goal-btc-signal-judge"}, false},
		{Ref{"infrastructure-nightly-sweeps", "goal-port-audit"}, false},
	} {
		if got := a.deletable(tc.ref); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.ref, got, tc.want)
		}
		a.delSess = delSession{}
		if a.AskDelete(tc.ref); a.delSess.open != tc.want {
			t.Errorf("%v: dialog %v, want %v", tc.ref, a.delSess.open, tc.want)
		}
	}
	a.delSess = delSession{}
	a.Select(Ref{"main", "triage"})
	a.panelOpen = true
	h.measure()
	h.wantNoLabel("Delete session")
	a.Select(Ref{"researcher", "papers"})
	h.measure()
	h.want("Delete session")
}

// The dialog names the session, Cancel has the focus, and only a confirmed
// delete removes the row, with everything the client kept of the session.
func TestDeleteSession(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			gate := make(chan error)
			var calls []string
			h, settle := sessHarness(t, sz.w, sz.h, func(op, g, s string) error {
				if op == "create" {
					return nil
				}
				calls = append(calls, g+"/"+s)
				return <-gate
			})
			a := h.app
			store := MemStore{}
			a.SetStore(store)
			a.OpenAll()
			for _, n := range []string{"review", "sibling"} {
				a.NewSession("researcher")
				a.newSess.name = n
				a.createSession()
				h.drainUntil(n, func() bool { return a.selected.Session == n })
			}
			ref := Ref{"researcher", "review"}
			a.toggleFold("s/researcher/review")

			// Enter on the focused Cancel deletes nothing.
			h.askDelete(ref)
			h.want("Delete researcher/review?")
			h.want("The conversation and its transcript go for good. Files in the workspace stay.")
			if bad := h.layoutProblems(); len(bad) > 0 {
				t.Error(strings.Join(bad, "\n"))
			}
			h.tt.Key(0, ui.KeyEnter)
			h.measure()
			if a.delSess.open || len(calls) > 0 {
				t.Fatalf("Enter: dialog %v, calls %q; want it closed and none", a.delSess.open, calls)
			}

			// An error keeps the row and shows.
			h.askDelete(ref)
			a.SetDraft("for review")
			h.click("Delete")
			h.tt.Frame()
			if !a.delSess.busy || !a.listed(ref) {
				t.Fatalf("dialog %+v, listed %v", a.delSess, a.listed(ref))
			}
			gate <- errors.New("still in use: 1 queued in researcher")
			h.drainUntil("the error", func() bool { return a.delSess.err != "" })
			h.want("still in use: 1 queued in researcher")
			if !a.listed(ref) || a.selected != ref || a.draft != "for review" {
				t.Fatalf("listed %v, selected %v, draft %q after a refusal", a.listed(ref), a.selected, a.draft)
			}

			stale := a.rawGroups()
			h.click("Delete")
			gate <- nil
			h.drainUntil("the delete", func() bool { return !a.listed(ref) })
			if a.delSess.open || h.hasRow("s/researcher/review") || !h.hasRow("s/researcher/sibling") {
				t.Fatalf("dialog %v, rows %q", a.delSess.open, h.rowKeys())
			}
			if a.selected == ref || a.selected.Group != "researcher" && a.node(Ref{"researcher", "default"}) != nil {
				t.Errorf("selected %v", a.selected)
			}
			if a.draft != "" || a.chats[ref] != nil || !a.folded("s/researcher/review") || strings.Contains(store[OpenedKey], "review") {
				t.Errorf("left over: draft %q, chat %v, opened %q, stored %q", a.draft, a.chats[ref] != nil, a.opened, store[OpenedKey])
			}
			if a.errText != "" {
				t.Errorf("error %q after a delete that worked", a.errText)
			}
			// A list from before the delete does not bring it back.
			a.setGroups(stale)
			h.measure()
			if h.hasRow("s/researcher/review") {
				t.Error("a late list brought the session back")
			}
			// Once settled the daemon's list counts, and has it no more.
			close(settle)
			h.drainUntil("settled", func() bool { return len(a.changes) == 0 })
			if h.hasRow("s/researcher/review") || !h.hasRow("s/researcher/sibling") {
				t.Errorf("rows %q", h.rowKeys())
			}
			if !slices.Equal(calls, []string{"researcher/review", "researcher/review"}) {
				t.Errorf("calls %q", calls)
			}
		})
	}
}

// Work only the daemon knows of: the dialog says so, and a second tap deletes.
func TestDeleteBusy(t *testing.T) {
	n := 0
	h, _ := sessHarness(t, 390, 844, func(op, g, s string) error {
		if n++; n == 1 {
			return backend.ErrBusy{Why: "still in use: 1 queued in researcher"}
		}
		return nil
	})
	ref := Ref{"researcher", "btc-signal"}
	w := &h.app.node(ref).s
	w.Goals, w.Jobs, w.Pending = nil, nil, 0
	h.app.AskDelete(ref)
	h.measure()
	h.click("Delete")
	h.drainUntil("the refusal", func() bool { return h.app.delSess.inUse })
	h.measure()
	h.want("still in use: 1 queued in researcher")
	h.click("Delete anyway")
	h.drainUntil("the delete", func() bool { return !h.app.listed(ref) })
	if h.app.delSess.open || n != 2 {
		t.Fatalf("open %v after %d calls", h.app.delSess.open, n)
	}
}

// Live work does not keep a session: the dialog names it and asks again.
func TestDeleteBlocked(t *testing.T) {
	ref := Ref{"researcher", "btc-signal"}
	quiet := func(s *backend.Session) { s.Goals, s.Jobs, s.Pending = nil, nil, 0 }
	for _, tc := range []struct {
		name string
		set  func(a *App, s *backend.Session)
		want string
	}{
		{"nothing", func(*App, *backend.Session) {}, ""},
		{"decision", func(_ *App, s *backend.Session) { s.Pending = 1 }, "a decision is open"},
		{"turn", func(a *App, _ *backend.Session) {
			a.activity["researcher"] = actInfo{phase: "work", session: "btc-signal"}
		}, "its turn is running"},
		{"another turn", func(a *App, _ *backend.Session) {
			a.activity["researcher"] = actInfo{phase: "work", session: "papers"}
		}, ""},
		{"goal", func(_ *App, s *backend.Session) {
			s.Goals = []backend.Goal{{Name: "x", Status: "awaiting_approval"}}
		}, "goal x is awaiting approval"},
		{"paused goal", func(_ *App, s *backend.Session) { s.Goals = []backend.Goal{{Name: "x", Status: "paused"}} }, "goal x is paused"},
		{"met goal", func(_ *App, s *backend.Session) { s.Goals = []backend.Goal{{Name: "x", Status: "met"}} }, ""},
		{"job", func(_ *App, s *backend.Session) { s.Jobs = []backend.Job{{ID: "j1", Status: "running"}} }, "job j1 is running"},
		{"done job", func(_ *App, s *backend.Session) { s.Jobs = []backend.Job{{ID: "j1", Status: "done"}} }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := make(chan string, 4)
			h, _ := sessHarness(t, 390, 844, func(op, g, s string) error { sent <- op; return errors.New("no") })
			a := h.app
			quiet(&a.node(ref).s)
			tc.set(a, &a.node(ref).s)
			if got := strings.Join(a.liveWork(ref), ", "); got != tc.want {
				t.Fatalf("live %q, want %q", got, tc.want)
			}
			a.AskDelete(ref)
			h.measure()
			if tc.want != "" {
				h.want("Still in use: " + tc.want + ".")
			}
			if tc.want == "" {
				h.wantNoLabel("Delete anyway")
				h.click("Delete")
			} else {
				h.click("Delete anyway")
			}
			h.drainUntil("the answer", func() bool { return a.delSess.err != "" })
			if len(sent) != 1 {
				t.Errorf("%d deletes sent, want 1", len(sent))
			}
		})
	}
}

// Deleting says when it may start a stopped VM.
func TestDeleteStoppedVM(t *testing.T) {
	h := layoutHarness(t, 320, 640)
	h.app.AskDelete(Ref{"builder", "kernel"})
	h.measure()
	h.want("The VM of builder is stopped. Deleting may start it.")
}

// A session deleted elsewhere goes with the next list; who had it open is
// told, and gets the group's default session, not a chat that would create
// it again.
func TestDeletedElsewhere(t *testing.T) {
	h := layoutHarness(t, 390, 844)
	a := h.app
	ref := Ref{"codex", "tests"}
	a.Select(ref)
	a.OpenChat()
	a.OpenInbox()
	gs := a.rawGroups()
	for i := range gs {
		gs[i].Sessions = slices.DeleteFunc(slices.Clone(gs[i].Sessions), func(s backend.Session) bool { return gs[i].Name == "codex" && s.Name == "tests" })
	}
	a.setGroups(gs)
	h.measure()
	if a.selected != (Ref{"codex", "default"}) || a.mobileChat || !a.inboxOpen {
		t.Errorf("selected %v, chat %v, inbox %v", a.selected, a.mobileChat, a.inboxOpen)
	}
	if a.errText != "codex/tests was deleted" {
		t.Errorf("error %q", a.errText)
	}
}

// A new session holds its place against a list from before it, and a goal of
// a deleted session stays in the tree.
func TestLateLists(t *testing.T) {
	h, _ := sessHarness(t, 1440, 900, nil)
	a := h.app
	before := a.rawGroups()
	a.NewSession("researcher")
	a.newSess.name = "review"
	a.createSession()
	h.drainUntil("created", func() bool { return a.selected.Session == "review" })
	a.setGroups(before)
	if !h.hasRow("s/researcher/review") || a.selected.Session != "review" {
		t.Errorf("rows %q, selected %v", h.rowKeys(), a.selected)
	}
	a.changes[Ref{"researcher", "btc-signal"}] = &change{dead: true}
	a.setGroups(before)
	if keys := h.rowKeys(); slices.Contains(keys, "s/researcher/btc-signal") || !slices.Contains(keys, "o/researcher/btc-signal") {
		t.Errorf("rows %q, want the goal without its session", keys)
	}
}

// "+" is a finger wide and high on the phone, and beside the fold target.
func TestPlusTarget(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		if h.app.mobile { // one "+" by the group's name
			if r := h.app.rects["m/new"]; r[2] < TouchTarget || r[3] < TouchTarget {
				t.Errorf("%d: + is %v x %v", sz.w, r[2], r[3])
			}
			continue
		}
		n := 0
		for name, r := range h.app.rects {
			g, ok := strings.CutPrefix(name, "plus/")
			if !ok {
				continue
			}
			n++
			if f := h.app.rects["fold/g/"+g]; f[0]+f[2] > r[0] {
				t.Errorf("%d: %s starts at %v, in the fold target that ends at %v", sz.w, name, r[0], f[0]+f[2])
			}
		}
		if n != 5 {
			t.Errorf("%d: %d plus buttons", sz.w, n)
		}
	}
}
