package shell

// icons.go: the line icons of the desktop layout, drawn here (24x24,
// stroke currentColor) rather than taken from an icon set.

import "github.com/egoist/mygo/ui"

func svg(body string) *ui.SVG {
	s, err := ui.ParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
	if err != nil {
		panic(err)
	}
	return s
}

var (
	icSidebar  = svg(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>`)
	icPanel    = svg(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M15 4v16"/>`)
	icTerminal = svg(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9l3 3-3 3M12 15h5"/>`)
	icSend     = svg(`<path d="M12 19V5M6 11l6-6 6 6"/>`)
	icStop     = svg(`<rect x="7" y="7" width="10" height="10" rx="1.5"/>`)
	icAttach   = svg(`<path d="M20 11.5l-7.8 7.8a5 5 0 0 1-7.1-7.1l8.5-8.5a3.3 3.3 0 0 1 4.7 4.7l-8.5 8.5a1.7 1.7 0 0 1-2.4-2.4l7.8-7.8"/>`)
	icChevron  = svg(`<path d="M9 6l6 6-6 6"/>`)
	icChevDown = svg(`<path d="M6 9l6 6 6-6"/>`)
	icCheck    = svg(`<circle cx="12" cy="12" r="9"/><path d="M8 12.5l2.7 2.7L16 10"/>`)
	icLogout   = svg(`<path d="M15 4h3a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-3M10 16l-4-4 4-4M6 12h10"/>`)
	icGoal     = svg(`<circle cx="12" cy="12" r="8.5"/><circle cx="12" cy="12" r="4.5"/><circle cx="12" cy="12" r="0.8"/>`)
	icJob      = svg(`<rect x="4" y="5" width="16" height="14" rx="2"/><path d="M8 10h8M8 14h5"/>`)
	icGroup    = svg(`<rect x="4" y="4" width="16" height="16" rx="3"/><path d="M9 12h6M12 9v6"/>`)
	icInbox    = svg(`<path d="M4 13l2.5-7.5A2 2 0 0 1 8.4 4h7.2a2 2 0 0 1 1.9 1.5L20 13v5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2z"/><path d="M4 13h4.5l1.5 2.5h4l1.5-2.5H20"/>`)
)
