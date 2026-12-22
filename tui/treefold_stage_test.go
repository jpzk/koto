package main

// treefold_stage_test.go: the staged unfold order of a tree row: → opens
// the group, then its conversation's goal sessions, then its job rows (jobs
// last); a stage with nothing in it is skipped. ← folds in reverse (jobs,
// goals, then the group), ctrl+t walks the same stages one per press and
// then folds everything, and the fold label counts only what is still
// hidden.

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func rowsDump(m Model) string { return strings.Join(rowIDs(m.treeRows()), "\n") }

// → on a collapsed group row: group, then goals, then jobs.
func TestRightOpensGoalsBeforeJobs(t *testing.T) {
	m := foldModel(t, "work", "", "")
	m.groupCollapsed["work"] = true
	m = pressKey(t, m, tea.KeyRight)
	if m.groupCollapsed["work"] || !hasRowJ(m, "work", "lab", "") {
		t.Fatalf("→ #1 must expand the group:\n%s", rowsDump(m))
	}
	if hasRowJ(m, "work", "goal-d", "") || hasRowJ(m, "work", "", "defjob") {
		t.Fatalf("→ #1 must not open goals or jobs:\n%s", rowsDump(m))
	}
	m = pressKey(t, m, tea.KeyRight)
	if !hasRowJ(m, "work", "goal-d", "") {
		t.Fatalf("→ #2 must open the goal sessions:\n%s", rowsDump(m))
	}
	if hasRowJ(m, "work", "", "defjob") {
		t.Fatalf("→ #2 opened jobs together with goals:\n%s", rowsDump(m))
	}
	m = pressKey(t, m, tea.KeyRight)
	if !hasRowJ(m, "work", "goal-d", "") || !hasRowJ(m, "work", "", "defjob") {
		t.Fatalf("→ #3 must open the jobs:\n%s", rowsDump(m))
	}
	// Nothing left: → is a no-op on the fold state.
	before := rowsDump(m)
	m = pressKey(t, m, tea.KeyRight)
	if rowsDump(m) != before {
		t.Fatalf("→ #4 changed the tree:\n%s", rowsDump(m))
	}
	if r := m.treeRows()[m.treeIdx]; r.group != "work" || r.session != "" || r.job != "" || r.def {
		t.Fatalf("cursor left the group row: %+v", r)
	}
}

// A conversation without goals opens its jobs on the first →, and one
// without jobs stops after its goals.
func TestRightSkipsEmptyStage(t *testing.T) {
	groups := map[string]GroupInfo{
		"main": {Running: true},
		"jobsonly": {Running: true, Sessions: []string{"s1"},
			Jobs: []JobInfo{{ID: "j1", Session: "s1", Status: "running", Started: 1}}},
		"goalsonly": {Running: true, Sessions: []string{"goal-g"}},
	}
	m := treeModel(t, groups, "jobsonly", "s1", "")
	m.processJobTransitions(m.groups)
	m = pressKey(t, m, tea.KeyRight)
	if !hasRowJ(m, "jobsonly", "s1", "j1") {
		t.Fatalf("→ on a goal-less session must open its jobs directly:\n%s", rowsDump(m))
	}
	if m.goalsOpen[sessKey("jobsonly", "s1")] {
		t.Fatal("empty goal stage was opened instead of skipped")
	}
	m = treeModel(t, groups, "goalsonly", "", "")
	m = pressKey(t, m, tea.KeyRight)
	if !hasRowJ(m, "goalsonly", "goal-g", "") {
		t.Fatalf("→ must open the goals:\n%s", rowsDump(m))
	}
	if m.jobsOpen[sessKey("goalsonly", "")] {
		t.Fatal("empty job stage was opened")
	}
	// A third press with no stage left on the group row must not open
	// anything, and ← then folds the goals in one step.
	m = pressKey(t, m, tea.KeyLeft)
	if hasRowJ(m, "goalsonly", "goal-g", "") || m.groupCollapsed["goalsonly"] {
		t.Fatalf("← must fold the goals only:\n%s", rowsDump(m))
	}
}

