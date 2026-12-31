package shell

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

// shown are the list's rows of a kind that no fold hides.
func (h *harness) shown(kinds ...nodeKind) (out []*treeNode) {
	var walk func(n *treeNode)
	walk = func(n *treeNode) {
		if slices.Contains(kinds, n.kind) {
			out = append(out, n)
		}
		if !h.app.folded(n.key) {
			for _, k := range n.kids {
				walk(k)
			}
		}
	}
	if h.app.mobile {
		walk(h.app.listGroup())
		return out
	}
	for _, g := range h.app.tree() {
		walk(g)
	}
	return out
}

// parts calls fn for all the list has: once on the desktop, on the phone with
// each group shown.
func (h *harness) parts(fn func()) {
	h.t.Helper()
	if !h.app.mobile {
		fn()
		return
	}
	for _, g := range h.app.menuGroups() {
		h.app.showGroup(g.name)
		h.measure()
		fn()
	}
}

// reveal scrolls the list until the marked element shows.
func (h *harness) reveal(mark string) {
	h.t.Helper()
	a := h.app
	r, ok := a.rects[mark]
	if !ok {
		h.t.Fatalf("no %s to reveal", mark)
	}
	if a.mobile {
		a.treeScroll.st.Y = max(0, a.treeScroll.st.Y+r[1]-200)
	} else {
		h.tt.Wheel(100, 300, 0, r[1]-300)
		h.tt.Advance(time.Second)
	}
	h.measure()
}

// textRef is the name a row's texts are marked under.
func (n *treeNode) textRef() string {
	if n.kind == kindSession {
		return n.ref.String()
	}
	return n.key
}

// The list, opened, draws groups with their sessions and goals under them.
func TestTreeRender(t *testing.T) {
	h := newHarness(t, 0)
	for _, s := range []string{
		"default · claude-opus-5 · high", "claude-opus-5 · high", "claude-opus-5 · medium",
		"sup, what is running right now?", "triage [1]", "goal btc-signal", "main", "researcher", "builder",
		"mock backend",
	} {
		h.want(s)
	}
	h.wantNoLabel("All groups")
	h.wantNoLabel("Working")
	h.wantNoLabel("Settled")
	// Under its group a row does not name it again.
	h.wantNot("main/default · ")
	if got, want := h.rowKeys(), []string{
		"g/main", "s/main/triage", "s/main/default",
		"g/researcher", "s/researcher/btc-signal", "o/researcher/btc-signal",
		"g/builder", "o/builder/mygo-web",
	}; !slices.Equal(got, want) {
		t.Errorf("rows\n%q, want\n%q", got, want)
	}
	h.selectSession("btc-signal", Ref{"researcher", "btc-signal"})
	h.wantNot("Goals")
}

func (h *harness) rowKeys() (keys []string) {
	for _, r := range h.app.Snapshot().Tree {
		keys = append(keys, r.Key)
	}
	return keys
}

// A search is a flat list of sessions that name their group, whatever is
// folded; without it the tree is back.
func TestSearchIsFlat(t *testing.T) {
	h := newHarness(t, 0)
	h.app.toggleFold("g/researcher")
	h.app.search = "btc"
	h.tt.Frame()
	h.want("researcher · claude-opus-5 · medium")
	h.wantNoLabel("Fold researcher")
	h.wantNoLabel("goal btc-signal")
	h.app.search = ""
	h.tt.Frame()
	h.want("Fold researcher")
	h.wantNot("researcher · claude")
}

