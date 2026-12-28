package shell

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

var treeNow = time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)

func goalsOf(names ...string) (out []backend.Goal) {
	for _, n := range names {
		out = append(out, backend.Goal{Name: n, Status: "running", Iteration: 1, Max: 4})
	}
	return out
}

func jobsOf(ids ...string) (out []backend.Job) {
	for _, id := range ids {
		id, st, _ := strings.Cut(id, ":")
		if st == "" {
			st = "running"
		}
		out = append(out, backend.Job{ID: id, Status: st})
	}
	return out
}

// treeApp is an app over groups, without a backend.
func treeApp(groups ...backend.Group) *App {
	a := New(nil, nil)
	a.clock = func() time.Time { return treeNow }
	a.setGroups(groups)
	return a
}

// outline draws a tree as text, two spaces a level.
func outline(ns []*treeNode) string {
	var b strings.Builder
	var walk func(n *treeNode, in string)
	walk = func(n *treeNode, in string) {
		name := map[nodeKind]string{kindGroup: "group " + n.group, kindSession: "session " + sessionName(n.ref.Session), kindJudge: "judge " + n.ref.Session}[n.kind]
		if n.kind == kindGoal {
			name = "goal " + n.goal.Name
		}
		b.WriteString(in + name + "\n")
		for _, j := range n.jobs {
			b.WriteString(in + "  job " + j.ID + "\n")
		}
		if s := tally(n.done); s != "" {
			b.WriteString(in + "  (" + s + ")\n")
		}
		for _, k := range n.kids {
			walk(k, in+"  ")
		}
	}
	for _, n := range ns {
		walk(n, "")
	}
	return b.String()
}

