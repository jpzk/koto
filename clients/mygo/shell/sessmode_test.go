package shell

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// modeHarness shows ref's chat, idle and without a decision. Every change
// asks on.
func modeHarness(t *testing.T, w, h int, ref Ref, on func(op, g, s string) error) (*harness, chan time.Time) {
	t.Helper()
	hs, settle := sessHarness(t, w, h, on)
	hs.app.Select(ref)
	hs.app.OpenChat()
	hs.app.node(ref).s.Pending = 0
	hs.drainUntil("the chat", func() bool { return hs.app.current().turn != "" })
	hs.measure()
	return hs, settle
}

// modeIs checks the mode in the message box.
func (h *harness) modeIs(want string) {
	h.t.Helper()
	h.measure()
	r := h.markRect("composer/mode")
	for _, s := range h.tt.Texts() {
		if f, ok := h.tt.Find(s); ok && s == want && f.X >= r.X && f.X+f.W <= r.X+r.W && f.Y >= r.Y && f.Y+f.H <= r.Y+r.H {
			return
		}
	}
	h.t.Errorf("the chip is not %q; texts %q", want, h.tt.Texts())
}

func inside(in, out ui.Rect) bool {
	return in.X >= out.X-.5 && in.Y >= out.Y-.5 && in.X+in.W <= out.X+out.W+.5 && in.Y+in.H <= out.Y+out.H+.5
}

var modeTriage = Ref{"main", "triage"}

// The chip opens three rows with a line each: a sheet on the bottom of the
// phone, a popover above the chip on the desktop. Escape, back, the current
// mode and a press beside it change nothing.
func TestModePicker(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			h, _ := modeHarness(t, sz.w, sz.h, modeTriage, func(op, g, s string) error {
				t.Errorf("asked the daemon: %s %s/%s", op, g, s)
				return nil
			})
			a := h.app
			h.modeIs("Confirm")
			for _, tc := range []struct {
				name string
				do   func()
			}{
				{"Escape", func() { h.tt.Key(0, ui.KeyEscape) }},
				{"back", func() { a.Back() }},
				{"the current mode", func() { h.tapMark("modepick/confirm") }},
				{"beside it", func() { h.tt.ClickAt(float32(sz.w)/2, 100) }},
			} {
				h.tapMark("composer/mode")
				h.measure()
				p, chip := h.markRect("modepick"), h.markRect("composer/mode")
				if a.mobile && (p.X != 0 || p.W != float32(sz.w) || near(p.Y+p.H, float32(sz.h)) == false || p.Y < float32(sz.h)/3) {
					t.Errorf("sheet %+v, want it on the bottom", p)
				}
				if !a.mobile && (p.Y+p.H > chip.Y || chip.Y-p.Y-p.H > 12 || !near(p.X, chip.X) || p.W > 300) {
					t.Errorf("popover %+v, want it above the chip %+v", p, chip)
				}
				last := float32(0)
				for _, mc := range []struct{ mode, name, line string }{{"plan", "Plan", "Read and plan only"}, {"confirm", "Confirm", "Ask before each tool"}, {"yolo", "Yolo", "Run without asking"}} {
					r := h.markRect("modepick/" + mc.mode)
					if !inside(r, p) || r.Y < last || r.H < TouchTarget {
						t.Errorf("%s at %+v in %+v", mc.mode, r, p)
					}
					last = r.Y + r.H
					l, ok := h.tt.Find(mc.line)
					if !ok || !inside(l, r) {
						t.Errorf("%s: no line %q in its row; texts %q", mc.mode, mc.line, h.tt.Texts())
					}
				}
				// The current mode's name is as bright as another's, on its fill.
				if on, off := h.brightest("confirm", "Ask before each tool"), h.brightest("plan", "Read and plan only"); on < off*4/5 {
					t.Errorf("the current mode's name has brightness %d, another's %d", on, off)
				}
				tc.do()
				h.measure()
				h.tt.Frame()
				if a.mode.open || a.mode.ask || a.Layout() == "mobile-tree" {
					t.Fatalf("%s: picker %v, question %v, layout %s", tc.name, a.mode.open, a.mode.ask, a.Layout())
				}
				a.clock = func(now time.Time) func() time.Time { return func() time.Time { return now } }(a.now().Add(time.Minute))
				h.modeIs("Confirm")
			}
		})
	}
}

