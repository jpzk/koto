package mock

import (
	"time"

	"koto/clients/mygo/backend"
)

// MixedInbox has every kind of item and both severities in several groups:
// something for each filter, and rows to swipe.
func MixedInbox(now time.Time) []backend.InboxItem {
	ts := float64(now.Unix())
	note := func(id, group, session, sev, src, title, body string, ago float64) backend.InboxItem {
		return backend.InboxItem{Kind: "note", ID: id, Group: group, Session: session, Severity: sev, Source: src, Title: title, Body: body, TS: ts - ago}
	}
	return []backend.InboxItem{
		{Kind: "approval", ID: "mx1", Group: "main", Session: "triage", Title: "bash", Body: "rm -rf build/cache",
			Input: `{"command":"rm -rf build/cache","description":"free the disk"}`, TS: ts - 300, Deadline: ts + 3600},
		{Kind: "ask", ID: "mx2", Group: "researcher", Session: "btc-signal", Title: "Which environment should the backtest use?",
			Options: []string{"staging", "production"}, TS: ts - 90},
		note("mx3", "builder", "", "high", "guest", "Build broken", "The main branch is red since 14:02, two tests fail.", 600),
		note("mx4", "main", "triage", "normal", "guest", "Nightly sweep done", "All five modules are green, nothing to do.", 1500),
		note("mx5", "researcher", "btc-signal", "normal", "guest", "Backtest finished", "Sharpe 0.9 before fees. The report is in the session.", 2400),
		note("mx6", "builder", "", "high", "daemon", "Disk almost full", "builder has used 91% of its disk.", 4200),
		note("mx7", "main", "default", "normal", "daemon", "Update available", "A new version of koto is ready to install.", 7500),
	}
}
