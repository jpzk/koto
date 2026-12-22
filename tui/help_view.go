package main

// help_view.go — the ctrl+h cheatsheet modal.
//
// A near-fullscreen overlay listing every keybinding and slash command, so
// the whole keymap is readable in one place without fuzzy-filtering the
// palette for it. Ctrl+h used to open the fleet view (now ctrl+k): a help
// key wants the most guessable binding there is, and ^h is the one terminals
// have meant "help-ish" forever (and what a legacy ^H-backspace terminal
// sends by accident — landing in a harmless, esc-dismissable cheatsheet is
// the kindest possible fumble).
//
// Unlike the log/fleet views this is NOT a focus zone: m.focus stays where
// it was, the modal just owns key routing while open (the helpOpen block in
// handleKey, ahead of everything but the picker) and paints over the whole
// frame. There is no state to restore on close — the frame underneath was
// never torn down.

import (
	"strings"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// helpEntry is one cheatsheet row: the key/command on the left, what it does
// on the right. An empty key renders the desc as a plain note line.
type helpEntry struct {
	key  string
	desc string
}

// helpSection is a titled group of entries.
type helpSection struct {
	title   string
	entries []helpEntry
}

// helpSections is the cheatsheet's content. Static — the keymap doesn't change
// at runtime — and deliberately ASCII-only: monoFrame's fold is
// width-preserving per glyph, but spelled-out key names read better than any
// stand-in on both kinds of terminal.
//
// It has to be COMPLETE, because it is the only door the empty message bar
// points at: the placeholder used to list every slash command and now says
// "ctrl+h for the cheatsheet" instead (see newModel). Every verb dispatchInput
// accepts belongs here — anything else it sees is reported as unknown.
func helpSections() []helpSection {
	return []helpSection{
		{"GLOBAL KEYS", []helpEntry{
			{"ctrl+p", "command palette - every action in one fuzzy list"},
			{"ctrl+o", "jump to any group/session (fuzzy)"},
			{"ctrl+r", "recall prompt history for the current group"},
			{"ctrl+h", "this cheatsheet"},
			{"ctrl+n", "new group dialog - name, image, provider, network, ..."},
			{"ctrl+k", "fleet view - space/cpu/mem/tok-s per group"},
			{"ctrl+e", "edit the current group (provider, model, network, ...)"},
			{"alt+m in ctrl+n/ctrl+e", "group MCP access: allow-list, ceiling-only grants, rules, rate, effective preview (applied on create/save)"},
			{"ctrl+y", "schedules view - manage daemon cron schedules"},
			{"alt+m", "MCP connections view - daemon MCP registry (admin; also /mcp)"},
			{"ctrl+l", "daemon log view"},
			{"alt+]", "shared terminal (tmux) for the active session (fallback: ctrl+])"},
			{"ctrl+f", "fullscreen chat (hide the tree column)"},
			{"ctrl+@", "cycle to the next unread conversation"},
			{"alt+n", "new session dialog - name it, enter creates + switches"},
			{"alt+a", "tool-approval card (inline for the viewed session): ←→ select (Deny first), enter confirms, n deny, m deny+msg, esc later"},
			{"ctrl+v", "toggle mouse mode: wheel-scroll vs native select/copy (draft in bar: paste)"},
			{"ctrl+d", "expand/collapse tool output bodies"},
			{"alt+t", "expand/collapse thought bodies"},
			{"esc", "interrupt the in-flight turn / close view / close tree"},
			{"ctrl+shift+r", "reload the TUI (keeps the draft)"},
			{"ctrl+c", "interrupt the agent's turn (discard it; queued prompts continue)"},
			{"ctrl+b", "steer with the most recent queued prompt: cut the running turn, run it now (nothing queued: hint; tmux: C-b C-b)"},
		}},
		{"CHAT + TREE", []helpEntry{
			{"enter", "send message (in the tree too, which stays open; empty: no-op)"},
			{"alt+[", "toggle tree focus (fallback: esc / ctrl+[ when no turn runs)"},
			{"tab / shift+tab", "cycle this session's mode yolo > plan > confirm (backwards)"},
			{"up/down", "scroll chat; in the tree: move the cursor"},
			{"pgup/pgdn", "page scroll (home/end: top/bottom)"},
			{"right", "tree row, empty message bar: unfold one stage - group, then goals, then jobs (empty stage skipped)"},
			{"left", "fold back in reverse: jobs, then goals, then the group; on a child row folds its parent"},
			{"", "(*2j 1g) = still-folded jobs/goals, * live"},
			{"ctrl+t", "same stages as right, one per press; when all open, folds jobs + goals (works mid-draft)"},
			{"alt+c", "tree: collapse/expand the hovered row's group - hides all its sessions, goals, jobs"},
			{"", "on a session row with jobs/goals: collapses/expands that session only (left/right too)"},
			{"", "[+5] = collapsed group hiding 5 nodes ([*5]: something live); left on a folded group row collapses, right expands"},
			{"", "expanding a group restores each session's own open/folded state"},
			{"alt+shift+c", "tree: collapse all groups + their sessions / expand all (main keeps the peer groups listed)"},
			{"", "switching to a hidden session (/sw, /session, palette) auto-expands its group"},
			{"ctrl+s", "tree: stop hovered group VM (confirm modal: No / Yes)"},
			{"ctrl+x", "tree: destroy hovered group (type its name + enter) / session (No / Yes)"},
			{"", "hovering a job row shows a live tail of its output"},
		}},
		{"TERMINAL PANE (while focused)", []helpEntry{
			{"alt+]", "close the pane (fallback: ctrl+])"},
			{"ctrl+f", "zoom the pane to the whole frame"},
			{"ctrl+p", "command palette (still reachable)"},
			{"alt+esc", "toggle the tree column beside the pane"},
			{"alt+left/right", "focus the chat side / the terminal side"},
			{"", "every other key goes raw to the guest terminal"},
		}},
		{"FLEET VIEW (ctrl+k)", []helpEntry{
			{"up/down", "move the selection (tree cursor follows)"},
			{"s / c / m / t", "sort by space / cpu / mem / tok-s"},
			{"alt+[", "toggle the tree pane alongside"},
			{"shift+up/down", "move the tree cursor row-by-row (also in the log view)"},
			{"pgup/pgdn", "scroll the table"},
			{"esc / ctrl+k", "close"},
		}},
		{"SCHEDULES VIEW (ctrl+y)", []helpEntry{
			{"up/down", "move the selection"},
			{"t / space", "enable/disable the schedule"},
			{"r", "fire it now, out of band"},
			{"e / enter", "edit cron + message (new id: add-then-delete swap)"},
			{"d", "delete - then y/d confirms, any other key cancels"},
			{"/", "fuzzy search (msg/group/id) - enter keeps, esc clears"},
			{"g", "refresh the list"},
			{"esc / ctrl+y", "close"},
		}},
		{"MCP VIEW (alt+m)", []helpEntry{
			{"up/down", "move the selection"},
			{"g", "refresh the list"},
			{"enter", "detail: whitelist, per-group grants, effective set"},
			{"tab / e (detail)", "select a whitelisted group / edit its MCP access (ctrl+s applies)"},
			{"a", "add a connection (auth value from a 0600 file, or typed hidden)"},
			{"t", "disable / enable (disabled = absent at the gateway, grants kept)"},
			{"d", "delete (type the connection name to confirm)"},
			{"", "auth shows set/unset only; the upstream shows as host only"},
			{"", "non-admin client cert: read-only refusal (the daemon enforces it)"},
			{"esc / alt+m", "close"},
		}},
		{"SLASH COMMANDS", []helpEntry{
			{"/new <g> [provider] [model] [size=..]", "spawn a group (microVM)"},
			{"/sw <group>", "switch active group"},
			{"/session [name]", "switch chat session (default or - returns)"},
			{"/ls", "refresh the group list"},
			{"/compact [--fresh] [focus]", "summarize the session to free context (waits for a running turn)"},
			{"/clear [all]", "clear the session (all = the whole group)"},
			{"/stop [g]", "power off the group's VM (boots again on next send)"},
			{"/restart [g]", "restart the VM (applies network/size/root config)"},
			{"/destroy <g>", "destroy group + workspace (type its name to confirm)"},
			{"/interrupt", "interrupt the in-flight turn (same as ctrl+c / esc)"},
			{"/steer <text>", "cut the running turn and continue with <text> (idle: sent as a message)"},
			{"/steer", "bare: promote the most recent queued prompt to a steer (cut the turn, run it now) - same as ctrl+b"},
			{"/drain [all]", "discard the session's queued prompts (all = the whole group)"},
			{"/mode [yolo|plan|confirm]", "permission mode of this session (no arg = picker)"},
			{"/approve", "open the tool-approval card (same as alt+a; alias /inbox)"},
			{"/config [k=v ..]", "show or set group config (network, size, root, ports, ..)"},
			{"/sched ...", "schedules: list / add <cron> <msg> / on / off / del / run"},
			{"/mcp", "MCP connections view (same as alt+m)"},
			{"/goals ...", "goals: list / interrupt / .."},
			{"/prompt <name>", "fire a prompt file"},
			{"/runscript <file>", "run scripts/<file> in the group's microVM"},
			{"/shell", "open the shared terminal (same as alt+] / ctrl+])"},
			{"/themes", "color theme picker, live-previewed (default: terminal; /themes amber | <name> | list)"},
			{"/repaint", "force a full redraw"},
			{"/reload", "reload the TUI"},
			{"/exit", "exit the TUI (alias /quit; daemon and groups keep running)"},
		}},
	}
}

// helpContent renders the sections into viewport lines at a given width.
func helpContent(width int) string {
	title := lipgloss.NewStyle().Foreground(cAmber).Bold(true)
	keySt := lipgloss.NewStyle().Foreground(cWhite).Bold(true)
	desc := lipgloss.NewStyle().Foreground(cGray)
	clip := lipgloss.NewStyle().MaxWidth(max(1, width))

	var lines []string
	for i, sec := range helpSections() {
		// The key column is sized per section — the slash forms run to ~37
		// columns and one global width sized for them starved every key
		// section's description of half the frame.
		keyW := 0
		for _, e := range sec.entries {
			if n := len([]rune(e.key)); n > keyW {
				keyW = n
			}
		}
		// Narrow frame: give half to each column rather than starving the desc.
		if keyW > width/2 {
			keyW = max(8, width/2)
		}
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, clip.Render(title.Render(sec.title)))
		for _, e := range sec.entries {
			if e.key == "" {
				lines = append(lines, clip.Render("  "+desc.Italic(true).Render(e.desc)))
				continue
			}
			k := e.key
			if len(k) > keyW {
				k = truncRunes(k, keyW)
			}
			pad := strings.Repeat(" ", keyW-len([]rune(k))+2)
			lines = append(lines, clip.Render("  "+keySt.Render(k)+pad+desc.Render(e.desc)))
		}
	}
	return strings.Join(lines, "\n")
}

