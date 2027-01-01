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

// secondClient is a second client of h's daemon, or the same one after a reload.
// st is its browser's storage.
func (h *harness) secondClient(w, hh int, st Store) *harness {
	h.t.Helper()
	n := &harness{t: h.t, q: make(chan func(), 4096)}
	n.app = New(h.app.be, func(fn func()) { n.q <- fn })
	if st != nil {
		n.app.SetStore(st)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.t.Cleanup(cancel)
	n.tt = ui.NewTester(n.app.View, w, hh)
	n.app.clock = h.app.clock
	n.app.Start(ctx)
	n.drainUntil("the list and the first session", func() bool {
		ch := n.app.current()
		return n.app.loaded && ch != nil && ch.hasUse && ch.turn != ""
	})
	n.app.MeasureLayout()
	n.measure()
	return n
}

// pin changes a pin as the UI does and waits until h's list has it.
func (h *harness) pin(ref Ref, group, on bool) {
	h.t.Helper()
	h.app.togglePin(ref, group)
	h.drainUntil("the pin of "+ref.String(), func() bool { return !h.app.pins.busy && h.app.pinned(ref, group) == on })
	h.measure()
}

// message is something new in ref, as the daemon's next list says it.
func (h *harness) message(ref Ref, at time.Time) {
	gs := h.app.rawGroups()
	for i := range gs {
		for j := range gs[i].Sessions {
			if gs[i].Name == ref.Group && gs[i].Sessions[j].Name == ref.Session {
				gs[i].Sessions[j].Last = float64(at.Unix())
			}
		}
	}
	h.app.setGroups(gs)
	h.measure()
}

func (h *harness) wantPinned(refs ...string) {
	h.t.Helper()
	if got := h.app.Snapshot().Pinned; !slices.Equal(got, refs) {
		h.t.Errorf("pinned %q, want %q", got, refs)
	}
}

// Without pins the desktop's list is the tree and nothing else, with or
// without a daemon that keeps them; a pinned session keeps its place in it.
func TestPinnedSectionDesktop(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	a := h.app
	plain := h.rowKeys()
	rects := map[string][4]float32{}
	for k, r := range a.rects {
		rects[k] = r
	}
	if _, ok := rects["pinned"]; ok {
		t.Fatal("a section without a pin")
	}

	papers, disk := Ref{"researcher", "papers"}, Ref{"infrastructure-nightly-sweeps", "disk"}
	h.pin(papers, false, true)
	h.pin(disk, false, true)
	h.wantPinned("researcher/papers", "infrastructure-nightly-sweeps/disk")
	if got := h.rowKeys(); !slices.Equal(got, plain) {
		t.Errorf("the tree changed:\n%q\n%q", got, plain)
	}
	head, one, two := a.rects["pinned"], a.rects["row/pin:"+papers.String()], a.rects["row/pin:"+disk.String()]
	top := func(rects map[string][4]float32) float32 {
		y := float32(1e9)
		for name, r := range rects {
			if strings.HasPrefix(name, "group/") {
				y = min(y, r[1])
			}
		}
		return y
	}
	if s := rects["search"]; top(rects) > s[1]+s[3]+2*sp2 {
		t.Errorf("without pins the first group starts at %v, the search ends at %v", top(rects), s[1]+s[3])
	}
	first := top(a.rects)
	if !(head[1] < one[1] && one[1] < two[1] && two[1]+two[3] <= first) || one[2] == 0 {
		t.Errorf("section at %v, %v, %v, the first group at %v", head, one, two, first)
	}
	h.want("researcher/papers · claude-opus-5 · medium") // the group's name is on the row
	if bad := h.layoutProblems(); len(bad) > 0 {
		t.Error(strings.Join(bad, "\n"))
	}

	// Others are active: the pins stay where they are. A folded group hides
	// none of them.
	h.message(Ref{"codex", "docs"}, a.now())
	h.message(disk, a.now())
	h.wantPinned("researcher/papers", "infrastructure-nightly-sweeps/disk")
	a.toggleFold("g/researcher")
	h.measure()
	if a.rects["row/pin:"+papers.String()][2] == 0 || a.rects["row/"+papers.String()][2] != 0 {
		t.Error("the section does not outlive the fold")
	}
	a.toggleFold("g/researcher")
	h.measure()

	// A tap opens it.
	r := a.rects["row/pin:"+papers.String()]
	h.tt.ClickAt(r[0]+40, r[1]+r[3]/2)
	h.tt.Frame()
	if a.selected != papers {
		t.Errorf("selected %v", a.selected)
	}
}

// The section's row counts what is under the session, which it does not show.
func TestPinnedRowStatus(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	h.pin(Ref{"researcher", "btc-signal"}, false, true)
	if h.app.rects["slot/pin:researcher/btc-signal/decision"][2] == 0 {
		t.Error("the plan that waits under the session does not show")
	}
	h.pin(Ref{"builder", "kernel"}, false, true)
	if h.app.rects["slot/pin:builder/kernel/vm"][2] == 0 {
		t.Error("the stopped VM does not show")
	}
}

// Pin and unpin from the header's menu on the desktop and from the sheet on
// the phone, with the same words; the list is as before after it.
func TestPinSessionByHand(t *testing.T) {
	ref := Ref{"researcher", "papers"}
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			h := layoutHarness(t, sz.w, sz.h)
			h.app.Select(ref)
			h.measure()
			before := h.rowKeys()
			choose := func(word string) {
				t.Helper()
				if !h.app.mobile {
					h.click("Session menu")
					h.tt.Frame()
					if err := h.tt.ChooseMenuItem(word); err != nil {
						t.Fatalf("%v: menu %q", err, h.tt.Menu())
					}
				} else {
					h.app.OpenChat()
					h.app.OpenSheet()
					h.measure()
					if r := h.app.rects["panel/pin"]; r[3] < TouchTarget {
						t.Errorf("the row is %v", r)
					} else if r[1]+r[3] > float32(sz.h) {
						h.tt.Wheel(160, 400, 0, 2000)
						h.tt.Advance(time.Second)
						h.measure()
					}
					h.click(word)
				}
				h.drainUntil(word, func() bool { return !h.app.pins.busy && h.app.pinned(ref, false) == (word == "Pin session") })
				h.app.mobileChat, h.app.mSheet = false, false
				h.measure()
			}
			choose("Pin session")
			h.wantPinned(ref.String())
			if h.app.mobile {
				if got := h.rowKeys(); got[0] != "s/researcher/papers" {
					t.Errorf("pinned, the group's list is %q", got)
				}
				if h.app.rects["pinned/"+ref.String()][2] == 0 {
					t.Error("no pin on the row")
				}
				if bad := h.layoutProblems(); len(bad) > 0 {
					t.Error(strings.Join(bad, "\n"))
				}
			}
			choose("Unpin session")
			h.wantPinned()
			if got := h.rowKeys(); !slices.Equal(got, before) {
				t.Errorf("unpinned, the list is\n%q, before\n%q", got, before)
			}
		})
	}
}

