package shell

// icons.go: the line icons of the desktop layout, drawn here (24x24,
// stroke currentColor) rather than taken from an icon set.

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

func svg(body string) *ui.SVG {
	s, err := ui.ParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
	if err != nil {
		panic(err)
	}
	return s
}

var (
	icSearch   = svg(`<circle cx="11" cy="11" r="6.5"/><path d="M16 16l4 4"/>`)
	icBack     = svg(`<path d="M15 6l-6 6 6 6"/>`)
	icChats    = svg(`<path d="M5 5h14a1 1 0 0 1 1 1v9a1 1 0 0 1-1 1h-8l-4 3v-3H5a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1z"/>`)
	icStats    = svg(`<path d="M5 20V11M12 20V5M19 20v-6"/>`)
	icSettings = svg(`<circle cx="12" cy="12" r="3"/><path d="M12 3v3M12 18v3M3 12h3M18 12h3M5.6 5.6l2.1 2.1M16.3 16.3l2.1 2.1M5.6 18.4l2.1-2.1M16.3 7.7l2.1-2.1"/>`)
	icInfo     = svg(`<circle cx="12" cy="12" r="9"/><path d="M12 11v6M12 7.5v.5"/>`)
	icPlus     = svg(`<path d="M12 5v14M5 12h14"/>`)
	icMinus    = svg(`<path d="M5 12h14"/>`)
	icFit      = svg(`<path d="M4 9V5a1 1 0 0 1 1-1h4M15 4h4a1 1 0 0 1 1 1v4M20 15v4a1 1 0 0 1-1 1h-4M9 20H5a1 1 0 0 1-1-1v-4"/>`)
	icMore     = svg(`<path d="M6 12v.01M12 12v.01M18 12v.01" stroke-width="2.6"/>`)
	icFilter   = svg(`<path d="M4 7h16M7 12h10M10 17h4"/>`)
	icSidebar  = svg(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>`)
	icPanel    = svg(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M15 4v16"/>`)
	icTerminal = svg(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9l3 3-3 3M12 15h5"/>`)
	icPlace    = svg(`<path d="M12 21s7-6.2 7-11.5a7 7 0 0 0-14 0C5 14.8 12 21 12 21z"/><circle cx="12" cy="9.5" r="2.5"/>`)
	icSend     = svg(`<path d="M12 19V5M6 11l6-6 6 6"/>`)
	icMic      = svg(`<rect x="9" y="3.5" width="6" height="11" rx="3"/><path d="M5.5 11.5a6.5 6.5 0 0 0 13 0M12 18v3"/>`)
	icDown     = svg(`<path d="M12 5v14M6 13l6 6 6-6"/>`)
	icStop     = svg(`<rect x="7" y="7" width="10" height="10" rx="1.5"/>`)
	icPlay     = svg(`<path d="M8 5.5v13l10.5-6.5z" fill="currentColor"/>`)
	icPause    = svg(`<path d="M8.5 6v12M15.5 6v12" stroke-width="3"/>`)
	icSound    = svg(`<path d="M4 9.5v5h3.5L12 18.5v-13L7.5 9.5z"/><path d="M15.5 9.5a4 4 0 0 1 0 5M18 7a7.5 7.5 0 0 1 0 10"/>`)
	icMuted    = svg(`<path d="M4 9.5v5h3.5L12 18.5v-13L7.5 9.5z"/><path d="M15.5 10l4.5 4.5M20 10l-4.5 4.5"/>`)
	icAttach   = svg(`<path d="M20 11.5l-7.8 7.8a5 5 0 0 1-7.1-7.1l8.5-8.5a3.3 3.3 0 0 1 4.7 4.7l-8.5 8.5a1.7 1.7 0 0 1-2.4-2.4l7.8-7.8"/>`)
	icChevron  = svg(`<path d="M9 6l6 6-6 6"/>`)
	icChevDown = svg(`<path d="M6 9l6 6 6-6"/>`)
	icClose    = svg(`<path d="M6.5 6.5l11 11M17.5 6.5l-11 11"/>`)
	icChevUp   = svg(`<path d="M6 15l6-6 6 6"/>`)
	icCheck    = svg(`<circle cx="12" cy="12" r="9"/><path d="M8 12.5l2.7 2.7L16 10"/>`)
	icPin      = svg(`<path d="M9 4h6l-.8 6.2 3.3 3.3h-11l3.3-3.3z"/><path d="M12 13.5V20"/>`)
	icLogout   = svg(`<path d="M15 4h3a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-3M10 16l-4-4 4-4M6 12h10"/>`)
	icGoal     = svg(`<circle cx="12" cy="12" r="8.5"/><circle cx="12" cy="12" r="4.5"/><circle cx="12" cy="12" r="0.8"/>`)
	icJob      = svg(`<rect x="4" y="5" width="16" height="14" rx="2"/><path d="M8 10h8M8 14h5"/>`)
	icGroup    = svg(`<rect x="4" y="4" width="16" height="16" rx="3"/><path d="M9 12h6M12 9v6"/>`)
	icInbox    = svg(`<path d="M4 13l2.5-7.5A2 2 0 0 1 8.4 4h7.2a2 2 0 0 1 1.9 1.5L20 13v5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2z"/><path d="M4 13h4.5l1.5 2.5h4l1.5-2.5H20"/>`)
)

// Agent glyphs for the session rows. The contract has no provider field,
// so the glyph is derived from Group.Model (see agentKind): a derivation
// of real data, never a guess. Unknown or empty models get the dot.
var (
	icAgentClaude = svg(`<path d="M12 3v18M3 12h18M5.6 5.6l12.8 12.8M18.4 5.6L5.6 18.4"/>`)
	icAgentOpenAI = svg(`<path d="M12 3l7.8 4.5v9L12 21l-7.8-4.5v-9z"/><circle cx="12" cy="12" r="3"/>`)
	icAgentDot    = svg(`<circle cx="12" cy="12" r="3.5"/>`)
)

// agentKind maps a model name to its agent family: "claude" for claude-*,
// "openai" for gpt-*/o1-3*/codex, "" for anything else (generic dot).
func agentKind(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(m, "claude"):
		return "claude"
	case strings.HasPrefix(m, "gpt"), strings.Contains(m, "codex"),
		strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"):
		return "openai"
	}
	return ""
}

func agentIcon(model string) *ui.SVG {
	switch agentKind(model) {
	case "claude":
		return icAgentClaude
	case "openai":
		return icAgentOpenAI
	}
	return icAgentDot
}
