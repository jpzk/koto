package shell

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// layoutHarness is a harness over the layout mock (17 sessions, every row
// status, long titles) at w x h, measured.
func layoutHarness(t *testing.T, w, h int) *harness {
	t.Helper()
	hs := newHarnessWith(t, mock.Options{Layout: true})
	hs.app.clock = func() time.Time { return time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC) }
	hs.drainUntil("activity", func() bool { return len(hs.app.activity) == 3 })
	hs.app.MeasureLayout()
	hs.tt.SetSize(w, h)
	hs.measure()
	return hs
}

// measure draws until the marks are the shown layout's (Bounds are the
// frame before's).
func (h *harness) measure() {
	for range 3 {
		h.tt.Frame()
	}
}

var layoutSizes = []struct{ w, h int }{{390, 844}, {900, 800}, {1440, 900}}

// The one status of a row, by priority: decision > stopped VM or provider
// retry > running turn > running goal > unread > age > new.
func TestRowStatusPriority(t *testing.T) {
	now := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	last := float64(now.Add(-3 * time.Minute).Unix())
	for _, c := range []struct {
		name                     string
		pending, unread          int
		stopped, turn, goal, old bool
		phase                    string
		kind, txt                string
	}{
		{"everything", 2, 5, true, true, true, true, "retry", "decision", "Decision 2"},
		{"decision over running", 1, 0, false, true, false, true, "work", "decision", "Decision 1"},
		{"decision over unread", 1, 3, false, false, false, true, "", "decision", "Decision 1"},
		{"stopped over goal, unread, age", 0, 3, true, false, true, true, "", "vm", "VM stopped"},
		{"retry over goal, unread, age", 0, 3, false, true, true, true, "retry", "retry", "retrying"},
		{"turn over goal, unread, age", 0, 3, false, true, true, true, "work", "running", "1m05s"},
		{"turn without a clock", 0, 0, false, true, false, false, "", "running", "running"},
		{"goal over unread, age", 0, 3, false, false, true, true, "", "goal", "goal"},
		{"unread over age", 0, 3, false, false, false, true, "", "unread", "3"},
		{"age", 0, 0, false, false, false, true, "", "age", "3m"},
		{"nothing yet", 0, 0, false, false, false, false, "", "new", "new"},
	} {
		a := New(nil, nil)
		a.clock = func() time.Time { return now }
		if c.phase != "" {
			a.activity["g"] = actInfo{phase: c.phase, turnSince: now.Add(-65 * time.Second), since: now}
		}
		cd := card{s: &sessionNode{ref: Ref{"g", "s"}, s: backend.Session{Pending: c.pending, Unread: c.unread}},
			st: SessState{VM: !c.stopped}, working: c.turn, kids: c.goal}
		if c.old {
			cd.last = last
		}
		if kind, txt := a.rowStatus(cd); kind != c.kind || txt != c.txt {
			t.Errorf("%s: %q %q, want %q %q", c.name, kind, txt, c.kind, c.txt)
		}
	}
}

// Every row is two lines high and draws exactly one status, the one
// rowStatus names; the layout mock shows all the kinds.
func TestRowsTwoLinesOneStatus(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a, m := h.app, h.app.metrics()
		seen := map[string]bool{}
		cards := a.cards()
		if len(cards) < 15 {
			t.Fatalf("%d rows, want 15 or more", len(cards))
		}
		for _, cd := range cards {
			ref := cd.s.ref.String()
			kind, _ := a.rowStatus(cd)
			seen[kind] = true
			var slots []string
			for k := range a.rects {
				if strings.HasPrefix(k, "slot/"+ref+"/") {
					slots = append(slots, k)
				}
			}
			if len(slots) != 1 || slots[0] != "slot/"+ref+"/"+kind {
				t.Errorf("%d: %s draws statuses %v, want one of kind %s", sz.w, ref, slots, kind)
			}
			if r := a.rects["row/"+ref]; r[3] != m.rowH() {
				t.Errorf("%d: row %s is %v high, want two lines, %v", sz.w, ref, r[3], m.rowH())
			}
		}
		for _, k := range []string{"decision", "vm", "retry", "running", "goal", "unread", "age", "new"} {
			if !seen[k] {
				t.Errorf("%d: the layout mock shows no %q row (have %v)", sz.w, k, seen)
			}
		}
	}
}

