package main

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// /steer — redirect the conversation on screen (daemon/steer.go).
//
// `/steer <text>` calls the daemon's Steer RPC for the CURRENT group and the
// session being viewed — the same handler `koto ctl steer` reaches, under the
// same ACL (a `steer` grant, or send+interrupt on the target). The text goes
// to the head of that session's queue and the in-flight turn, if any, is cut;
// the agent continues with the text.
//
// Idle session: the daemon runs the steer as a priority send (there is no
// turn to cut), and the TUI says so — "nothing to steer — sent as message".
// The text is never dropped.
//
// Goal sessions are refused by the daemon by design (a goal run is steered
// with `koto ctl goal steer` / the /goals verbs). The TUI does NOT pre-empt
// that refusal: the request goes to the daemon, which owns the rule, and its
// refusal is rendered as an error line with the way forward, never dropped.

const steerUsage = "usage: /steer <text>  — cut the running turn of this session and continue with <text> (idle: sent as a message). Bare /steer or ctrl+b promotes a queued ⏳ prompt (none queued now)"

// steerGoalHint follows the daemon's goal-session refusal.
const steerGoalHint = "goal sessions are steered with the goal verbs — /goals steer <text> (koto ctl goal steer), or /goals interrupt to take over"

// parseSteer reports whether v is a /steer command and returns its text
// (trimmed; "" for a bare /steer). "/steerx" is not /steer.
func parseSteer(v string) (text string, ok bool) {
	if v == "/steer" {
		return "", true
	}
	rest, found := strings.CutPrefix(v, "/steer")
	if !found || rest == "" {
		return "", false
	}
	switch rest[0] {
	case ' ', '\t', '\n', '\r':
		return strings.TrimSpace(rest), true
	}
	return "", false
}

// steerCmd turns a parsed /steer into the daemon call for the session on
// screen. A bare /steer promotes the session's most recent QUEUED prompt
// (steerQueuedCmd); with nothing queued it renders usage.
func (m *Model) steerCmd(text string) tea.Cmd {
	if text == "" {
		if m.cur != "" && m.hasQueuedHere() {
			return m.steerQueuedCmd()
		}
		m.addLine(logLine{kind: "err", group: m.cur, text: steerUsage})
		return nil
	}
	if m.cur == "" {
		m.addLine(logLine{kind: "err", text: "/steer: no group in focus"})
		return nil
	}
	sess := m.activeSession(m.cur)
	m.pushHistory(m.cur, sess, "/steer "+text)
	return daemonCmd(m.sock, "steer", m.cur, map[string]any{"msg": text, "session": sess})
}

// ---- promote a queued prompt (bare /steer, ctrl+b) -------------------------
//
// A prompt typed while a turn runs waits in the daemon's session queue (the
// amber ⏳ rows, the tree's ⏳N badge). Promoting it cuts the running turn and
// runs THAT prompt now, as a steer. The daemon does it in one locked step
// (daemon/steer_queued.go): the prompt leaves the queue and enters the steer
// lane together, so it never runs twice and is never lost — which a client-
// side /drain followed by /steer <text> could not promise.

// keySteerQueued promotes the most recent queued prompt of the session on
// screen. ctrl+b is bound nowhere else in koto-tui; the message bar loses
// bubbles' cursor-left on it (the left arrow still does that), the same trade
// ctrl+e and ctrl+k made. Under tmux's default prefix press it twice
// (C-b C-b); bare /steer does the same thing.
const keySteerQueued = "ctrl+b"

// steerQueuedNothing is the hint for ctrl+b with nothing queued here.
const steerQueuedNothing = "nothing queued in this session — " + keySteerQueued + " (or bare /steer) promotes a queued ⏳ prompt to a steer"

// lastPendingHere is the text of this TUI's most recent ⏳ row for the
// session on screen ("" = none).
func (m *Model) lastPendingHere() string {
	sess := m.activeSession(m.cur)
	p := m.pending[m.cur]
	for i := len(p) - 1; i >= 0; i-- {
		if p[i].session == sess {
			return p[i].text
		}
	}
	return ""
}

