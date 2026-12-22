package main

import (
	"strings"
	"testing"
)

// origin-check (2026-12-22): every origin kind lands under its own row once
// the tree is unfolded. Default-session jobs hang off the group row (the
// group row IS the default conversation); named and goal session jobs nest
// one level below their session row. A goal set from a named session nests
// under it with its jobs below the goal; a goal set from a goal session
// arrives with origin "" (the daemon folds goal-* origins in
// resolveGoalOrigin) and so nests under the "default" row, as does its job.
func TestJobAndGoalOriginPlacementEveryKind(t *testing.T) {
	m := newModel("", 200000)
	m.width, m.height = 200, 40
	jobs := []JobInfo{
		{ID: "defjob01", Session: "", Status: "running", Started: 1},
		{ID: "trijob01", Session: "triage", Status: "running", Started: 2},
		{ID: "gxjob001", Session: "goal-x", Status: "running", Started: 3},
		{ID: "gyjob001", Session: "goal-y", Status: "running", Started: 4},
	}
	m.groups = map[string]GroupInfo{
		"main": {Running: true},
		"work": {Running: true, Sessions: []string{"triage", "goal-x", "goal-y"}, Jobs: jobs,
			// goal-x set from triage; goal-y set from inside goal-x -> origin
			// folded to default, which SessionOrigins omits.
			SessionOrigins: map[string]string{"goal-x": "triage"}},
	}
	m.processJobTransitions(m.groups)
	for _, s := range []string{"", "triage", "goal-x", "goal-y"} {
		m.jobsOpen[sessKey("work", s)] = true
		m.goalsOpen[sessKey("work", s)] = true
	}
	rows := m.treeRows()
	ids := strings.Join(rowIDs(rows), "\n")
	idx := func(s, j string) int {
		i := rowIndex(rows, "work", s, j)
		if i < 0 {
			t.Fatalf("row work/%s/%s missing:\n%s", s, j, ids)
		}
		return i
	}
	depth := func(i int) int { return len([]rune(rows[i].branch)) }
	def := -1
	for i, r := range rows {
		if r.group == "work" && r.def {
			def = i
		}
	}
	if def < 0 {
		t.Fatalf("no default row:\n%s", ids)
	}
	// The group row itself is the default conversation: its jobs hang off it
	// directly; the separate "default" row only carries default-origin goals.
	grp := idx("", "")
	if rows[grp].def || grp > def {
		t.Fatalf("group row not before the default row:\n%s", ids)
	}
	tri, gx, gy := idx("triage", ""), idx("goal-x", ""), idx("goal-y", "")
	// Jobs: one level under their own session row, never adopted elsewhere.
	for _, c := range []struct {
		sess, job string
		parent    int
	}{{"", "defjob01", grp}, {"triage", "trijob01", tri}, {"goal-x", "gxjob001", gx}, {"goal-y", "gyjob001", gy}} {
		j := idx(c.sess, c.job)
		if j <= c.parent || depth(j) != depth(c.parent)+3 {
			t.Errorf("job %s (session %q) at row %d depth %d; parent row %d depth %d:\n%s",
				c.job, c.sess, j, depth(j), c.parent, depth(c.parent), ids)
		}
		for _, r := range rows {
			if r.job == c.job && r.session != c.sess {
				t.Errorf("job %s also rendered under %q", c.job, r.session)
			}
		}
	}
	// Goals: goal-x under triage, goal-y (set from a goal) under default.
	if !(tri < gx && depth(gx) == depth(tri)+3) {
		t.Errorf("goal-x not nested under its origin triage:\n%s", ids)
	}
	if !(def < gy && depth(gy) == depth(def)+3 && gy < tri) {
		t.Errorf("goal-y (origin folded to default) not under the default row:\n%s", ids)
	}
}
