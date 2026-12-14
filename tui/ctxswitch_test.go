package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// ctxRig stubs the metrics RPC with a per group+session ctx value and records
// every request it gets.
type ctxRig struct {
	mu    sync.Mutex
	usage map[string]float64 // unreadKey(group, session) -> context tokens
	reqs  []string           // "group/session" as sent on the wire
}

func newCtxRig(t *testing.T) *ctxRig {
	t.Helper()
	r := &ctxRig{usage: map[string]float64{}}
	orig := metricsCallFn
	metricsCallFn = func(_ string, cmd string, extra map[string]any) (map[string]any, error) {
		g, _ := extra["group"].(string)
		s, _ := extra["session"].(string)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reqs = append(r.reqs, g+"/"+s)
		canon := s
		if canon == "-" {
			canon = ""
		}
		met := map[string]any{"group": g, "session": canon}
		if v, ok := r.usage[unreadKey(g, canon)]; ok {
			met["usage"] = map[string]any{"input_tokens": v}
		}
		return map[string]any{"metric": met}, nil
	}
	t.Cleanup(func() { metricsCallFn = orig })
	return r
}

func (r *ctxRig) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.reqs...)
}

// metricsMsgs runs cmd (flattening batches) and returns the metrics answers
// it produced. Commands that do not finish at once (ticks) are abandoned:
// only what a switch fires IMMEDIATELY counts.
func metricsMsgs(cmd tea.Cmd) []metricsRespMsg {
	var out []metricsRespMsg
	var run func(c tea.Cmd)
	run = func(c tea.Cmd) {
		if c == nil {
			return
		}
		ch := make(chan tea.Msg, 1)
		go func() { ch <- c() }()
		select {
		case msg := <-ch:
			switch v := msg.(type) {
			case tea.BatchMsg:
				for _, cc := range v {
					run(cc)
				}
			case metricsRespMsg:
				out = append(out, v)
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	run(cmd)
	return out
}

func ctxChip(m Model) string {
	l, r := m.metricsChips(false)
	s := ansi.Strip(l + r)
	if i := strings.Index(s, "ctx "); i >= 0 {
		rest := s[i+4:]
		if j := strings.Index(rest, "%"); j >= 0 {
			return rest[:j+1]
		}
	}
	return ""
}

func ctxModel(t *testing.T) Model {
	t.Helper()
	m := sessModel(t)
	m.ctxWindow = 200_000
	m.groups["main"] = GroupInfo{Running: true, Sessions: []string{"ops"}}
	m.groups["alpha"] = GroupInfo{Running: true}
	m.cur = "main"
	m.selectTreeRow(treeRow{group: "main"})
	return m
}

// ctxStep feeds msg through the real Update, then delivers the metrics answers
// the resulting command fires at once, and returns the model and how many
// metrics requests that was.
func ctxStep(t *testing.T, m Model, msg tea.Msg) (Model, int) {
	t.Helper()
	m, cmd := update(t, m, msg)
	res := metricsMsgs(cmd)
	for _, r := range res {
		m, _ = update(t, m, r)
	}
	return m, len(res)
}

// A session switch, a group switch and coming back to a session each fetch
// that screen's metric in the same Update, not on the 5s poll, and the chip
// shows the new screen's value.
func TestCtxSwitchRefetchesImmediately(t *testing.T) {
	r := newCtxRig(t)
	r.usage[unreadKey("main", "")] = 20_000     // 10%
	r.usage[unreadKey("main", "ops")] = 120_000 // 60%
	r.usage[unreadKey("alpha", "")] = 60_000    // 30%
	m := ctxModel(t)
	m, n := ctxStep(t, m, tea.WindowSizeMsg{Width: 200, Height: 40})
	if n != 0 {
		t.Fatalf("a resize is not a switch, yet it fetched %d times", n)
	}
	m = ctxInit(t, m)
	if ctxChip(m) != "10%" {
		t.Fatalf("first frame: chip %q, want 10%%", ctxChip(m))
	}
	for i, c := range []struct {
		input, want string
	}{
		{"/session ops", "60%"},
		{"/session default", "10%"},
		{"/session ops", "60%"},
		{"/sw alpha", "30%"},
		{"/sw main", "60%"}, // back to main: its active session is still ops
		{"/session default", "10%"},
	} {
		m.input.SetValue(c.input)
		var n int
		m, n = ctxStep(t, m, tea.KeyMsg{Type: tea.KeyEnter})
		if n != 1 {
			t.Fatalf("step %d %q: %d immediate metrics fetches, want 1 (requests %v)", i, c.input, n, r.requests())
		}
		if got := ctxChip(m); got != c.want {
			t.Fatalf("step %d %q: ctx chip %q right after the switch, want %q", i, c.input, got, c.want)
		}
	}
	// The wire form: "-" for the default session (an empty session would
	// ask the daemon for the old per-group answer).
	for _, q := range r.requests() {
		if strings.HasSuffix(q, "/") {
			t.Fatalf("a request went out without a session: %v", r.requests())
		}
	}
	// No switch, no extra fetch.
	m.input.SetValue("x")
	if _, n := ctxStep(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}); n != 0 {
		t.Fatalf("a keystroke without a switch fetched %d times", n)
	}
}

// The chip blanks on a switch until the new session's answer lands; it never
// shows the previous session's value in between.
func TestCtxSwitchBlanksUntilAnswer(t *testing.T) {
	r := newCtxRig(t)
	r.usage[unreadKey("main", "")] = 20_000
	r.usage[unreadKey("main", "ops")] = 120_000
	m := ctxModel(t)
	m, _ = ctxStep(t, m, tea.WindowSizeMsg{Width: 200, Height: 40})
	m = ctxInit(t, m)
	m.input.SetValue("/session ops")
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEnter}) // answer not delivered
	if got := ctxChip(m); got != "" {
		t.Fatalf("before the ops answer the chip shows %q, want blank", got)
	}
}