// ← folds in reverse: jobs, then goals, then the group.
func TestLeftFoldsJobsThenGoalsThenGroup(t *testing.T) {
	m := foldModel(t, "work", "", "")
	m.openFoldKey(sessKey("work", ""))
	if !hasRowJ(m, "work", "goal-d", "") || !hasRowJ(m, "work", "", "defjob") {
		t.Fatalf("fixture not fully open:\n%s", rowsDump(m))
	}
	m = pressKey(t, m, tea.KeyLeft)
	if hasRowJ(m, "work", "", "defjob") || !hasRowJ(m, "work", "goal-d", "") || m.groupCollapsed["work"] {
		t.Fatalf("← #1 must fold the jobs only:\n%s", rowsDump(m))
	}
	m = pressKey(t, m, tea.KeyLeft)
	if hasRowJ(m, "work", "goal-d", "") || m.groupCollapsed["work"] || !hasRowJ(m, "work", "lab", "") {
		t.Fatalf("← #2 must fold the goals only:\n%s", rowsDump(m))
	}
	m = pressKey(t, m, tea.KeyLeft)
	if !m.groupCollapsed["work"] {
		t.Fatalf("← #3 must collapse the group:\n%s", rowsDump(m))
	}
}

// ← on a job row folds its job list only (goals stay open) and re-anchors on
// the conversation; ← on the "default" row folds stage by stage and lands
// on the group row once the goals fold away.
func TestLeftOnChildRowsReanchors(t *testing.T) {
	m := foldModel(t, "work", "lab", "labjob")
	m = pressKey(t, m, tea.KeyLeft)
	if hasRowJ(m, "work", "lab", "labjob") || !hasRowJ(m, "work", "goal-x", "") {
		t.Fatalf("← on a job row must fold jobs only:\n%s", rowsDump(m))
	}
	if r := m.treeRows()[m.treeIdx]; r.session != "lab" || r.job != "" {
		t.Fatalf("cursor %+v, want the lab row", r)
	}

	m = foldModel(t, "work", "", "")
	m.openFoldKey(sessKey("work", ""))
	def := -1
	for i, r := range m.treeRows() {
		if r.group == "work" && r.def {
			def = i
		}
	}
	if def < 0 {
		t.Fatalf("no default row:\n%s", rowsDump(m))
	}
	m.treeIdx = def
	m.selectTreeRow(m.treeRows()[def])
	m = pressKey(t, m, tea.KeyLeft) // jobs
	m = pressKey(t, m, tea.KeyLeft) // goals: default row disappears
	if hasRowJ(m, "work", "goal-d", "") {
		t.Fatalf("goals still open:\n%s", rowsDump(m))
	}
	if r := m.treeRows()[m.treeIdx]; r.group != "work" || r.session != "" || r.def || r.job != "" {
		t.Fatalf("cursor %+v, want the work group row", r)
	}
}

// ctrl+t on a session row: goals, then jobs, then everything folds; on a
// goal-less row it opens the jobs on the first press.
func TestCtrlTCyclesStages(t *testing.T) {
	m := foldModel(t, "work", "lab", "")
	m = pressKey(t, m, tea.KeyCtrlT)
	if !hasRowJ(m, "work", "goal-x", "") || hasRowJ(m, "work", "lab", "labjob") {
		t.Fatalf("ctrl+t #1 must open goals only:\n%s", rowsDump(m))
	}
	m = pressKey(t, m, tea.KeyCtrlT)
	if !hasRowJ(m, "work", "lab", "labjob") {
		t.Fatalf("ctrl+t #2 must open jobs:\n%s", rowsDump(m))
	}
	m = pressKey(t, m, tea.KeyCtrlT)
	if hasRowJ(m, "work", "goal-x", "") || hasRowJ(m, "work", "lab", "labjob") {
		t.Fatalf("ctrl+t #3 must fold everything:\n%s", rowsDump(m))
	}
	// Mid-draft too (ctrl+t never edits the message).
	m.input.SetValue("draft")
	m = pressKey(t, m, tea.KeyCtrlT)
	if !hasRowJ(m, "work", "goal-x", "") || m.input.Value() != "draft" {
		t.Fatalf("ctrl+t mid-draft: goals=%v draft=%q", hasRowJ(m, "work", "goal-x", ""), m.input.Value())
	}
}

