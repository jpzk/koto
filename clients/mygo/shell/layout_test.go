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
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// layoutHarness is a harness over the layout mock (over 30 sessions, every row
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

var layoutSizes = []struct{ w, h int }{{320, 640}, {390, 844}, {900, 800}, {1440, 900}}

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

// The panel's card and its goal and job rows share their edges too.
func TestPanelSharedEdges(t *testing.T) {
	withJobs(t)
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		a.Select(Ref{"researcher", "btc-signal"})
		a.panelOpen, a.mobileChat, a.mSheet = true, true, true
		h.drainUntil("the usage", func() bool { return a.current().hasStats })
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
		want := 10 // the card, the usage card, three goals, two jobs, configure, clear, delete
		if a.mobile {
			want++ // pin, which the desktop has in the session's menu
		}
		if n != want {
			t.Errorf("%d: %d panel boxes, want %d", sz.w, n, want)
		}
	}
}

// Nothing marked runs past its column with long titles. Text has no width
// in the build image (no pango): the same check runs in the browser, with
// real fonts, in e2e/run.sh (FLOW layout).
func TestLongTitlesFit(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		if bad := h.layoutProblems(); len(bad) > 0 {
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
		"researcher/btc-signal": {"3 goals", "plan: ", "a goal this session set is running", "last message 6m"},
		"builder/default":       {"VM stopped", "1 goal", "yolo: ", "last message 3h"},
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
	a.apply(ch, backend.Event{T: backend.EvStats, Stats: &backend.Stats{TokS: 12, TokSAll: 40}}) // the way the bridge's come
	a.panelOpen = true
	h.measure()
	for _, w := range []string{"VM running", "session", "idle, last message 6m", "claude-opus-5 · medium", "mode", "plan",
		"1 running", "12 tok/s", "40 tok/s"} {
		h.want(w)
	}
	if n := h.olds(); n != 0 {
		t.Errorf("%d old marks on a value that just came", n)
	}
}

// Four type sizes, 12 the smallest, checked in the source: every FontSize,
// and every call of a function that hands its parameter to FontSize
// (linkState), names one of layout.go's constants. No file is exempt: the
// inbox and the usage card follow the scale too.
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
	if n["FontSize"] < 40 || n["linkState"] < 1 {
		t.Errorf("checked %v calls, the scan is broken", n)
	}

	// The scan sees through a helper: the header's link state at 11 px fails.
	const call = "a.linkState(c, txtS)"
	if !strings.Contains(src["desk.go"], call) {
		t.Fatalf("desk.go does not call %q", call)
	}
	src["desk.go"] = strings.Replace(src["desk.go"], call, "a.linkState(c, 11)", 1)
	if bad, _ := textSizeProblems(t, src); len(bad) != 1 || !strings.Contains(bad[0], "linkState of size 11") {
		t.Errorf("a link state of 11 px reports %q, want one problem", bad)
	}
}

// textSizeProblems lists the text sizes in src (file name to source) that
// are not on the scale, and counts the calls it checked by function name.
func textSizeProblems(t *testing.T, src map[string]string) (bad []string, n map[string]int) {
	t.Helper()
	named := map[string]bool{"txtS": true, "txtM": true, "txtL": true, "txtXL": true,
		"m.title": true, "m.sub": true, "a.metrics().body": true}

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
			bad = append(bad, fmt.Sprintf("%s: %s of size %s in %s, want a size of layout.go", fset.Position(arg.Pos()), name, s, fn.Name.Name))
		})
	}
	sort.Strings(bad)
	return bad, n
}

// The phone's Stats tab draws the usage card of every session that has sent
// stats, each with its own numbers.
func TestStatsTabMeters(t *testing.T) {
	h := layoutHarness(t, 390, 844)
	a := h.app
	refs := []Ref{{"researcher", "goal-btc-signal"}, {"main", "release-1.19.0-candidate-with-a-long-session-name"}}
	for _, ref := range refs {
		a.Select(ref)
		h.drainUntil("stats of "+ref.String(), func() bool { return a.current().hasStats })
	}
	a.Back()
	a.MobileTabSet("stats")
	h.measure()
	for _, w := range []string{"Fleet", "researcher/goal-btc-signal", "main/release-1.19.0", "cpu", "memory", "disk", "filled", "5h limit", "7d limit", "88%", "71%"} {
		h.want(w)
	}
	for _, ref := range refs {
		if _, ok := a.rects["panel/m/st/"+ref.String()]; !ok {
			t.Errorf("%s has no usage card", ref)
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
	a.apply(ch, backend.Event{T: backend.EvStats, Stats: &backend.Stats{TokS: 12, TokSAll: 40}}) // the way the bridge's come
	a.panelOpen = false
	h.measure()
	h.wantNot("tok/s")
	h.wantNot("Σ")
	a.panelOpen = true
	h.measure()
	h.want("12 tok/s")
}