// hasQueuedHere: something waits in the session on screen. Our own ⏳ rows
// are per session; the daemon's Queued count is per group and also counts
// prompts other clients (ctl, scheduler) queued, which a bare promote can
// take too — the daemon answers "nothing queued" if they are elsewhere.
func (m *Model) hasQueuedHere() bool {
	if m.lastPendingHere() != "" {
		return true
	}
	return m.groups[m.cur].Queued > 0
}

// steerQueuedCmd asks the daemon to promote the session's most recent queued
// prompt. When this TUI queued it, its text rides along as an exact match so
// a stale view can never promote a different prompt.
func (m *Model) steerQueuedCmd() tea.Cmd {
	if m.cur == "" {
		m.addLine(logLine{kind: "err", text: "/steer: no group in focus"})
		return nil
	}
	sess := m.activeSession(m.cur)
	return daemonCmd(m.sock, "steer_queued", m.cur, map[string]any{"msg": m.lastPendingHere(), "session": sess})
}

// steerQueuedKey is ctrl+b: promote when something is queued here, else a
// hint (and nothing sent).
func (m *Model) steerQueuedKey() tea.Cmd {
	if m.cur == "" || !m.hasQueuedHere() {
		m.addLine(logLine{kind: "sys", group: m.cur, text: steerQueuedNothing})
		return nil
	}
	return m.steerQueuedCmd()
}

// handleSteerQueuedResp renders a promotion like handleSteerResp and drops
// the promoted ⏳ row (it is now the steer, not a queued prompt).
func (m *Model) handleSteerQueuedResp(msg daemonRespMsg) tea.Cmd {
	if msg.err != nil {
		e := strings.TrimPrefix(msg.err.Error(), "daemon: ")
		text := "steer queued refused: " + e
		if goalSession(msg.session) || strings.Contains(e, "goal_steer") || strings.Contains(e, "goal sessions") {
			text += " — " + steerGoalHint
		}
		m.addLine(logLine{kind: "err", group: msg.group, text: text})
		return nil
	}
	promoted, _ := msg.resp["text"].(string)
	m.dropPendingRow(msg.group, msg.session, promoted)
	if b, _ := msg.resp["interrupted"].(bool); b {
		m.addLine(logLine{kind: "sys", group: msg.group, text: "steered with queued prompt — running turn cut, continuing with it"})
	} else {
		m.addLine(logLine{kind: "sys", group: msg.group, text: "nothing to steer — queued prompt runs next"})
	}
	if msg.group == m.cur {
		m.refreshLog()
	}
	return listCmd(m.sock)
}

// dropPendingRow removes the most recent ⏳ row of g/session whose text is
// text (no-op when this TUI never queued it).
func (m *Model) dropPendingRow(g, session, text string) {
	if text == "" {
		return
	}
	p := m.pending[g]
	for i := len(p) - 1; i >= 0; i-- {
		if p[i].session == session && p[i].text == text {
			p = append(p[:i:i], p[i+1:]...)
			break
		}
	}
	if len(p) == 0 {
		delete(m.pending, g)
		return
	}
	m.pending[g] = p
}

// handleSteerResp renders the outcome of a steer.
func (m *Model) handleSteerResp(msg daemonRespMsg) tea.Cmd {
	if msg.err != nil {
		e := strings.TrimPrefix(msg.err.Error(), "daemon: ")
		text := "steer refused: " + e
		if goalSession(msg.session) || strings.Contains(e, "goal_steer") || strings.Contains(e, "goal sessions") {
			text += " — " + steerGoalHint
		}
		m.addLine(logLine{kind: "err", group: msg.group, text: text})
		return nil
	}
	if b, _ := msg.resp["interrupted"].(bool); b {
		m.addLine(logLine{kind: "sys", group: msg.group, text: "steered — running turn cut, continuing with your text"})
	} else {
		m.addLine(logLine{kind: "sys", group: msg.group, text: "nothing to steer — sent as message"})
	}
	return listCmd(m.sock)
}