// Every row draws the one status of its node; a session's row is two lines
// high; the layout mock shows all the kinds.
func TestRowsTwoLinesOneStatus(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a, m := h.app, h.app.metrics()
		seen := map[string]bool{}
		sessions := 0
		h.parts(func() {
			sessions += len(h.shown(kindSession))
			for _, n := range h.shown(kindGroup, kindSession, kindGoal, kindJudge) {
				st, name := a.status(n), n.textRef()
				seen[st.kind] = true
				var slots []string
				for k := range a.rects {
					if strings.HasPrefix(k, "slot/"+name+"/") {
						slots = append(slots, k)
					}
				}
				var want []string
				if st.kind != "" {
					want = []string{"slot/" + name + "/" + st.kind}
				}
				if !slices.Equal(slots, want) {
					t.Errorf("%d: %s draws statuses %v, want %v", sz.w, n.key, slots, want)
				}
				if r := a.rects["row/"+name]; n.kind == kindSession && r[3] != m.rowH() {
					t.Errorf("%d: row %s is %v high, want two lines, %v", sz.w, name, r[3], m.rowH())
				}
			}
		})
		if sessions < 30 {
			t.Fatalf("%d sessions, want 30 or more", sessions)
		}
		for _, k := range []string{"decision", "vm", "retry", "running", "goal", "unread", "age", "new", "state", ""} {
			if !seen[k] {
				t.Errorf("%d: the layout mock shows no %q row (have %v)", sz.w, k, seen)
			}
		}
	}
}

// "VM stopped" shows once, on its group, not on the group's sessions.
func TestStoppedOnGroupOnly(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		var got []string
		h.parts(func() {
			for k := range h.app.rects {
				if strings.HasPrefix(k, "slot/") && strings.HasSuffix(k, "/vm") {
					got = append(got, k)
				}
			}
		})
		if !slices.Equal(got, []string{"slot/g/builder/vm"}) {
			t.Errorf("%d: VM stopped shows on %q, want the group builder only", sz.w, got)
		}
	}
}

// All rows share one box and its padding: the texts start one step in per
// level, the statuses and modes end on one edge, the chevrons under them.
func TestListSharedEdges(t *testing.T) {
	withJobs(t)
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		if a.mobile {
			a.mSearch = true
			h.measure()
		}
		width := a.sidebarW
		if a.mobile {
			width = float32(sz.w)
		}
		left, right := float32(listInset), width-listInset
		n, parts := map[string]int{}, 0
		withMode, chevOnly := 0, 0
		h.parts(func() {
			parts++
			for name, r := range a.rects {
				kind, _, _ := strings.Cut(name, "/")
				if slices.Contains([]string{"search", "group", "row", "line", "job", "tally"}, kind) {
					n[kind]++
					if r[0] != left || r[0]+r[2] != right {
						t.Errorf("%d: %s spans %v to %v, want %v to %v", sz.w, name, r[0], r[0]+r[2], left, right)
					}
				}
			}
			var walk func(nd *treeNode, depth int)
			walk = func(nd *treeNode, depth int) {
				x := edge + a.indent(min(depth, maxDepth))
				if nd.kind == kindGoal || nd.kind == kindJudge {
					x += 12 + sp2 // the icon
				}
				name := nd.textRef()
				if r := a.rects["title/"+name]; r[0] != x {
					t.Errorf("%d: title of %s starts at %v, want %v", sz.w, name, r[0], x)
				}
				if nd.kind == kindSession {
					if r := a.rects["sub/"+name]; r[0] != x {
						t.Errorf("%d: second line of %s starts at %v, want %v", sz.w, name, r[0], x)
					}
					if r := a.rects["slot/"+name+"/"+a.status(nd).kind]; r[0]+r[2] != width-edge {
						t.Errorf("%d: status of %s ends at %v, want %v", sz.w, name, r[0]+r[2], width-edge)
					}
					mode, hasMode := a.rects["mode/"+name]
					chev, hasChev := a.rects["chev/"+name]
					if !hasMode || mode[2] != a.metrics().subH || mode[3] != mode[2] {
						t.Errorf("%d: %s: mode %q drawn at %v", sz.w, name, nd.sess.s.Mode, mode)
					}
					if hasChev != nd.hasChildren() {
						t.Errorf("%d: %s: chevron %v, children %v", sz.w, name, hasChev, nd.hasChildren())
					}
					end := width - edge
					if hasMode {
						withMode++
						if mode[0]+mode[2] != end {
							t.Errorf("%d: mode of %s ends at %v, want %v", sz.w, name, mode[0]+mode[2], end)
						}
						end = mode[0] - sp2
					}
					if hasChev {
						chevOnly++
						if chev[0]+chev[2] != end {
							t.Errorf("%d: chevron of %s ends at %v, want %v", sz.w, name, chev[0]+chev[2], end)
						}
					}
				}
				for _, k := range nd.kids {
					walk(k, depth+1)
				}
			}
			if a.mobile {
				for _, k := range a.listGroup().kids {
					walk(k, 0)
				}
				return
			}
			for _, g := range a.tree() {
				walk(g, 0)
			}
		})
		groups := 5
		if a.mobile {
			groups = 0 // the title has the name
		}
		if n["search"] != parts || n["group"] != groups || n["row"] < 30 || n["line"] < 6 || n["job"] < 4 || n["tally"] < 4 {
			t.Errorf("%d: measured %v", sz.w, n)
		}
		if withMode < 2 || chevOnly < 2 {
			t.Errorf("%d: %d modes and %d chevrons measured", sz.w, withMode, chevOnly)
		}
	}
}