// The chip and the rows have the old mode until the daemon has confirmed, and
// the box says that it waits. Then the new mode shows, and a list from before
// does not undo it. The other sessions keep theirs.
func TestModeAfterAck(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			gate, calls := make(chan error), make(chan string, 4)
			h, settle := modeHarness(t, sz.w, sz.h, modeTriage, func(op, g, s string) error { calls <- op + " " + g + "/" + s; return <-gate })
			a := h.app
			others := map[Ref]string{}
			for _, r := range a.Sessions() {
				if r != modeTriage {
					others[r] = a.node(r).s.Mode
				}
			}
			stale := a.rawGroups()
			h.tapMark("composer/mode")
			h.tapMark("modepick/plan")
			if got := <-calls; got != "mode plan main/triage" {
				t.Errorf("call %q", got)
			}
			h.modeIs("Confirm")
			h.want("Changing to Plan, waiting for the daemon")
			h.want("Mode: Confirm, changing to Plan")
			if bad := h.layoutProblems(); len(bad) > 0 {
				t.Error(strings.Join(bad, "\n"))
			}
			early := a.rawGroups() // the daemon lists it before it answers
			for i := range early {
				for j := range early[i].Sessions {
					if early[i].Name == "main" && early[i].Sessions[j].Name == "triage" {
						early[i].Sessions[j].Mode = "plan"
					}
				}
			}
			a.setGroups(early)
			h.modeIs("Confirm")
			if m := a.node(modeTriage).s.Mode; m != "confirm" {
				t.Errorf("the row has %q before the answer", m)
			}
			h.tapMark("composer/mode") // not twice
			if a.mode.open {
				t.Error("the picker opens while a change is under way")
			}

			gate <- nil
			h.drainUntil("the answer", func() bool { return a.modeWaits(modeTriage) == "" })
			h.modeIs("Plan")
			h.wantNoLabel("Changing to Plan, waiting for the daemon")
			a.setGroups(stale)
			h.modeIs("Plan")
			close(settle)
			h.drainUntil("the list", func() bool { return len(a.mode.calls) == 0 })
			h.modeIs("Plan")
			for r, m := range others {
				if got := a.node(r).s.Mode; got != m {
					t.Errorf("%v is in %q, was in %q", r, got, m)
				}
			}
			if a.errText != "" {
				t.Errorf("error %q", a.errText)
			}
		})
	}
}

// An error shows and the old mode stays.
func TestModeError(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			h, _ := modeHarness(t, sz.w, sz.h, modeTriage, func(string, string, string) error { return errors.New("guest is gone") })
			h.tapMark("composer/mode")
			h.tapMark("modepick/plan")
			h.drainUntil("the error", func() bool { return h.app.errText != "" })
			h.modeIs("Confirm")
			h.want("error: mode of main/triage: guest is gone")
			h.drainUntil("the list", func() bool { return len(h.app.mode.calls) == 0 })
			h.modeIs("Confirm")
			h.tapMark("composer/mode") // and it can be tried again
			h.markRect("modepick/plan")
		})
	}
}

