package main

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Context-fill indicator and the pre-compaction warning (design.md §7).
//
// The ctx chip used to divide by one global CTX_WINDOW (200k) whatever the
// group ran on. The window is now per model, from conservative built-ins; the
// CTX_WINDOW env var still overrides everything. An unknown model gets the
// default: guessing a bigger window under-reports fill, which is the
// dangerous direction, because the harness then auto-compacts before the
// operator was told to.

const (
	defaultCtxWindow = 200_000

	// ctxWarnFrac is where the chip turns amber and the one-time warning
	// fires. It sits below every harness's own auto-compact trigger (codex
	// 90% of the window, pi window-16384, claude "approaching the limit") so
	// the operator can compact with their own focus first.
	ctxWarnFrac = 0.80
	// ctxAlertFrac is where the chip turns rose and carries a "!".
	ctxAlertFrac = 0.90
	// ctxRearmFrac is the hysteresis: the warning re-arms only after fill
	// drops below this (a compact does that), so it cannot flap at 80%.
	ctxRearmFrac = 0.70
)

// ctxWindowFor returns the context window (tokens) to measure fill against.
// override > 0 (the CTX_WINDOW env var) wins over the model table.
func ctxWindowFor(model string, override int) int {
	if override > 0 {
		return override
	}
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case m == "":
		return defaultCtxWindow
	case m == "claude-opus-5-6" || m == "claude-sonnet-5-6":
		// 1M native, no "[1m]" suffix (platform.claude.com/docs/en/models/overview;
		// claude-code CHANGELOG 2.1.354). Exact ids only: unknown never guesses bigger.
		return 1_000_000
	case strings.HasPrefix(m, "claude") || strings.HasPrefix(m, "opus") ||
		strings.HasPrefix(m, "sonnet") || strings.HasPrefix(m, "haiku"):
		// Claude Code's 1M-context variants are spelled "<model>[1m]".
		if strings.HasSuffix(m, "[1m]") {
			return 1_000_000
		}
		return 200_000
	case strings.HasPrefix(m, "gpt-5") || strings.HasPrefix(m, "gpt-6"):
		// codex model family context_window (codex-rs core client_tests.rs:471).
		return 272_000
	}
	return defaultCtxWindow
}

// ctxTier buckets a fill fraction: 0 normal, 1 warn, 2 alert.
func ctxTier(frac float64) int {
	switch {
	case frac >= ctxAlertFrac:
		return 2
	case frac >= ctxWarnFrac:
		return 1
	}
	return 0
}

// ctxColor is the chip colour for a fill fraction.
func ctxColor(frac float64) lipgloss.Color {
	switch ctxTier(frac) {
	case 2:
		return cRose
	case 1:
		return cAmber
	}
	return cWhite
}

// ctxHint is the short suffix rendered after the ctx chip: it names the verb
// at the warn tier and shouts at the alert tier.
func ctxHint(frac float64) string {
	switch ctxTier(frac) {
	case 2:
		return "! /compact"
	case 1:
		return "/compact"
	}
	return ""
}

// ctxFill is the active group's context fill (tokens / window) from the
// retained usage snapshot, and whether there is any usage at all.
func (m Model) ctxFill(group string, metric map[string]any) (float64, bool) {
	ctx := sumCtxTokens(metric)
	if ctx <= 0 {
		return 0, false
	}
	w := ctxWindowFor(m.groups[group].Model, m.ctxWindow)
	if w <= 0 {
		return 0, true
	}
	return float64(ctx) / float64(w), true
}

// ctxWarnCheck runs the one-time pre-compaction warning for a session after a
// fresh usage sample. It returns the warning text when it should be printed
// now, "" otherwise. Keyed per group AND session: the usage snapshot is the
// session's own last call (daemon/sessusage.go), and a compact empties one
// session's context, not its siblings'.
func (m *Model) ctxWarnCheck(group, session string, frac float64) string {
	if m.ctxWarned == nil {
		m.ctxWarned = map[string]bool{}
	}
	k := unreadKey(group, session)
	if frac < ctxRearmFrac {
		delete(m.ctxWarned, k)
		return ""
	}
	if frac < ctxWarnFrac || m.ctxWarned[k] {
		return ""
	}
	m.ctxWarned[k] = true
	return fmt.Sprintf("context %d%% full — /compact [focus] to summarize now, "+
		"or the harness will auto-compact on its own terms soon", int(frac*100))
}