// Search, filter, bucket heads, session rows and child rows share one left
// and one right edge: the same boxes, with the same padding (rowPad).
func TestListSharedEdges(t *testing.T) {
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
		n := map[string]int{}
		for name, r := range a.rects {
			kind, _, _ := strings.Cut(name, "/")
			switch kind {
			case "search", "filter", "bucket", "row", "child":
			case "slot":
				// The status ends on the text edge.
				if r[0]+r[2] != width-edge {
					t.Errorf("%d: %s ends at %v, want %v", sz.w, name, r[0]+r[2], width-edge)
				}
				continue
			case "title", "sub":
				if r[0] != edge {
					t.Errorf("%d: %s starts at %v, want %v", sz.w, name, r[0], edge)
				}
				continue
			default:
				continue
			}
			n[kind]++
			if r[0] != left || r[0]+r[2] != right {
				t.Errorf("%d: %s spans %v to %v, want %v to %v", sz.w, name, r[0], r[0]+r[2], left, right)
			}
		}
		if n["search"] != 1 || n["filter"] != 1 || n["bucket"] != 2 || n["row"] < 15 || n["child"] < 4 {
			t.Errorf("%d: measured %v, want search, filter, 2 buckets, 15+ rows, 4+ children", sz.w, n)
		}
	}
}

// The panel's card and its goal and job rows share their edges too.
func TestPanelSharedEdges(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		a.Select(Ref{"researcher", "btc-signal"})
		a.panelOpen, a.mobileChat, a.mSheet = true, true, true
		h.measure()
		x0 := float32(sz.w - panelW)
		if a.mobile {
			x0 = 0
		}
		n := 0
		for name, r := range a.rects {
			if strings.HasPrefix(name, "panel/") {
				n++
				if r[0] != x0+listInset || r[0]+r[2] != float32(sz.w)-listInset {
					t.Errorf("%d: %s spans %v to %v, want %v to %v", sz.w, name, r[0], r[0]+r[2], x0+listInset, sz.w-listInset)
				}
			}
		}
		if n != 6 { // the card, three goals, two jobs
			t.Errorf("%d: %d panel boxes, want 6", sz.w, n)
		}
	}
}

// Nothing marked runs past its column with long titles. Text has no width
// in the build image (no pango): the same check runs in the browser, with
// real fonts, in e2e/run.sh (FLOW layout).
func TestLongTitlesFit(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		if bad := LayoutProblems(h.app.Snapshot()); len(bad) > 0 {
			t.Errorf("%d: %s", sz.w, strings.Join(bad, "\n"))
		}
	}
}

// LayoutProblems itself catches an overflow, a clipped status and an
// overlap.
func TestLayoutProblemsCatches(t *testing.T) {
	s := Snapshot{Width: 390, Layout: "mobile-tree", Rects: map[string][4]float32{
		"row/g/s": {8, 100, 374, 68}, "title/g/s": {20, 112, 340, 24}, "slot/g/s/age": {340, 112, 60, 24}, "sub/g/s": {20, 136, 300, 20},
	}}
	got := strings.Join(LayoutProblems(s), "\n")
	for _, want := range []string{"slot/g/s/age", "title/g/s"} {
		if !strings.Contains(got, want) {
			t.Errorf("problems %q do not name %s", got, want)
		}
	}
	s.Rects["title/g/s"], s.Rects["slot/g/s/age"] = [4]float32{20, 112, 300, 24}, [4]float32{340, 112, 30, 24}
	if got := LayoutProblems(s); len(got) > 0 {
		t.Errorf("a good row reports %q", got)
	}
}