// helpBoxSize is the modal's outer footprint: almost the whole frame, with a
// one-cell margin each side so it still reads as a layer over the UI rather
// than a screen of its own.
func (m Model) helpBoxSize() (int, int) {
	return max(20, m.width-4), max(7, m.height-2)
}

// helpViewportSize is the scrollable interior: the box minus its border (2),
// horizontal padding (2), and the header + blank + hint rows inside (3).
func (m Model) helpViewportSize() (int, int) {
	bw, bh := m.helpBoxSize()
	return max(10, bw-4), max(1, bh-5)
}

// toggleHelp opens/closes the cheatsheet modal (ctrl+h).
func (m *Model) toggleHelp() {
	if m.helpOpen {
		m.helpOpen = false
		return
	}
	m.helpOpen = true
	w, h := m.helpViewportSize()
	if !m.helpVPReady {
		vp := viewport.New(w, h)
		vp.KeyMap = viewport.KeyMap{} // routed manually, like every other pane
		m.helpVP = vp
		m.helpVPReady = true
	}
	m.resizeHelpViewport()
	m.helpVP.GotoTop()
}

func (m *Model) resizeHelpViewport() {
	if !m.helpVPReady {
		return
	}
	w, h := m.helpViewportSize()
	m.helpVP.Width = w
	m.helpVP.Height = h
	m.helpVP.SetContent(helpContent(w))
}