// A job and a goal sit under what started them; without it in the list they
// go to the nearest ancestor that is.
func TestTreeNesting(t *testing.T) {
	withJobs(t)
	type S = backend.Session
	for _, c := range []struct {
		name    string
		stopped bool
		s       []S
		want    string
	}{
		{"a session's job", false, []S{{Name: "", Jobs: jobsOf("j1")}}, `
group g
  session default
    job j1`},
		{"a goal's job is under the goal, not the session", false, []S{{Name: "", Goals: goalsOf("x"), Jobs: jobsOf("own")}, {Name: "goal-x", Jobs: jobsOf("j1")}}, `
group g
  session default
    job own
    goal x
      job j1`},
		{"the judge is a row of the goal, its jobs are the goal's", false, []S{{Name: "", Goals: goalsOf("x")}, {Name: "goal-x", Jobs: jobsOf("w")}, {Name: "goal-x-judge", Jobs: jobsOf("r")}}, `
group g
  session default
    goal x
      job w
      job r
      judge goal-x-judge`},
		{"the judge's session listed first", false, []S{{Name: "goal-x-judge", Jobs: jobsOf("r")}, {Name: "goal-x"}, {Name: "", Goals: goalsOf("x")}}, `
group g
  session default
    goal x
      job r
      judge goal-x-judge`},
		{"a goal set from a goal", false, []S{{Name: "", Goals: goalsOf("x")}, {Name: "goal-x", Goals: goalsOf("y")}, {Name: "goal-y", Jobs: jobsOf("j1")}}, `
group g
  session default
    goal x
      goal y
        job j1`},
		{"a goal set from a judge", false, []S{{Name: "", Goals: goalsOf("x")}, {Name: "goal-x-judge", Goals: goalsOf("y")}}, `
group g
  session default
    goal x
      judge goal-x-judge
      goal y`},
		{"a finished goal still listed keeps its jobs", false, []S{{Name: "", Goals: []backend.Goal{{Name: "x", Status: "met"}}},
			{Name: "goal-x", Gone: true, Jobs: jobsOf("j1", "j2:done")}, {Name: "goal-x-judge", Gone: true, Jobs: jobsOf("j3:orphaned", "j4:done")}}, `
group g
  session default
    goal x
      job j1
      (2 done · 1 orphaned)`},
		{"orphan job of a goal that is not listed", false, []S{{Name: ""}, {Name: "goal-old", Gone: true, Jobs: jobsOf("j1", "j2:done")}}, `
group g
  job j1
  (1 done)
  session default`},
		{"orphan goal of a removed session, with its job", false, []S{{Name: ""}, {Name: "removed", Gone: true, Goals: goalsOf("x")}, {Name: "goal-x", Jobs: jobsOf("j1")}}, `
group g
  session default
  goal x
    job j1`},
		{"a goal session without its goal is a session", false, []S{{Name: ""}, {Name: "goal-x", Jobs: jobsOf("j1")}}, `
group g
  session goal-x
    job j1
  session default`},
		{"a session called judge is only a session", false, []S{{Name: ""}, {Name: "code-judge", Jobs: jobsOf("j1")}}, `
group g
  session code-judge
    job j1
  session default`},
		{"a goal named foo-judge keeps its own session", false, []S{{Name: "", Goals: goalsOf("foo", "foo-judge")}, {Name: "goal-foo"}, {Name: "goal-foo-judge", Jobs: jobsOf("j1")}}, `
group g
  session default
    goal foo
    goal foo-judge
      job j1`},
		{"two goals of one name: the live one has the session", false, []S{{Name: "", Goals: []backend.Goal{{Name: "x", Status: "running"}, {Name: "x", Status: "met"}}}, {Name: "goal-x", Jobs: jobsOf("j1")}}, `
group g
  session default
    goal x
      job j1
    goal x`},
		{"goals that name each other", false, []S{{Name: ""}, {Name: "goal-x", Goals: goalsOf("y")}, {Name: "goal-y", Goals: goalsOf("x"), Jobs: jobsOf("j1")}}, `
group g
  session default
  goal x
    goal y
      job j1`},
		{"a goal that names itself", false, []S{{Name: "goal-x", Goals: goalsOf("x"), Jobs: jobsOf("j1")}}, `
group g
  goal x
    job j1`},
		{"a stopped VM runs no job", true, []S{{Name: "", Jobs: jobsOf("j1", "j2:done")}}, `
group g
  session default
    (1 done · 1 stopped)`},
	} {
		a := treeApp(backend.Group{Name: "g", Running: !c.stopped, Sessions: c.s})
		if got, want := outline(a.tree()), strings.TrimPrefix(c.want, "\n")+"\n"; got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, got, want)
		}
	}
}

// Nothing vanishes and nothing doubles, whatever names what: every goal, job
// and listed session of random groups is in the tree once.
func TestTreeLosesNothing(t *testing.T) {
	withJobs(t)
	names := []string{"", "s1", "s2", "goal-a", "goal-b", "goal-c", "goal-a-judge", "goal-b-judge", "goal-z", "goal-z-judge"}
	for seed := range int64(3000) {
		r := rand.New(rand.NewSource(seed))
		var ss []backend.Session
		want := map[string]int{}
		for i, n := range names {
			if n != "" && r.Intn(3) == 0 {
				continue
			}
			s := backend.Session{Name: n, Gone: n != "" && r.Intn(3) == 0}
			for _, g := range []string{"a", "b", "c", "a-judge"} {
				if r.Intn(6) == 0 {
					s.Goals = append(s.Goals, backend.Goal{Name: g, Status: []string{"running", "met"}[r.Intn(2)]})
					want["goal "+g]++
				}
			}
			for k := range r.Intn(3) {
				id := fmt.Sprintf("j%d-%d", i, k)
				s.Jobs = append(s.Jobs, backend.Job{ID: id, Status: []string{"running", "done"}[r.Intn(2)]})
				want["job "+id]++
			}
			if !s.Gone {
				want["session "+n]++
			}
			ss = append(ss, s)
		}
		a := treeApp(backend.Group{Name: "g", Running: true, Sessions: ss})
		got, keys := map[string]int{}, map[string]bool{}
		opens := map[string]bool{} // sessions a row opens
		var walk func(n *treeNode)
		walk = func(n *treeNode) {
			if keys[n.key] {
				t.Fatalf("seed %d: two rows have the key %s", seed, n.key)
			}
			keys[n.key] = true
			if n.kind == kindGoal {
				got["goal "+n.goal.Name]++
			}
			if n.sess != nil {
				opens[n.ref.Session] = true
			}
			for _, j := range append(slices.Clone(n.jobs), n.done...) {
				got["job "+j.ID]++
			}
			for _, k := range n.kids {
				walk(k)
			}
		}
		for _, n := range a.tree() {
			walk(n)
		}
		for k, n := range want {
			if s, ok := strings.CutPrefix(k, "session "); ok {
				if !opens[s] {
					t.Fatalf("seed %d: no row opens session %q:\n%s", seed, s, outline(a.tree()))
				}
			} else if got[k] != n {
				t.Fatalf("seed %d: %s is there %d times, want %d:\n%s", seed, k, got[k], n, outline(a.tree()))
			}
		}
	}
}