// Yolo asks with No focused; only Yes sends it, for this session.
func TestModeYoloAsks(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			calls := make(chan string, 4)
			h, _ := modeHarness(t, sz.w, sz.h, modeTriage, func(op, g, s string) error { calls <- op + " " + g + "/" + s; return nil })
			a := h.app
			ask := func() {
				t.Helper()
				h.tapMark("composer/mode")
				h.tapMark("modepick/yolo")
				h.measure()
				h.want("Run tools without asking?")
				h.want("Only for main/triage.")
				if !h.tt.Focused("No") || h.tt.Focused("Yes") {
					t.Error("the focus is not on No")
				}
				if _, cuts := a.rects["mode/cuts"]; cuts {
					t.Error("idle, and it says that work is stopped")
				}
				if r := h.markRect("dialog/mode"); r.X < 0 || r.X+r.W > float32(sz.w) {
					t.Errorf("dialog %+v", r)
				}
			}
			for name, no := range map[string]func(){
				"Enter":  func() { h.tt.Key(0, ui.KeyEnter) }, // on No
				"Escape": func() { h.tt.Key(0, ui.KeyEscape) },
				"No":     func() { h.tapMark("modeask/no") },
			} {
				ask()
				no()
				h.measure()
				if a.mode.ask || len(a.mode.calls) != 0 || len(calls) != 0 {
					t.Fatalf("%s: question %v, calls %d", name, a.mode.ask, len(calls))
				}
				h.modeIs("Confirm")
			}
			ask()
			h.tapMark("modeask/yes")
			if got := <-calls; got != "mode yolo main/triage" {
				t.Errorf("call %q", got)
			}
			h.drainUntil("the answer", func() bool { return a.modeWaits(modeTriage) == "" })
			h.modeIs("Yolo")
		})
	}
}

// While a turn runs or a decision is open, any change first says what it
// stops. Nothing goes before Yes.
func TestModeDuringTurn(t *testing.T) {
	for _, sz := range bothLayouts {
		for _, tc := range []struct {
			name, to string
			set      func(a *App)
		}{
			{"turn", "plan", func(a *App) { a.current().turn = backend.TurnRunning }},
			{"decision", "plan", func(a *App) { a.node(modeTriage).s.Pending = 1 }},
			{"yolo", "yolo", func(a *App) { a.current().turn = backend.TurnRunning }},
		} {
			t.Run(sz.name+" "+tc.name, func(t *testing.T) {
				calls := make(chan string, 4)
				h, _ := modeHarness(t, sz.w, sz.h, modeTriage, func(op, _, _ string) error { calls <- op; return nil })
				a := h.app
				tc.set(a)
				h.measure() // Interrupt moves the chip
				for _, button := range []string{"modeask/no", "modeask/yes"} {
					h.tapMark("composer/mode")
					h.tapMark("modepick/" + tc.to)
					h.measure()
					h.want("The running work is stopped and begun again in " + tc.to + " mode. Open approvals are denied.")
					if len(calls) != 0 || len(a.mode.calls) != 0 {
						t.Fatal("sent before the answer")
					}
					h.tapMark(button)
				}
				if got := <-calls; got != "mode "+tc.to {
					t.Errorf("call %q", got)
				}
			})
		}
	}
}

// Only what the group has is offered; where nothing can be changed, a goal's
// sessions and an older bridge, the chip still shows the mode.
func TestModeOffered(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		a.Select(Ref{"codex", "default"})
		a.OpenChat()
		h.modeIs("Yolo")
		h.tapMark("composer/mode")
		h.markRect("modepick/yolo")
		for _, m := range []string{"plan", "confirm"} {
			if _, ok := a.rects["modepick/"+m]; ok {
				t.Errorf("%d: codex offers %s", sz.w, m)
			}
		}
		h.want("The provider of codex has no other mode yet.")
		a.mode.open = false

		for _, tc := range []struct {
			ref  Ref
			chip string
			set  func()
		}{
			{Ref{"researcher", "goal-btc-signal"}, "", func() {}},
			{Ref{"researcher", "papers"}, "", func() { a.group("researcher").Modes = nil }},
		} {
			tc.set()
			a.Select(tc.ref)
			a.OpenChat()
			h.modeIs(modeName(a.node(tc.ref).s.Mode))
			h.tapMark("composer/mode")
			a.PickMode(false)
			if a.mode.open {
				t.Errorf("%d: %v can be changed", sz.w, tc.ref)
			}
		}
	}
}