// handleHelpKey routes keys while the modal is open: close keys and scroll
// keys, everything else swallowed (it's a modal — a stray keystroke must not
// land in the message bar or the tree underneath).
func (m Model) handleHelpKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+h", "q", "enter", "ctrl+c":
		// ctrl+c dismisses like the picker overlay does (it's the interrupt
		// key now, not the exit key — quitting is /exit).
		m.helpOpen = false
		return m, nil
	case "up":
		m.helpVP.ScrollUp(1)
	case "down":
		m.helpVP.ScrollDown(1)
	case "pgup":
		m.helpVP.HalfPageUp()
	case "pgdown":
		m.helpVP.HalfPageDown()
	case "home":
		m.helpVP.GotoTop()
	case "end":
		m.helpVP.GotoBottom()
	}
	return m, nil
}

// renderHelpView paints the modal as the whole frame: a bordered box
// centered over a blank ground. No splicing over the underlying view — the
// box covers all but a one-cell margin anyway, and ANSI-aware column
// splicing is exactly the complexity the picker overlay avoids by using
// full-width lines.
func (m Model) renderHelpView() string {
	bw, bh := m.helpBoxSize()
	head := lipgloss.NewStyle().Foreground(cAmber).Bold(true).Render("koto cheatsheet")
	scrollHint := ""
	if m.helpVPReady && m.helpVP.TotalLineCount() > m.helpVP.VisibleLineCount() {
		scrollHint = gl(" · ↑↓ scroll", " . up/dn scroll")
	}
	hint := lipgloss.NewStyle().Foreground(cGray).Render(
		"esc/ctrl+h close" + scrollHint + " · ctrl+p palette")
	body := ""
	if m.helpVPReady {
		body = m.helpVP.View()
	}
	inner := lipgloss.JoinVertical(lipgloss.Left, head, "", body, hint)
	box := lipgloss.NewStyle().
		BorderStyle(boxBorder(true)).
		BorderForeground(cAmber).
		Padding(0, 1).
		Width(bw - 2). // lipgloss adds the border on top of Width
		MaxHeight(bh).
		Render(inner)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box)
}