// compactCommand handles the TUI's /compact [--fresh] [instructions]. The
// daemon's Send handler recognises the text and turns it into a compaction
// request queued behind any running turn (daemon/compact.go), so the TUI only
// has to pass it through to the session on screen — without the optimistic
// ⏳ row, since no `prompt` event will ever pop it (the daemon answers with
// `compact` notes instead).
func (m *Model) compactCommand(v string) (string, map[string]any, bool) {
	if v != "/compact" && !strings.HasPrefix(v, "/compact ") {
		return "", nil, false
	}
	return "compact", map[string]any{"msg": v, "session": m.activeSession(m.cur)}, true
}

// formatCompactNote renders a daemon "compact" event as a transcript line.
func formatCompactNote(text string) string {
	return ic(icCog) + " " + text
}

// screenKey is the group+session on screen (unreadKey), "" with no group.
func (m Model) screenKey() string {
	if m.cur == "" {
		return ""
	}
	return unreadKey(m.cur, m.activeSession(m.cur))
}

// metricsFollowScreen is run by Update with the screen key from BEFORE the
// message: when the message switched the group or session on screen (a /sw,
// a /session, a tree pick, coming back to a session), it fetches that one's
// metric at once. Only an actual switch fires, so modal-open and no-op keys
// still return no command. A switch onto a session this TUI is still
// creating (alt+n, /session <new>) has no usage to fetch yet: the chip is
// already blank, and the fetch fires when the create lands (its
// sessionCreatedMsg), not in the same command as the create request. The
// held snapshot already reads as blank for the new screen (metricFor), so
// the chip shows nothing until the answer lands, never another session's
// value, and never waits for the 5s poll.
func (m *Model) metricsFollowScreen(before string, raw tea.Msg) tea.Cmd {
	now := m.screenKey()
	if now == "" {
		return nil
	}
	s := m.activeSession(m.cur)
	if r, ok := raw.(sessionCreatedMsg); ok {
		if r.err != nil || r.group != m.cur || r.session != s {
			return nil
		}
	} else if now == before || m.creating[sessKey(m.cur, s)] != nil {
		return nil
	}
	m.metricSeq++
	return metricsCmd(m.sock, m.cur, s, m.metricSeq)
}

// metricFor is the held metric when it belongs to the group+session on
// screen, nil otherwise (right after a switch, until the fetch lands).
func (m Model) metricFor() map[string]any {
	if m.metricGroup != m.cur || m.metricSession != m.activeSession(m.cur) {
		return nil
	}
	return m.metric
}

// applyMetric folds one metrics answer into the held snapshot. Dropped: an
// answer for another group or session than the one on screen (it was asked
// before a switch and arrived after it), and an answer older than the newest
// one applied. Otherwise, for the same group+session the usage/ratelimit
// retention of mergeMetric applies; a new group+session replaces the
// snapshot outright.
func (m *Model) applyMetric(msg metricsRespMsg) {
	if msg.group != m.cur || msg.session != m.activeSession(m.cur) {
		return
	}
	if msg.seq < m.metricSeqDone {
		return
	}
	m.metricSeqDone = msg.seq
	if msg.group == m.metricGroup && msg.session == m.metricSession {
		// venice credit headers ride in "ratelimit" and are absent from
		// non-inference calls: retain them like usage.
		next := msg.metric
		if _, scoped := msg.metric["session"]; !scoped {
			// An old daemon's per-group answer: retain usage across the
			// usage-less lines (see the metric field comment). A
			// per-session answer without usage means the session has
			// none (cleared), so it is not papered over.
			next = mergeMetric(m.metric, next, "usage")
		}
		m.metric = mergeMetric(m.metric, next, "ratelimit")
	} else {
		m.metric, m.metricGroup, m.metricSession = msg.metric, msg.group, msg.session
	}
	if frac, ok := m.ctxFill(m.metricGroup, m.metric); ok {
		if w := m.ctxWarnCheck(m.metricGroup, m.metricSession, frac); w != "" {
			m.addLine(logLine{kind: "sys", group: m.metricGroup, text: w})
		}
	}
}

// metricsCallFn is the metrics RPC; a seam for tests.
var metricsCallFn = daemonCall