// The fold label names only the kinds still hidden at the current stage.
func TestFoldLabelShowsOnlyHiddenKinds(t *testing.T) {
	m := foldModel(t, "work", "lab", "")
	if got := m.foldLabel("work", "lab"); got != " (*1j 1g)" {
		t.Fatalf("folded label %q", got)
	}
	m = pressKey(t, m, tea.KeyRight) // goals open
	if got := m.foldLabel("work", "lab"); got != " (*1j)" {
		t.Fatalf("goals-open label %q, want \" (*1j)\"", got)
	}
	if row := stripANSI(m.renderTreeRow(treeRow{group: "work", session: "lab"}, false, true, false, iconPad)); strings.Contains(row, "1g") {
		t.Fatalf("row still counts the open goals: %q", row)
	}
	m = pressKey(t, m, tea.KeyRight) // jobs open
	if got := m.foldLabel("work", "lab"); got != "" {
		t.Fatalf("all-open label %q, want none", got)
	}
	m = pressKey(t, m, tea.KeyLeft) // jobs fold
	if got := m.foldLabel("work", "lab"); got != " (*1j)" {
		t.Fatalf("after ← label %q, want \" (*1j)\"", got)
	}
	// Jobs open while goals are folded (a goal appeared after the jobs
	// stage): only the goals are counted.
	m.goalsOpen = map[string]bool{}
	m.jobsOpen[sessKey("work", "lab")] = true
	if got := m.foldLabel("work", "lab"); got != " (*1g)" {
		t.Fatalf("jobs-open label %q, want \" (*1g)\"", got)
	}
	m = pressKey(t, m, tea.KeyRight) // the hidden goals are the next stage
	if !hasRowJ(m, "work", "goal-x", "") || m.foldLabel("work", "lab") != "" {
		t.Fatalf("→ did not open the late goals:\n%s", rowsDump(m))
	}
}

// Goal approvals roll up into the parent's "!N" while the GOALS are folded,
// whatever the job fold says; once the goals show, the goal row carries
// them.
func TestGoalPendingFollowsGoalFold(t *testing.T) {
	m := treeModel(t, goalGroups(), "alpha", "", "")
	m = apFeed(t, m, goalReq("g1", "Bash", 1000))
	m.jobsOpen[sessKey("alpha", "")] = true // jobs open, goals folded
	if n := m.pendingShown("alpha", ""); n != 1 {
		t.Fatalf("goals folded: parent shows !%d, want !1", n)
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "!1") {
		t.Fatalf("tree lacks the rolled-up !1:\n%s", v)
	}
	delete(m.jobsOpen, sessKey("alpha", ""))
	m.goalsOpen[sessKey("alpha", "")] = true // goals open, jobs folded
	if n := m.pendingShown("alpha", ""); n != 0 {
		t.Fatalf("goals open: parent shows !%d, want 0", n)
	}
}

// alt+shift+c collapse-all then expand-all keeps each conversation's own
// stage (goals-only stays goals-only).
func TestExpandAllKeepsStage(t *testing.T) {
	m := foldModel(t, "work", "lab", "")
	m = pressKey(t, m, tea.KeyRight) // lab: goals open, jobs folded
	m = altKey(t, m, 'C')
	if !m.groupCollapsed["work"] {
		t.Fatal("collapse-all did not collapse work")
	}
	m = altKey(t, m, 'C')
	if m.groupCollapsed["work"] || !hasRowJ(m, "work", "goal-x", "") || hasRowJ(m, "work", "lab", "labjob") {
		t.Fatalf("expand-all lost lab's goals-only stage:\n%s", rowsDump(m))
	}
}
