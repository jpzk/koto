package shell

import (
	"fmt"

	"github.com/egoist/mygo/ui"
)

// Status rule (one rule, used by the sidebar buckets, the rows, the
// header, the mobile thread header and the right panel):
//
// A session has three independent states, each labelled by name so they
// never read as one another:
//
//   - VM:   "VM running" / "VM stopped"   (its group's VM, Group.Running)
//   - turn: "turn running" / "turn idle"  (this session's own turn; the
//     daemon names the session in its activity event, or the chat's turn
//     state is TurnRunning)
//   - goal: "goal running"                (a goal this session set is
//     planning/running, or its goal-<name> session's turn runs)
//
// plus "decision N": N tool calls of the turn wait for the operator.
//
// A stopped VM runs nothing: the daemon pauses its running/planning goals
// on stop (daemon goalPauseOnStop, PausedReason "stopped") and its jobs die
// with the VM. So on a stopped VM turn and goal are idle, and a stale
// "running" goal/job status (an event that raced the stop) is drawn as
// "VM stopped" (shownStatus), never as running.
//
// Bucket: Working ⇔ VM running ∧ (turn running ∨ goal running ∨ decision
// pending). Everything else is Settled.
//
// Priority (one status per row, also the header text):
// decision > VM stopped or provider retry > turn running (clock) > goal
// running > unread (rows only) > age.
type SessState struct {
	VM      bool // the group's VM runs
	Turn    bool // this session's turn runs
	Goal    bool // a goal this session set moves
	Pending int  // tool calls waiting for the operator
	Last    float64
}

// Working is the bucket rule.
func (s SessState) Working() bool { return s.VM && (s.Turn || s.Goal || s.Pending > 0) }

// VMLabel is the panel's VM state.
func (s SessState) VMLabel() string {
	if s.VM {
		return "VM running"
	}
	return "VM stopped"
}

// State derives the session's SessState from what the client knows.
func (a *App) State(ref Ref) SessState {
	st := SessState{VM: true}
	if g := a.group(ref.Group); g != nil {
		st.VM = g.Running
	}
	sn := a.node(ref)
	if sn != nil {
		st.Pending = sn.s.Pending
		st.Last = a.sessionLast(sn)
	}
	if !st.VM {
		return st
	}
	st.Turn = a.sessionWorking(ref)
	if sn != nil {
		for _, gl := range sn.s.Goals {
			if a.goalWorking(ref.Group, gl) {
				st.Goal = true
			}
		}
	}
	return st
}

// statusText is the header's one short status, by the same priority as the
// rows (rowStatus); kind names the branch. The live line in the chat has
// the phase and its details.
func (a *App) statusText(ref Ref, st SessState) (kind, txt string) {
	switch {
	case st.Pending > 0:
		return "decision", fmt.Sprintf("decision %d", st.Pending)
	case !st.VM:
		return "vm", "VM stopped"
	case st.Turn && a.activity[ref.Group].phase == "retry":
		return "retry", "retrying"
	case st.Turn:
		if clock := a.treeBusy(ref.Group); clock != "" {
			return "running", "running " + clock
		}
		return "running", "running"
	case st.Goal:
		return "goal", "goal running"
	case st.Last > 0:
		return "age", "idle · " + ago(a.now(), st.Last)
	}
	return "new", "idle"
}

// statusColor: a decision and trouble stand out in the header, the rest is
// muted.
func statusColor(t *ui.Theme, kind string) ui.Color {
	switch kind {
	case "decision":
		return t.Warning
	case "vm", "retry":
		return t.Danger
	}
	return t.TextMuted
}

// vmUp: the group's VM runs (unknown groups count as up).
func (a *App) vmUp(group string) bool {
	g := a.group(group)
	return g == nil || g.Running
}

// shownStatus is a goal's or job's status as drawn: on a stopped VM nothing
// runs, so a stale "running"/"planning" reads "VM stopped" (rule above).
func (a *App) shownStatus(group, status string) string {
	switch status {
	case "running", "planning":
		if !a.vmUp(group) {
			return "VM stopped"
		}
	}
	return status
}
