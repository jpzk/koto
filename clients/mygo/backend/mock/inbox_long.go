package mock

import (
	"fmt"
	"strings"
	"time"

	"koto/clients/mygo/backend"
)

// LongInbox is an inbox of long notices for layout checks: unbroken
// tokens (paths, hashes, URLs), multi-paragraph bodies, long titles and
// options, and enough items (24) that the list has to scroll.
func LongInbox(now time.Time) []backend.InboxItem {
	ts := float64(now.Unix())
	url := "https://github.com/jpzk/koto/actions/runs/20251227162635/job/57291034857?pr=240&check_suite_focus=true#step:7:1342"
	hash := strings.Repeat("9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", 2)
	para := "The nightly sweep found that the release branch and develop disagree on the pinned golang image digest, " +
		"so the wasm build in CI and the local build no longer produce the same artifact hash."
	items := []backend.InboxItem{
		{Kind: "approval", ID: "lap1", Group: "main", Session: "triage", Title: "bash",
			Body:  "find /workspace/koto-wt/inbox-mobile/clients/mygo/dist/web/assets/very/deeply/nested/build/output/directory/that/never/ends -name '*.wasm' -delete && sha256sum " + hash,
			Input: `{"command":"find /workspace -name '*.wasm' -delete && sha256sum ` + hash + `","description":"` + para + `","timeout":120000}`,
			TS:    ts - 420, Deadline: ts + 510},
		{Kind: "ask", ID: "lask1", Group: "researcher", Session: "btc-signal-backtest-2026-q4-funding-rate-divergence",
			Title:   "which environment should the funding-rate divergence backtest run against before the next iteration?",
			Body:    para + "\n\n" + para + "\n\nReply with an option or type a free-form answer.",
			Options: []string{"staging-eu-west-1-with-replayed-orderbook-snapshots", "production-read-only-mirror", "neither"}, TS: ts - 300},
		{Kind: "plan", ID: "inbox-mobile-layout-overflow-regression-fix", Group: "builder", Session: "goal-inbox-mobile-layout-overflow-regression-fix",
			Title: "goal plan: inbox-mobile-layout-overflow-regression-fix",
			Body:  "1. reproduce at 390x844 with long notices\n2. clamp the dialog to the viewport\n3. wrap unbroken tokens such as " + url + "\n\n" + para,
			TS:    ts - 90},
		{Kind: "note", ID: "ln1", Group: "builder", Title: "build broken: " + url, Body: "main red since 14:02, see " + url,
			Severity: "high", TS: ts - 600},
	}
	for i := 0; len(items) < 24; i++ {
		items = append(items, backend.InboxItem{Kind: "note", ID: fmt.Sprintf("ln%d", i+2), Group: "watcher",
			Title: fmt.Sprintf("notice %d: Supercalifragilisticexpialidocious_unbroken_identifier_%s", i+1, hash[:48]),
			Body:  para + "\n\n" + url, TS: ts - float64(700+60*i)})
	}
	return items
}