// Rows stack without a gap or an overlap inside a group, in the order of
// the snapshot, and none is wider than the screen.
func TestRowsStackTight(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a, gaps := h.app, 0
		h.parts(func() {
			if bad := h.layoutProblems(); len(bad) > 0 {
				t.Errorf("%d: %s", sz.w, strings.Join(bad, "\n"))
			}
			var ys [][2]float32
			for name, r := range a.rects {
				if kind, _, _ := strings.Cut(name, "/"); slices.Contains([]string{"group", "row", "line", "job", "tally"}, kind) {
					ys = append(ys, [2]float32{r[1], r[1] + r[3]})
				}
			}
			slices.SortFunc(ys, func(x, y [2]float32) int { return int(x[0] - y[0]) })
			for i := 1; i < len(ys); i++ {
				switch ys[i][0] - ys[i-1][1] {
				case 0:
				case sp2:
					gaps++
				default:
					t.Errorf("%d: a row at %v after one that ends at %v", sz.w, ys[i][0], ys[i-1][1])
				}
			}
		})
		want := 4
		if a.mobile {
			want = 0
		}
		if gaps != want {
			t.Errorf("%d: %d gaps, want %d: one between each two of 5 groups, none in a group", sz.w, gaps, want)
		}
	}
}

// On the phone a level costs so little that the deepest title, a job of a
// goal set by a goal, has 55 % of the screen left of its status, and so
// have the goals above it.
func TestDeepestTitleRoom(t *testing.T) {
	withJobs(t)
	h := layoutHarness(t, 390, 844)
	a := h.app
	a.showGroup("researcher")
	h.measure()
	for _, key := range []string{"o/researcher/btc-signal", "o/researcher/slippage-model"} {
		title, slot := a.rects["title/"+key], a.rects["slot/"+key+"/running"]
		if room := slot[0] - sp2 - title[0]; title[2] == 0 || room < 0.55*390 {
			t.Errorf("%s has %v for its title, want %v", key, room, 0.55*390)
		}
	}
	job := a.rects["job/o/researcher/slippage-model/Hd5rWq1c"]
	in := rowPad + a.indent(maxDepth) + 12 + sp2
	if room := job[2] - in - rowPad - drawnWidth("running") - sp2; job[2] == 0 || room < 0.55*390 {
		t.Errorf("the deepest job has %v for its title, want %v", room, 0.55*390)
	}
}

// On the phone everything tappable in the list is a finger high, a chevron a
// finger wide too, and no two chevrons and no two rows overlap.
func TestListTouchTargets(t *testing.T) {
	for _, w := range []int{320, 390} {
		h := layoutHarness(t, w, 844)
		h.app.mSearch = true
		h.measure()
		n := map[string]int{}
		h.parts(func() {
			var folds, rows [][4]float32
			for name, r := range h.app.rects {
				kind, _, _ := strings.Cut(name, "/")
				switch kind {
				case "fold":
					folds = append(folds, r)
					if r[2] < TouchTarget {
						t.Errorf("%d: %s is %v wide, want >= %v", w, name, r[2], TouchTarget)
					}
				case "row", "line":
					rows = append(rows, r)
				case "search":
				default:
					continue
				}
				n[kind]++
				if r[3] < TouchTarget {
					t.Errorf("%d: %s is %v high, want >= %v", w, name, r[3], TouchTarget)
				}
			}
			for _, rs := range [][][4]float32{folds, rows} {
				for i, x := range rs {
					for _, y := range rs[:i] {
						if x[0] < y[0]+y[2] && y[0] < x[0]+x[2] && x[1] < y[1]+y[3] && y[1] < x[1]+x[3] {
							t.Errorf("%d: targets %v and %v overlap", w, x, y)
						}
					}
				}
			}
		})
		if n["fold"] < 3 || n["row"] < 30 || n["line"] < 6 {
			t.Errorf("%d: measured %v", w, n)
		}
		for _, s := range []string{"Search", "Inbox", "Chats", "Stats", "Settings"} {
			h.tapTarget(s)
		}
		h.app.Select(Ref{"main", "default"})
		h.app.OpenChat()
		h.measure()
		for _, s := range []string{"Back", "Terminal", "Inbox", "Context", "Message", "Send"} {
			h.tapTarget(s)
		}
	}
}