// The pins are the daemon's: another client sees them at once, one that loads
// the page later too, in the same order, and a deleted session's is gone.
func TestPinsSharedAndKept(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	phone := h.secondClient(390, 844, MemStore{})
	h.pin(Ref{"researcher", "papers"}, false, true)
	h.pin(Ref{"builder", ""}, true, true)
	h.pin(Ref{"main", "notes"}, false, true)
	want := []string{"researcher/papers", "main/notes"}
	phone.drainUntil("the pins on the phone", func() bool { return len(phone.app.Snapshot().Pinned) == 2 })
	for name, c := range map[string]*harness{"desktop": h, "phone": phone, "desktop reloaded": h.secondClient(1440, 900, nil), "phone reloaded": h.secondClient(390, 844, MemStore{})} {
		if got := c.app.Snapshot().Pinned; !slices.Equal(got, want) {
			t.Errorf("%s: pinned %q, want %q", name, got, want)
		}
		if g := c.app.menuGroups()[0]; g.name != "builder" || g.pin == 0 {
			t.Errorf("%s: the menu starts with %+v", name, g)
		}
	}
	if err := h.app.be.(*mock.Mock).DeleteSession(context.Background(), "researcher", "papers", false); err != nil {
		t.Fatal(err)
	}
	h.drainUntil("the delete", func() bool { return h.app.node(Ref{"researcher", "papers"}) == nil })
	h.wantPinned("main/notes")
}

// A daemon from before there were pins: nothing offers one, and the lists work.
func TestPinsOldDaemon(t *testing.T) {
	for _, sz := range bothLayouts {
		h := newHarnessWith(t, mock.Options{NoPins: true})
		h.app.MeasureLayout()
		h.tt.SetSize(sz.w, sz.h)
		h.measure()
		h.app.togglePin(Ref{"main", "triage"}, false) // must not even ask
		if h.app.pins.busy {
			t.Errorf("%s: asks an old daemon", sz.name)
		}
		if !h.app.mobile {
			h.click("Session menu")
			h.tt.Frame()
			if m := strings.Join(h.tt.Menu(), "|"); strings.Contains(m, "Pin") || !strings.Contains(m, "New session") {
				t.Errorf("menu %q", m)
			}
			continue
		}
		h.app.OpenGroupMenu()
		h.measure()
		if got := h.app.Snapshot().GroupMenu; len(got) != 3 {
			t.Errorf("menu %q", got)
		}
		h.wantNoLabel("More for main")
		r := h.app.rects["menu/researcher"]
		f := h.finger(ui.Rect{X: r[0], Y: r[1], W: r[2], H: r[3]}, 0)
		h.tt.Advance(2 * pinHold)
		h.tt.Frame()
		h.wantNoLabel("Pin researcher")
		f.up()
		h.measure()
		if got := h.app.Snapshot(); got.Group != "researcher" || got.GroupMenu != nil {
			t.Errorf("a long tap shows %q, menu %q", got.Group, got.GroupMenu)
		}
		h.app.Select(Ref{"main", "triage"})
		h.app.OpenChat()
		h.app.OpenSheet()
		h.measure()
		if _, ok := h.app.rects["panel/pin"]; ok {
			t.Error("the sheet offers a pin")
		}
	}
}

// Not offered for a goal's session; a refusal says why and changes nothing.
func TestPinRefusedInShell(t *testing.T) {
	h := newHarnessWith(t, mock.Options{OnPin: func(string, string, bool) error { return errors.New("no room") }})
	if h.app.canPin(Ref{"builder", "goal-mygo-web"}, false) {
		t.Error("a goal's session can be pinned")
	}
	h.app.togglePin(Ref{"main", "triage"}, false)
	h.drainUntil("the refusal", func() bool { return !h.app.pins.busy })
	h.want("Not changed: no room")
	h.wantPinned()
}

func TestByPin(t *testing.T) {
	in := []int64{0, 7, 0, 2, 9}
	slices.SortStableFunc(in, byPin)
	if !slices.Equal(in, []int64{2, 7, 9, 0, 0}) {
		t.Errorf("%v", in)
	}
}

var _ backend.PinBackend = spyBackend{}