// On the phone everything tappable in the list is a finger high.
func TestListTouchTargets(t *testing.T) {
	h := layoutHarness(t, 390, 844)
	h.app.mSearch = true
	h.measure()
	n := 0
	for name, r := range h.app.rects {
		switch kind, _, _ := strings.Cut(name, "/"); kind {
		case "search", "filter", "bucket", "row", "child", "fold":
			n++
			if r[3] < TouchTarget {
				t.Errorf("%s is %v high, want >= %v", name, r[3], TouchTarget)
			}
			if kind == "fold" && r[2] < TouchTarget {
				t.Errorf("%s is %v wide, want >= %v", name, r[2], TouchTarget)
			}
		}
	}
	if n < 20 {
		t.Errorf("measured %d targets", n)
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

// Rows stack without blank rows between them: a child starts where its
// session's row ends, the next row where the last one ended.
func TestRowsStackTight(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		row := h.app.rects["row/researcher/btc-signal"]
		child := h.app.rects["child/researcher/btc-signal/btc-signal"]
		if child[1] != row[1]+row[3] {
			t.Errorf("%d: first child at %v, want right under its row, %v", sz.w, child[1], row[1]+row[3])
		}
	}
}

// The chevron on the row folds goals and jobs away and back; the fold
// survives a new groups event.
func TestFoldOnRow(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		has := func() bool { _, ok := a.rects["child/researcher/btc-signal/Kq2b9xLm"]; return ok }
		if !has() {
			t.Fatalf("%d: no running job under its session", sz.w)
		}
		if _, ok := a.rects["child/researcher/btc-signal/Pw81mzQa"]; ok {
			t.Errorf("%d: a finished job shows in the list", sz.w)
		}
		if _, ok := a.rects["fold/main/notes"]; ok {
			t.Errorf("%d: a chevron on a row with nothing to fold", sz.w)
		}
		sel := a.selected
		h.click("Fold researcher/btc-signal")
		h.measure()
		if has() || a.selected != sel || a.Layout() == "mobile-chat" {
			t.Errorf("%d: after the fold: child shown %v, selected %v, layout %s", sz.w, has(), a.selected, a.Layout())
		}
		groups, _ := a.be.Groups(a.ctx)
		a.setGroups(groups)
		h.measure()
		if has() {
			t.Errorf("%d: the fold did not survive a groups event", sz.w)
		}
		h.click("Fold researcher/btc-signal")
		h.measure()
		if !has() {
			t.Errorf("%d: did not unfold", sz.w)
		}
	}
}

// What left the row is still in the app: the tooltip on the row and the
// panel (docs/t3-features.md has the map).
func TestMovedItemsKept(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	a := h.app
	tips := map[string]string{}
	for _, cd := range a.cards() {
		tips[cd.s.ref.String()] = a.rowTip(cd)
	}
	for ref, want := range map[string][]string{
		"main/triage":           {"1 tool call waiting", "1 unread", "last message 1m", "confirm: "},
		"researcher/btc-signal": {"3 goals, 2 jobs", "plan: ", "a goal this session set is running", "last message 6m"},
		"builder/goal-mygo-web": {"VM stopped", "1 goal, 1 job", "yolo: ", "last message 3h"},
		"codex/default":         {"running tools… 1m05s"},
	} {
		for _, w := range want {
			if !strings.Contains(tips[ref], w) {
				t.Errorf("%s: tooltip %q lacks %q", ref, tips[ref], w)
			}
		}
	}
	a.Select(Ref{"researcher", "btc-signal"})
	ch := a.current()
	ch.stats, ch.hasStats = backend.Stats{TokS: 12, TokSAll: 40}, true
	a.panelOpen = true
	h.measure()
	for _, w := range []string{"VM running", "session", "idle, last message 6m", "claude-opus-5 · medium", "mode", "plan",
		"2 running", "job Pw81mzQa", "done", "12 tok/s", "Σ 40"} {
		h.want(w)
	}
}

// Four type sizes, 12 the smallest, checked in the source: every FontSize,
// and every call of a function that hands its parameter to FontSize (meter,
// linkState), names one of layout.go's constants. Two places keep their own
// sizes, no smaller than they are now, for the branches that own them: the
// inbox (feat/inbox-view) and the usage strip (feat/usage-strip). The
// phone's Stats tab draws the strip's meters too and is not exempt.
func TestNoTextUnder12(t *testing.T) {
	for _, v := range []float32{txtS, txtM, txtL, txtXL, theme.FontSize, deskMetrics.sub, phoneMetrics.sub, deskMetrics.title, phoneMetrics.title, deskMetrics.body, phoneMetrics.body} {
		if v < 12 {
			t.Errorf("a type size of %v, want >= 12", v)
		}
	}
	files, _ := filepath.Glob("*.go")
	src := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src[f] = string(b)
	}
	bad, n := textSizeProblems(t, src)
	for _, p := range bad {
		t.Error(p)
	}
	if n["FontSize"] < 40 || n["meter"] < 13 || n["linkState"] < 1 || n["modeText"] < 1 {
		t.Errorf("checked %v calls, the scan is broken", n)
	}

	// The scan sees through a helper: the Stats tab back at 11 px fails.
	const call = "a.meter(c, txtS, "
	if !strings.Contains(src["view_mobile.go"], call) {
		t.Fatalf("the Stats tab does not call %q", call)
	}
	src["view_mobile.go"] = strings.Replace(src["view_mobile.go"], call, "a.meter(c, 11, ", 1)
	if bad, _ := textSizeProblems(t, src); len(bad) != 1 || !strings.Contains(bad[0], "mobileStats") {
		t.Errorf("a meter of 11 px in the Stats tab reports %q, want one problem in mobileStats", bad)
	}
}

