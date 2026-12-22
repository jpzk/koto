package main

import (
	"strings"
	"testing"
)

// origin-check edge cases (2026-12-22): pin what the tree does when a job's
// or goal's origin row is gone.
//   - origin named session deleted: its still-running job is adopted by the
//     group row (default conversation); a goal set from it loses its parent
//     is adopted by the "default" row (foldGoals), like default-origin goals.
//   - goal finished (goal session no longer listed): its running job is
//     adopted by the group row too.
//   - VM restart: jobs relabelled "orphaned" are not running, have no linger
//     timestamp, and so are not rendered at all.
//   - two live sessions: each job stays under its own row only.
func TestJobOriginEdgeCases(t *testing.T) {
	m := newModel("", 200000)
	m.width, m.height = 200, 40
	jobs := []JobInfo{
		{ID: "gonejob1", Session: "triage", Status: "running", Started: 1},   // triage deleted
		{ID: "goaldone", Session: "goal-old", Status: "running", Started: 2}, // goal finished
		{ID: "orphan01", Session: "alpha", Status: "orphaned", Started: 3},   // VM restart
		{ID: "alphajob", Session: "alpha", Status: "running", Started: 4},
		{ID: "betajob1", Session: "beta", Status: "running", Started: 5},
	}
	m.groups = map[string]GroupInfo{
		"main": {Running: true},
		"work": {Running: true, Sessions: []string{"alpha", "beta", "goal-x"}, Jobs: jobs,
			// goal-x was set from triage, which is gone now.
			SessionOrigins: map[string]string{"goal-x": "triage"}},
	}
	m.processJobTransitions(m.groups)
	for _, s := range []string{"", "alpha", "beta", "goal-x"} {
		m.jobsOpen[sessKey("work", s)] = true
		m.goalsOpen[sessKey("work", s)] = true
	}
	rows := m.treeRows()
	ids := strings.Join(rowIDs(rows), "\n")
	find := func(job string) int {
		n, at := 0, -1
		for i, r := range rows {
			if r.group == "work" && r.job == job {
				n, at = n+1, i
			}
		}
		if n > 1 {
			t.Fatalf("job %s rendered %d times:\n%s", job, n, ids)
		}
		return at
	}
	grp := rowIndex(rows, "work", "", "")
	al, be, gx := rowIndex(rows, "work", "alpha", ""), rowIndex(rows, "work", "beta", ""), rowIndex(rows, "work", "goal-x", "")
	if grp < 0 || al < 0 || be < 0 || gx < 0 {
		t.Fatalf("missing session rows:\n%s", ids)
	}
	depth := func(i int) int { return len([]rune(rows[i].branch)) }
	under := func(job string, parent int) {
		t.Helper()
		j := find(job)
		if j < 0 {
			t.Fatalf("job %s not rendered:\n%s", job, ids)
		}
		if j <= parent || depth(j) != depth(parent)+3 {
			t.Errorf("job %s at row %d depth %d, want child of row %d (depth %d):\n%s",
				job, j, depth(j), parent, depth(parent), ids)
		}
	}
	under("gonejob1", grp) // deleted origin -> group row
	under("goaldone", grp) // finished goal -> group row
	under("alphajob", al)
	under("betajob1", be)
	if find("orphan01") >= 0 {
		t.Errorf("orphaned job rendered after restart:\n%s", ids)
	}
	def := -1
	for i, r := range rows {
		if r.group == "work" && r.def {
			def = i
		}
	}
	if def < 0 || !(def < gx && depth(gx) == depth(def)+3 && gx < al) {
		t.Errorf("goal-x with deleted origin should be adopted by the default row:\n%s", ids)
	}
}