// A folded row, at every level, shows the most urgent state it hides:
// decision > error > running > unread; its own when that is as urgent.
func TestFoldedRowStatus(t *testing.T) {
	withJobs(t)
	type S = backend.Session
	last := float64(treeNow.Add(-3 * time.Minute).Unix())
	paused := func(names ...string) (out []backend.Goal) {
		for _, n := range names {
			out = append(out, backend.Goal{Name: n, Status: "paused", Max: 4})
		}
		return out
	}
	plan := []backend.Goal{{Name: "x", Status: "awaiting_approval"}}
	retry := actInfo{phase: "retry", session: "goal-x"}
	for _, c := range []struct {
		name    string
		stopped bool
		act     actInfo
		s       []S
		want    string // the texts of g, its default session, goal x, folded
	}{
		{"nothing", false, actInfo{}, []S{{Goals: paused("x"), Last: last}, {Name: "goal-x"}}, "|3m|paused"},
		{"unread", false, actInfo{}, []S{{Goals: paused("x"), Last: last}, {Name: "goal-x"}, {Name: "goal-x-judge", Unread: 2}}, "2|2|2"},
		{"unread adds up", false, actInfo{}, []S{{Goals: paused("x"), Unread: 1}, {Name: "goal-x", Unread: 4}, {Name: "goal-x-judge", Unread: 2}}, "7|7|6"},
		{"running over unread", false, actInfo{}, []S{{Goals: paused("x"), Unread: 1}, {Name: "goal-x", Unread: 4, Jobs: jobsOf("j")}}, "running|running|running"},
		{"error over running", false, retry, []S{{Goals: paused("x")}, {Name: "goal-x", Jobs: jobsOf("j")}}, "retrying|retrying|retrying"},
		{"decision over error", false, retry, []S{{Goals: paused("x", "y")}, {Name: "goal-x", Goals: nil}, {Name: "goal-x-judge", Pending: 2}}, "Decision 2|Decision 2|Decision 2"},
		{"decisions add up", false, actInfo{}, []S{{Goals: plan, Pending: 1}, {Name: "goal-x", Pending: 2}, {Name: "t", Pending: 1}}, "Decision 5|Decision 4|Decision 3"},
		{"a plan to approve is a decision", false, actInfo{}, []S{{Goals: plan, Last: last}}, "Decision 1|Decision 1|Decision 1"},
		{"a nested goal's judge", false, actInfo{}, []S{{Goals: paused("x")}, {Name: "goal-x", Goals: paused("y")}, {Name: "goal-y"}, {Name: "goal-y-judge", Pending: 1}}, "Decision 1|Decision 1|Decision 1"},
		{"a stopped VM", true, actInfo{}, []S{{Goals: goalsOf("x"), Jobs: jobsOf("j"), Last: last}}, "VM stopped|3m|stopped"},
		{"a decision over a stopped VM", true, actInfo{}, []S{{Goals: plan, Last: last}}, "Decision 1|Decision 1|Decision 1"},
	} {
		a := treeApp(backend.Group{Name: "g", Running: !c.stopped, Sessions: c.s})
		if c.act.phase != "" {
			a.activity["g"] = c.act
		}
		a.OpenAll()
		open := a.tree()[0]
		if got := a.status(open).kind; got != "" && got != "vm" {
			t.Errorf("%s: the open group shows %q, its rows show that themselves", c.name, got)
		}
		var got []string
		for _, k := range []string{"g/g", "s/g/default", "o/g/x"} {
			n := findNode(a.tree(), k)
			if n == nil {
				t.Fatalf("%s: no row %s", c.name, k)
			}
			a.toggleFold(k)
			got = append(got, a.status(n).txt)
			a.toggleFold(k)
		}
		if s := strings.Join(got, "|"); s != c.want {
			t.Errorf("%s: folded rows show %q, want %q", c.name, s, c.want)
		}
	}
}

