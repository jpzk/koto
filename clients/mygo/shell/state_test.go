package shell

import (
	"strings"
	"testing"
)

// The one status rule (state.go): Working ⇔ VM running ∧ (turn ∨ goal ∨
// decision); a stopped VM runs nothing; the header, the panel and the row
// agree for every session of the mock.
func TestStatusRule(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	for _, cd := range h.app.cards() {
		st := cd.st
		if !st.VM && (st.Turn || st.Goal) {
			t.Errorf("%s: VM stopped but turn %v goal %v", cd.s.ref, st.Turn, st.Goal)
		}
		want := st.VM && (st.Turn || st.Goal || st.Pending > 0)
		if st.Working() != want {
			t.Errorf("%s: Working %v, rule says %v", cd.s.ref, st.Working(), want)
		}
		txt, _ := h.app.SessionStatus(cd.s.ref)
		switch {
		case st.Pending > 0:
			if !strings.HasPrefix(txt, "decision") {
				t.Errorf("%s: header %q, want decision", cd.s.ref, txt)
			}
		case st.Turn:
			if strings.Contains(txt, "idle") {
				t.Errorf("%s: turn runs but header %q", cd.s.ref, txt)
			}
		case st.Goal:
			if txt != "turn idle · goal running" {
				t.Errorf("%s: header %q, want turn idle · goal running", cd.s.ref, txt)
			}
		case !st.VM:
			if txt != "VM stopped" {
				t.Errorf("%s: header %q, want VM stopped", cd.s.ref, txt)
			}
		default:
			if !strings.HasPrefix(txt, "turn idle") {
				t.Errorf("%s: header %q, want turn idle…", cd.s.ref, txt)
			}
		}
	}
	// builder's VM is stopped in the mock (with a stale "running" goal):
	// it is Settled, never Working, and says VM stopped.
	b := h.app.State(Ref{"builder", "goal-mygo-web"})
	if b.VM || b.Working() {
		t.Errorf("builder state %+v, want VM stopped, not working", b)
	}
	// researcher's default session set a running goal: the header and the
	// panel both name the states.
	r := Ref{"researcher", "btc-signal"}
	h.app.selected, h.app.hasSel = r, true
	h.app.panelOpen = true
	h.tt.Frame()
	txt, _ := h.app.SessionStatus(r)
	h.want(txt)
	h.want("VM running")
	h.want("goal running")
}