// A goal's row opens the goal's session, a judge's row the judge's, a job's
// row nothing, on the desktop and on the phone.
func TestGoalRowOpensGoal(t *testing.T) {
	withJobs(t)
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		for key, want := range map[string]Ref{
			"line/o/researcher/btc-signal":                           {"researcher", "goal-btc-signal"},
			"line/o/researcher/slippage-model":                       {"researcher", "goal-slippage-model"},
			"line/j/researcher/goal-btc-signal-judge":                {"researcher", "goal-btc-signal-judge"},
			"row/researcher/btc-signal":                              {"researcher", "btc-signal"},
			"job/s/researcher/btc-signal/Kq2b9xLm":                   {},
			"line/o/researcher/funding-rate-divergence-paper-review": {"researcher", "goal-funding-rate-divergence-paper-review"},
		} {
			a.Select(Ref{"main", "notes"})
			if a.mobile {
				a.Back() // to the list
				a.showGroup("researcher")
			}
			h.measure()
			h.reveal(key)
			r := a.rects[key]
			h.tt.ClickAt(r[0]+r[2]/3, r[1]+r[3]/2)
			h.measure()
			if want == (Ref{}) {
				want = Ref{"main", "notes"}
			} else if a.mobile && a.Layout() != "mobile-chat" {
				t.Errorf("%d: a tap on %s leaves the layout %s", sz.w, key, a.Layout())
			}
			if a.selected != want {
				t.Errorf("%d: a click on %s selects %v, want %v", sz.w, key, a.selected, want)
			}
		}
	}
}

// Every level folds with its chevron, which opens nothing, and unfolds; a
// folded row still shows what it hides; a new groups event and a reload
// change no fold.
func TestFoldEveryLevel(t *testing.T) {
	withJobs(t)
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		store := MemStore{}
		a.SetStore(store)
		a.OpenAll()
		a.showGroup("researcher")
		h.measure()
		sel := a.selected
		for _, c := range []struct{ label, key, hides, chip string }{
			{"Fold goal slippage-model", "o/researcher/slippage-model", "job/o/researcher/slippage-model/Hd5rWq1c", "2/6"},
			{"Fold goal btc-signal", "o/researcher/btc-signal", "line/o/researcher/slippage-model", "4/10"},
			{"Fold researcher/btc-signal", "s/researcher/btc-signal", "line/o/researcher/btc-signal", "Decision 1"},
			{"Fold researcher", "g/researcher", "row/researcher/btc-signal", "Decision 1"},
		} {
			if a.mobile && c.key == "g/researcher" {
				continue // the phone's title is no fold
			}
			has := func(k string) bool { _, ok := a.rects[k]; return ok }
			if !has(c.hides) || !has("fold/"+c.key) {
				t.Fatalf("%d: %s: row %v, chevron %v", sz.w, c.key, has(c.hides), has("fold/"+c.key))
			}
			h.reveal("fold/" + c.key)
			h.click(c.label)
			h.measure()
			if has(c.hides) || a.selected != sel || a.Layout() == "mobile-chat" {
				t.Errorf("%d: %s folded: child shown %v, selected %v, layout %s", sz.w, c.key, has(c.hides), a.selected, a.Layout())
			}
			if got := a.status(findNode(a.tree(), c.key)).txt; got != c.chip {
				t.Errorf("%d: %s folded shows %q, want %q", sz.w, c.key, got, c.chip)
			}
			groups, _ := a.be.Groups(a.ctx)
			a.setGroups(groups)
			h.measure()
			if has(c.hides) {
				t.Errorf("%d: %s: the fold did not survive a groups event", sz.w, c.key)
			}
			b := treeApp(groups...) // the reload
			b.SetStore(store)
			if !b.folded(c.key) || strings.Contains(store[OpenedKey], `"`+c.key+`"`) {
				t.Errorf("%d: %s: the fold did not survive a reload", sz.w, c.key)
			}
			h.reveal("fold/" + c.key)
			h.click(c.label)
			h.measure()
			if !has(c.hides) {
				t.Errorf("%d: %s did not unfold", sz.w, c.key)
			}
		}
		if _, ok := a.rects["fold/s/main/notes"]; ok {
			t.Errorf("%d: a chevron on a row with nothing to fold", sz.w)
		}
		if _, ok := a.rects["job/s/researcher/btc-signal/Pw81mzQa"]; ok {
			t.Errorf("%d: a finished job shows in the list", sz.w)
		}
	}
}