// The mode row of the session's panel opens the same picker.
func TestModePanelRow(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			h, _ := modeHarness(t, sz.w, sz.h, modeTriage, nil)
			a := h.app
			a.panelOpen, a.mSheet = true, true
			h.measure()
			h.tapMark("moderow")
			h.measure()
			p := h.markRect("modepick")
			if !inside(p, ui.Rect{W: float32(sz.w), H: float32(sz.h)}) {
				t.Errorf("picker %+v outside the window", p)
			}
			h.tapMark("modepick/plan")
			h.drainUntil("the answer", func() bool { return a.node(modeTriage).s.Mode == "plan" })
			h.measure()
			h.want("Mode: Plan")
		})
	}
}

// The picker goes with what it belongs to.
func TestModePickerGoes(t *testing.T) {
	for _, sz := range bothLayouts {
		h, _ := modeHarness(t, sz.w, sz.h, modeTriage, nil)
		h.tapMark("composer/mode")
		h.app.Select(Ref{"main", "default"})
		h.measure()
		if h.app.mode.open || h.app.dialogOpen() {
			t.Errorf("%s: open for another session", sz.name)
		}
		h.app.Select(modeTriage)
		h.measure()
		h.tapMark("composer/mode")
		h.app.OpenInbox()
		h.measure()
		if !h.app.mobile && h.app.mode.open {
			t.Errorf("%s: open behind the inbox", sz.name)
		}
	}
}

// The message box holds the chip beside everything else: nothing overlaps or
// leaves the window, and the draft keeps room, at rest, in a turn and while a
// change is under way.
func TestModeComposerRoom(t *testing.T) {
	for _, sz := range []struct{ w, h int }{{320, 640}, {375, 667}, {390, 844}, {1440, 900}} {
		for _, turn := range []string{backend.TurnIdle, backend.TurnRunning} {
			for _, waits := range []bool{false, true} {
				h, _ := modeHarness(t, sz.w, sz.h, modeTriage, nil)
				a := h.app
				a.SetPicker(func(func(string, []byte, error)) {})
				a.current().turn = turn
				if waits {
					a.mode.calls = map[Ref]*modeCall{modeTriage: {shows: "confirm", to: "plan", waits: true}}
				}
				h.measure()
				name := fmt.Sprintf("%d %s, waits %v", sz.w, turn, waits)
				least := float32(70)
				if a.mobile && turn == backend.TurnIdle {
					least = 95
				}
				if a.composerBox.W < least {
					t.Errorf("%s: %.0f for the draft, want %.0f", name, a.composerBox.W, least)
				}
				var in []ui.Rect
				for _, m := range []string{"attach", "mode", "interrupt", "send"} {
					if m == "interrupt" && turn == backend.TurnIdle {
						continue
					}
					r := h.markRect("composer/" + m)
					if a.mobile && (r.H < TouchTarget || r.W < TouchTarget) {
						t.Errorf("%s: %s is %+v", name, m, r)
					}
					in = append(in, r)
				}
				if a.mobile {
					in = append(in, a.composerBox)
				}
				// On the left, right after the attach button.
				if at, chip := h.markRect("composer/attach"), h.markRect("composer/mode"); chip.X < at.X+at.W-.5 || chip.X-at.X-at.W > 12 {
					t.Errorf("%s: chip %+v, attach %+v", name, chip, at)
				}
				slices.SortFunc(in, func(p, q ui.Rect) int { return int(p.X - q.X) })
				for i, r := range in {
					if r.X < 0 || r.X+r.W > float32(sz.w) || i > 0 && in[i-1].X+in[i-1].W > r.X+.5 {
						t.Errorf("%s: %+v overlaps or is outside", name, in)
						break
					}
				}
			}
		}
	}
}

// brightest is the brightest pixel of a mode's name in the picker, which
// stands above its line.
func (h *harness) brightest(mode, line string) int {
	h.t.Helper()
	r := h.markRect("modepick/" + mode)
	l, ok := h.tt.Find(line)
	if !ok {
		h.t.Fatalf("no %q", line)
	}
	img, most := h.tt.Image(), 0
	for y := int(r.Y) + 2; y < int(l.Y); y++ {
		for x := int(l.X); x < int(l.X+l.W); x++ {
			p := img.RGBAAt(x, y)
			most = max(most, int(p.R)+int(p.G)+int(p.B))
		}
	}
	return most
}