func findNode(ns []*treeNode, key string) *treeNode {
	for _, n := range ns {
		if n.key == key {
			return n
		}
		if k := findNode(n.kids, key); k != nil {
			return k
		}
	}
	return nil
}

// Groups and sessions: with a decision or activity first, then by the
// latest message, main first among equals; the order holds while the
// operator is on the list.
func TestTreeOrder(t *testing.T) {
	withJobs(t)
	at := func(min int) float64 { return float64(treeNow.Add(-time.Duration(min) * time.Minute).Unix()) }
	type S = backend.Session
	grp := func(name string, ss ...S) backend.Group {
		return backend.Group{Name: name, Running: true, Sessions: ss}
	}
	order := func(a *App) string {
		var out []string
		for _, g := range a.tree() {
			s := g.group
			for _, k := range g.kids {
				s += " " + sessionName(k.ref.Session)
			}
			out = append(out, s)
		}
		return strings.Join(out, ", ")
	}
	a := treeApp(
		grp("a", S{Name: "", Last: at(9)}, S{Name: "x", Last: at(1)}, S{Name: "y", Last: at(30), Jobs: jobsOf("j")}),
		grp("b", S{Name: "", Last: at(50), Pending: 1}),
		grp("c", S{Name: "", Last: at(7)}),
		grp("d", S{Name: "x"}, S{Name: ""}),
		grp("main", S{Name: ""}),
	)
	if got, want := order(a), "a y x default, b default, c default, main default, d default x"; got != want {
		t.Fatalf("order %q, want %q", got, want)
	}
	// c starts to work and d gets a session: held, nothing moves, the new
	// row comes last.
	next := []backend.Group{
		grp("a", S{Name: "", Last: at(0)}, S{Name: "x", Last: at(1)}, S{Name: "y", Last: at(30)}),
		grp("c", S{Name: "", Last: at(7), Pending: 1}),
		grp("d", S{Name: "x"}, S{Name: ""}, S{Name: "new", Pending: 1}),
		grp("e", S{Name: "", Pending: 1, Last: at(0)}),
		grp("main", S{Name: ""}),
	}
	a.treeHeld = true
	a.setGroups(next)
	for range 3 { // every frame alike
		if got, want := order(a), "a y x default, c default, main default, d default x new, e default"; got != want {
			t.Fatalf("held: order %q, want %q", got, want)
		}
	}
	a.treeHeld = false
	if got, want := order(a), "e default, c default, d new default x, a default x y, main default"; got != want {
		t.Fatalf("let go: order %q, want %q", got, want)
	}
}