// While the pointer is over the desktop's list, or a finger presses the
// phone's, an update moves no row; after that the order catches up.
func TestListHeldUnderPointer(t *testing.T) {
	for _, w := range []int{390, 1440} {
		h := layoutHarness(t, w, 844)
		a := h.app
		a.showGroup("main")
		h.measure()
		order := func() string { return strings.Join(h.rowKeys(), " ") }
		before := order()
		r := a.rects["row/main/notes"]
		h.tt.Move(r[0]+20, r[1]+10)
		h.tt.Frame()
		if a.mobile {
			h.tt.Press(r[0]+20, r[1]+10)
		}
		h.measure()
		groups, _ := a.be.Groups(a.ctx)
		for i := range groups[0].Sessions {
			if s := &groups[0].Sessions[i]; s.Name == "notes" {
				s.Pending = 1
			}
		}
		a.setGroups(groups)
		h.measure()
		if got := order(); got != before {
			t.Errorf("%d: rows moved under the pointer:\n%s\n%s", w, before, got)
		}
		if a.mobile {
			h.tt.Move(r[0]+20, r[1]+60) // a drag, so the release opens nothing
			h.tt.Release(r[0]+20, r[1]+60)
		} else {
			h.tt.Move(900, 400)
		}
		h.tt.Advance(5 * time.Second)
		h.measure()
		if got := order(); got == before || !strings.HasPrefix(got[strings.Index(got, "s/main"):], "s/main/triage s/main/notes") {
			t.Errorf("%d: let go, the order is %s", w, got)
		}
	}
}

// 30 sessions with the longest names, every one with a goal and a job, at
// every width: nothing runs out of its box.
func TestManyLongNamesFit(t *testing.T) {
	withJobs(t)
	long := func(p string, i int) string { return (fmt.Sprintf("%s%02d-", p, i) + strings.Repeat("Wm", 16))[:32] }
	g := backend.Group{Name: long("group", 1), Running: true, Model: "claude-opus-5-with-a-long-model-name", Effort: "high"}
	for i := range 30 {
		name, goal := long("s", i), long("g", i)[:27]
		g.Sessions = append(g.Sessions,
			backend.Session{Name: name, Title: strings.Repeat("a long title ", 9), Mode: "confirm", Pending: i % 3, Unread: 1200,
				Goals: []backend.Goal{{Name: goal, Status: "running", Iteration: 10, Max: 20}}},
			backend.Session{Name: "goal-" + goal, Pending: i % 2, Jobs: jobsOf(long("j", i), "a:done", "b:orphaned", "c:failed")})
	}
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		h.app.setGroups([]backend.Group{g})
		h.app.OpenAll()
		h.measure()
		n := 0
		for name := range h.app.rects {
			if strings.HasPrefix(name, "row/") || strings.HasPrefix(name, "line/") || strings.HasPrefix(name, "job/") {
				n++
			}
		}
		if n != 90 {
			t.Errorf("%d: %d rows drawn, want 90", sz.w, n)
		}
		if bad := h.layoutProblems(); len(bad) > 0 {
			t.Errorf("%d: %s", sz.w, strings.Join(bad[:min(5, len(bad))], "\n"))
		}
	}
}