// textSizeProblems lists the text sizes in src (file name to source) that
// are not on the scale, and counts the calls it checked by function name.
func textSizeProblems(t *testing.T, src map[string]string) (bad []string, n map[string]int) {
	t.Helper()
	named := map[string]bool{"txtS": true, "txtM": true, "txtL": true, "txtXL": true,
		"m.title": true, "m.sub": true, "a.metrics().body": true}
	least := map[string]float64{"inboxCard": 10, "inboxModal": 12, "usageStrip": 11}

	fset := token.NewFileSet()
	var fns []*ast.FuncDecl
	for name, s := range src {
		f, err := parser.ParseFile(fset, name, s, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				fns = append(fns, fn)
			}
		}
	}
	params := func(fn *ast.FuncDecl) (names []string) {
		for _, p := range fn.Type.Params.List {
			for _, id := range p.Names {
				names = append(names, id.Name)
			}
		}
		return names
	}
	// sizeArg is the argument that is a text size, by function; a function
	// that passes its own parameter on joins until nothing changes.
	sizeArg := map[string]int{"FontSize": 0}
	calls := func(fn *ast.FuncDecl, visit func(name string, arg ast.Expr)) {
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch f := call.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				name = f.Sel.Name
			}
			if i, ok := sizeArg[name]; ok && i < len(call.Args) {
				visit(name, call.Args[i])
			}
			return true
		})
	}
	for grew := true; grew; {
		grew = false
		for _, fn := range fns {
			calls(fn, func(_ string, arg ast.Expr) {
				i := slices.Index(params(fn), types.ExprString(arg))
				if _, known := sizeArg[fn.Name.Name]; i >= 0 && !known {
					sizeArg[fn.Name.Name], grew = i, true
				}
			})
		}
	}
	n = map[string]int{}
	for _, fn := range fns {
		calls(fn, func(name string, arg ast.Expr) {
			n[name]++
			s := types.ExprString(arg)
			if named[s] || slices.Contains(params(fn), s) { // a parameter: its callers are checked
				return
			}
			if lo, ok := least[fn.Name.Name]; ok {
				if v, err := strconv.ParseFloat(s, 64); err == nil && v >= lo {
					return
				}
			}
			bad = append(bad, fmt.Sprintf("%s: %s of size %s in %s, want a size of layout.go", fset.Position(arg.Pos()), name, s, fn.Name.Name))
		})
	}
	sort.Strings(bad)
	return bad, n
}

// The phone's Stats tab draws a card with its meters for every session
// that has sent stats.
func TestStatsTabMeters(t *testing.T) {
	h := layoutHarness(t, 390, 844)
	a := h.app
	for _, ref := range []Ref{{"researcher", "goal-btc-signal"}, {"main", "release-1.19.0-candidate-with-a-long-session-name"}} {
		a.Select(ref)
		h.drainUntil("stats of "+ref.String(), func() bool { return a.current().hasStats })
	}
	a.Back()
	a.MobileTabSet("stats")
	h.measure()
	for _, w := range []string{"Fleet", "researcher/goal-btc-signal", "main/release-1.19.0", "cpu", "mem", "space", "ctx", "5h", "7d", "88%"} {
		h.want(w)
	}
	// Each card's ring settles on its own session's value.
	for range 60 {
		h.tt.Advance(100 * time.Millisecond)
	}
	for ref, want := range map[string]float32{"researcher/goal-btc-signal": 0.88, "main/release-1.19.0-candidate-with-a-long-session-name": 0.05} {
		if got := a.gauges[ref+"/cpu"]; got == nil || *got != want {
			t.Errorf("%s: cpu ring at %v, want %v", ref, got, want)
		}
	}
}

// The desktop header is the title and one short status: the output speed
// is in the panel only.
func TestHeaderHasNoSpeed(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	a := h.app
	a.Select(Ref{"researcher", "btc-signal"})
	ch := a.current()
	ch.stats, ch.hasStats = backend.Stats{TokS: 12, TokSAll: 40}, true
	a.panelOpen = false
	h.measure()
	h.wantNot("tok/s")
	h.wantNot("Σ")
	a.panelOpen = true
	h.measure()
	h.want("12 tok/s")
}