// A fresh Store, also one an older client wrote, shows the groups only. What
// the operator opens stays open over a reload and an update; new rows come
// folded; the Store loses the entries of gone rows; what is broken opens
// nothing.
func TestFoldsStore(t *testing.T) {
	group := func(ss ...backend.Session) []backend.Group {
		return []backend.Group{{Name: "g", Running: true, Sessions: ss}, {Name: "h", Running: true, Sessions: []backend.Session{{Name: ""}}}}
	}
	groups := group(backend.Session{Name: "", Goals: goalsOf("x")}, backend.Session{Name: "s"}, backend.Session{Name: "goal-x"}, backend.Session{Name: "goal-x-judge"})
	rows := func(a *App) string {
		var out []string
		for _, r := range a.shownRows() {
			out = append(out, r.Key)
		}
		return strings.Join(out, " ")
	}
	st := MemStore{"koto.folds": `["g/h"]`}
	a := treeApp(groups...)
	a.SetStore(st)
	if got := rows(a); got != "g/g g/h" {
		t.Fatalf("a fresh browser shows %q, want the groups only", got)
	}
	for _, k := range []string{"g/g", "g/h", "s/g/default", "o/g/x"} {
		a.toggleFold(k)
	}
	a.toggleFold("g/h")
	if want := `["g/g","s/g/default","o/g/x"]`; st[OpenedKey] != want {
		t.Fatalf("stored %s, want %s", st[OpenedKey], want)
	}

	b := treeApp(groups...) // the reload
	b.SetStore(st)
	const all = "g/g s/g/default o/g/x j/g/goal-x-judge s/g/s g/h"
	if got := rows(b); got != all {
		t.Errorf("after a reload: %q, want %q", got, all)
	}

	// The goal is gone for one frame and comes back: still open. A new one is
	// folded.
	less := group(backend.Session{Name: ""}, backend.Session{Name: "s"})
	b.setGroups(less)
	b.setGroups(groups)
	if got := rows(b); got != all {
		t.Errorf("after an update: %q, want %q", got, all)
	}
	b.setGroups(group(backend.Session{Name: "", Goals: goalsOf("y")}, backend.Session{Name: "goal-y"}, backend.Session{Name: "goal-y-judge"}))
	if got := rows(b); got != "g/g s/g/default o/g/y g/h" {
		t.Errorf("a new goal: %q, want it folded", got)
	}
	b.setGroups(less)
	b.toggleFold("g/h")
	if want := `["g/g","s/g/default","g/h"]`; st[OpenedKey] != want {
		t.Errorf("stored %s with the goal gone, want %s", st[OpenedKey], want)
	}

	for _, bad := range []string{"", "null", "{", `{"g/g":true}`, `[1,2]`, `"g/g"`, `["", "g", "x/y", "` + strings.Repeat("g/", 200) + `"]`, "[" + strings.Repeat(`"g/a",`, 1<<16) + `"g/b"]`} {
		c := treeApp(groups...)
		c.SetStore(MemStore{OpenedKey: bad})
		if len(c.opened) != 0 {
			t.Errorf("%.40q opens %v", bad, c.opened)
		}
	}

	// Bounded, in memory and in the Store, the latest kept.
	var many backend.Group
	many.Name = "g"
	for i := range maxOpened + 50 {
		many.Sessions = append(many.Sessions, backend.Session{Name: fmt.Sprintf("s%d", i)})
	}
	d := treeApp(many)
	ms := MemStore{}
	d.SetStore(ms)
	for i := range maxOpened + 50 {
		d.toggleFold(fmt.Sprintf("s/g/s%d", i))
	}
	var kept []string
	if err := json.Unmarshal([]byte(ms[OpenedKey]), &kept); err != nil || len(kept) != maxOpened || kept[maxOpened-1] != fmt.Sprintf("s/g/s%d", maxOpened+49) {
		t.Errorf("kept %d rows (%v), want the latest %d", len(kept), err, maxOpened)
	}
	e := treeApp(many)
	e.SetStore(ms)
	if len(e.opened) != maxOpened {
		t.Errorf("a full list reloads as %d rows, want %d", len(e.opened), maxOpened)
	}
}