// Answers for another group/session than the one on screen, and answers older
// than one already applied, are dropped.
func TestCtxStaleResponseDropped(t *testing.T) {
	newCtxRig(t)
	m := ctxModel(t)
	m.width = 200
	usage := func(g, s string, seq uint64, tok float64) metricsRespMsg {
		return metricsRespMsg{group: g, session: s, seq: seq, metric: map[string]any{
			"group": g, "session": s, "usage": map[string]any{"input_tokens": tok}}}
	}
	m.setActiveSession("main", "ops")
	m, _ = update(t, m, usage("main", "ops", 5, 120_000))
	if got := ctxChip(m); got != "60%" {
		t.Fatalf("ops answer: chip %q", got)
	}
	// A late answer for the default session (asked before the switch).
	m, _ = update(t, m, usage("main", "", 4, 20_000))
	if got := ctxChip(m); got != "60%" {
		t.Fatalf("a late answer for another session changed the chip to %q", got)
	}
	// A late answer for another group.
	m, _ = update(t, m, usage("alpha", "", 6, 20_000))
	if got := ctxChip(m); got != "60%" {
		t.Fatalf("a late answer for another group changed the chip to %q", got)
	}
	// An older answer for the same session (out of order).
	m, _ = update(t, m, usage("main", "ops", 3, 20_000))
	if got := ctxChip(m); got != "60%" {
		t.Fatalf("an out-of-order older answer changed the chip to %q", got)
	}
	// A newer one applies.
	m, _ = update(t, m, usage("main", "ops", 7, 40_000))
	if got := ctxChip(m); got != "20%" {
		t.Fatalf("the newest answer did not apply: chip %q", got)
	}
	// A per-session answer without usage (the session was cleared) blanks
	// the chip instead of keeping the old value.
	m, _ = update(t, m, metricsRespMsg{group: "main", session: "ops", seq: 8,
		metric: map[string]any{"group": "main", "session": "ops"}})
	if got := ctxChip(m); got != "" {
		t.Fatalf("a usage-less per-session answer kept %q", got)
	}
}

// The one-time pre-compaction warning is per session: a second session of the
// same group crossing 80% warns too.
func TestCtxWarnPerSession(t *testing.T) {
	newCtxRig(t)
	m := ctxModel(t)
	m.width = 200
	hi := func(s string, seq uint64) metricsRespMsg {
		return metricsRespMsg{group: "main", session: s, seq: seq, metric: map[string]any{
			"group": "main", "session": s, "usage": map[string]any{"input_tokens": float64(170_000)}}}
	}
	countWarn := func(m Model) int {
		n := 0
		for _, l := range m.lines {
			if l.kind == "sys" && strings.Contains(l.text, "context 85% full") {
				n++
			}
		}
		return n
	}
	m, _ = update(t, m, hi("", 1))
	m, _ = update(t, m, hi("", 2))
	if n := countWarn(m); n != 1 {
		t.Fatalf("default session: %d warnings, want 1", n)
	}
	m.setActiveSession("main", "ops")
	m, _ = update(t, m, hi("ops", 3))
	if n := countWarn(m); n != 2 {
		t.Fatalf("ops crossing 80%% after default did: %d warnings, want 2", n)
	}
}

// ctxInit delivers the metrics answer of the startup fetch (Init) for the
// screen the model shows.
func ctxInit(t *testing.T, m Model) Model {
	t.Helper()
	msg, ok := metricsCmd(m.sock, m.cur, m.activeSession(m.cur), 0)().(metricsRespMsg)
	if !ok {
		t.Fatal("metricsCmd did not answer with a metricsRespMsg")
	}
	m, _ = update(t, m, msg)
	return m
}

// A switch onto a session still being created fetches nothing in the same
// command as the create (blank is right: no usage yet); the create's answer
// fetches it.
func TestCtxSwitchToCreatingSessionWaitsForCreate(t *testing.T) {
	prevCreate := sessionCreateCallFn
	sessionCreateCallFn = func(string, map[string]any) (map[string]any, error) { return map[string]any{}, nil }
	t.Cleanup(func() { sessionCreateCallFn = prevCreate })
	r := newCtxRig(t)
	r.usage[unreadKey("main", "")] = 20_000
	m := ctxModel(t)
	m, _ = ctxStep(t, m, tea.WindowSizeMsg{Width: 200, Height: 40})
	m = ctxInit(t, m)
	// /session <new> switches AND creates in one Update (switchSession).
	m.input.SetValue("/session fresh")
	m, n := ctxStep(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.activeSession("main") != "fresh" {
		t.Fatalf("active session %q, want fresh", m.activeSession("main"))
	}
	if n != 0 || ctxChip(m) != "" {
		t.Fatalf("switch onto a session being created: %d fetches, chip %q, want 0 and blank", n, ctxChip(m))
	}
	m, n = ctxStep(t, m, sessionCreatedMsg{group: "main", session: "fresh"})
	if n != 1 {
		t.Fatalf("the create landing fetched %d times, want 1", n)
	}
	if ctxChip(m) != "" {
		t.Fatalf("a new session shows %q, want blank (no usage yet)", ctxChip(m))
	}
}
