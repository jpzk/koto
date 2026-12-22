package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestOriginE2ELiveRender is the render half of the real-VM origin e2e
// (origin-check, 2026-12-22): it installs a List response captured from a
// live daemon (`koto ctl list` output, path in ORIGIN_E2E_LIST) into the
// model exactly as listCmd does, unfolds every conversation, prints the tree
// and asserts each job row sits under the row of its JobInfo.Session and
// each live goal sits under its recorded origin. Expected placements come
// from ORIGIN_E2E_EXPECT: "group/session/jobid" lines the tree must render
// (session "" = the group row) plus "goal group/goal-x/parent" lines
// (parent "default" = the default row). Opt-in: without ORIGIN_E2E_LIST it
// is not part of the unit suite (the CI regression tests are
// TestJobAndGoalOriginPlacementEveryKind and TestJobOriginEdgeCases).
func TestOriginE2ELiveRender(t *testing.T) {
	path := os.Getenv("ORIGIN_E2E_LIST")
	if path == "" {
		t.Skip("live e2e harness: set ORIGIN_E2E_LIST (bin/e2e-origin.sh)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatal(err)
	}
	raw, _ := resp["groups"].(map[string]any)
	m := newModel("", 200000)
	m.width, m.height = 200, 80
	m.groups = parseListGroups(raw)
	m.processJobTransitions(m.groups)
	// A finished job (the spawn sub-agents are done by snapshot time) is
	// drawn only for its linger window after the TUI sees it finish. The
	// snapshot is one instant, so treat every finished job as just finished
	// and assert where it is drawn during that window. Status is in the log.
	for g, gi := range m.groups {
		for _, j := range gi.Jobs {
			if j.Status != "running" {
				m.jobDoneAt[jobKey(g, j.ID)] = time.Now()
			}
		}
	}
	for g, gi := range m.groups {
		for _, s := range append([]string{""}, gi.Sessions...) {
			m.jobsOpen[sessKey(g, s)] = true
			m.goalsOpen[sessKey(g, s)] = true
		}
	}
	rows := m.treeRows()
	var dump strings.Builder
	for _, r := range rows {
		line := stripANSI(m.renderTreeRow(r, false, false, false, iconPad))
		dump.WriteString(r.branch + "|" + r.group + "/" + r.session + "/" + r.job)
		if r.def {
			dump.WriteString(" [default-row]")
		}
		dump.WriteString("  " + strings.TrimSpace(line) + "\n")
	}
	t.Logf("tree:\n%s", dump.String())
	depth := func(i int) int { return len([]rune(rows[i].branch)) }
	find := func(g, s, j string, def bool) int {
		for i, r := range rows {
			if r.group == g && r.session == s && r.job == j && r.def == def {
				return i
			}
		}
		return -1
	}
	// parentOf: nearest row above i with depth exactly depth(i)-3.
	parentOf := func(i int) int {
		for k := i - 1; k >= 0; k-- {
			if depth(k) == depth(i)-3 {
				return k
			}
		}
		return -1
	}
	n := 0
	for _, ln := range strings.Split(os.Getenv("ORIGIN_E2E_EXPECT"), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		n++
		if strings.HasPrefix(ln, "goal ") {
			p := strings.SplitN(strings.TrimPrefix(ln, "goal "), "/", 3)
			gi := find(p[0], p[1], "", false)
			if gi < 0 {
				t.Errorf("goal row %s missing", ln)
				continue
			}
			pi := parentOf(gi)
			want := find(p[0], p[2], "", false)
			if p[2] == "default" {
				want = find(p[0], "", "", true)
			}
			if pi < 0 || pi != want {
				t.Errorf("%s: parent row %d, want %d", ln, pi, want)
			} else {
				t.Logf("PLACED %s", ln)
			}
			continue
		}
		p := strings.SplitN(ln, "/", 3)
		ji := find(p[0], p[1], p[2], false)
		if ji < 0 {
			t.Errorf("job row %s missing", ln)
			continue
		}
		pi := parentOf(ji)
		if pi != find(p[0], p[1], "", false) {
			t.Errorf("%s: parent row %d is not its session row", ln, pi)
		} else {
			t.Logf("PLACED job %s", ln)
		}
		for _, r := range rows {
			if r.job == p[2] && r.session != p[1] {
				t.Errorf("job %s also under %q", p[2], r.session)
			}
		}
	}
	if n == 0 {
		t.Fatal("ORIGIN_E2E_EXPECT empty: nothing asserted")
	}
}
