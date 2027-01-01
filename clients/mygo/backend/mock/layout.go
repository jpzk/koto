package mock

import (
	"fmt"
	"time"

	"koto/clients/mygo/backend"
)

// seedLayout fills the mock for layout checks (Options.Layout,
// ?mock=1&list=long): over 30 sessions in 5 groups with every row status
// (decision, stopped VM, provider retry, running turn, running goal,
// unread, age, new), every permission mode, long titles and names, goals
// and jobs, a goal set by a goal, a judge and an orphan job. m.live holds the activity frames every subscriber
// gets after its replay; two sessions the list, thread and panel shots do
// not open have stats, for the phone's Stats tab.
func (m *Mock) seedLayout() {
	grp := func(name, model, effort string, up bool) *backend.Group {
		g := &backend.Group{Name: name, Model: model, Effort: effort, Running: up, NewMode: "plan", Modes: allModes}
		if name == "codex" { // its harness has no plan mode
			g.NewMode, g.Modes = "", []string{"yolo"}
		}
		return g
	}
	// sess adds a session whose last message is age old.
	sess := func(g *backend.Group, s backend.Session, age time.Duration, lines ...line) {
		if len(lines) > 0 {
			s.Last = m.ts(-age)
		}
		m.add(g, s, 34.2, 68400, 5200, lines...)
		log := m.sess[key{g.Name, s.Name}].log
		for i := range log {
			log[i].TS = m.ts(-age - time.Duration(len(log)-1-i)*time.Minute)
		}
	}
	turn := func(q, a string) []line { return []line{user(q), assistant(a)} }

	main := grp("main", "claude-opus-5", "high", true)
	sess(main, backend.Session{Name: "default", Title: "sup, what is running right now?",
		Jobs: []backend.Job{{ID: "etfvt6fv", Status: "done", Cmd: "git clone koto"}}}, 3*time.Minute,
		user("sup, what is running right now?"),
		assistant("Two goals are active: `mygo-web` on builder and `btc-signal` on researcher. One job finished cleanly.\n\nThe release branch is still waiting for your decision, and the nightly sweep on infrastructure-nightly-sweeps retries its provider."),
		tool("bash", "cs-job list", "$ cs-job list\netfvt6fv  done  rc=0  git clone koto"),
		assistant("Clone finished in 27s, branch **feat/mygo-client** is ready. Next step:\n```sh\ngo test ./... && ./build-web.sh\n```\nThat takes about a minute."),
		user("ok, compare the funding-rate signal on 2024-2026 data against the plain momentum baseline and tell me which one survives fees"),
		assistant("Neither one does on its own. The funding-rate signal keeps 0.4 of its 0.9 Sharpe after fees, momentum keeps 0.1; combined they reach 0.6 with half the turnover."),
	)
	sess(main, backend.Session{Name: "triage", Title: "anything red in CI?", Unread: 1, Mode: "confirm", Pending: 1}, time.Minute,
		turn("anything red in CI?", "One job wants to delete a cache directory, I need your approval.")...)
	sess(main, backend.Session{Name: "release-1.19.0-candidate-with-a-long-session-name", Mode: "plan", Unread: 12,
		Title: "prepare the 1.19.0 release notes, collect every merged pull request since 1.18.2 and check the artifact hashes"}, 9*time.Minute,
		turn("prepare the 1.19.0 release notes, collect every merged pull request since 1.18.2 and check the artifact hashes", "Notes drafted, 41 pull requests.")...)
	sess(main, backend.Session{Name: "notes", Title: "notes"}, 26*time.Hour, assistant("Saved."))
	sess(main, backend.Session{Name: "scratch"}, 0)

	res := grp("researcher", "claude-opus-5", "medium", true)
	sess(res, backend.Session{Name: "btc-signal", Mode: "plan", Title: "backtest the funding-rate signal on 2024-2026 data and report the drawdown per quarter",
		Goals: []backend.Goal{
			{Name: "btc-signal", Status: "running", Iteration: 4, Max: 10},
			{Name: "funding-rate-divergence-paper-review", Status: "awaiting_approval", Iteration: 0, Max: 6},
			{Name: "fees", Status: "met", Iteration: 3, Max: 5}},
		Jobs: []backend.Job{
			{ID: "Kq2b9xLm", Status: "running", Cmd: "go run ./backtest -from 2024-01-01 -to 2026-12-01 -signal funding-rate"},
			{ID: "Pw81mzQa", Status: "done", Cmd: "go vet ./..."}}}, 6*time.Minute,
		turn("backtest the funding-rate signal on 2024-2026 data and report the drawdown per quarter", "Backtest running, early Sharpe on the 2024 split is 0.9 before fees.")...)
	sess(res, backend.Session{Name: "goal-btc-signal", Title: "iteration 4 of 10",
		Goals: []backend.Goal{{Name: "slippage-model", Status: "running", Iteration: 2, Max: 6}},
		Jobs: []backend.Job{
			{ID: "Vn3xTz8e", Status: "running", Cmd: "go run ./walkforward -folds 8"},
			{ID: "Rb6yUo2s", Status: "done", Cmd: "go build ./..."}, {ID: "Lt9kEi4d", Status: "done", Cmd: "go test ./..."}}}, 2*time.Minute, turn("iteration 4 of 10", "Working on item 3.")...)
	sess(res, backend.Session{Name: "goal-btc-signal-judge", Title: "review of iteration 3"}, 8*time.Minute, turn("review of iteration 3", "Criterion 2 is not met.")...)
	sess(res, backend.Session{Name: "goal-slippage-model", Title: "iteration 2 of 6",
		Jobs: []backend.Job{{ID: "Hd5rWq1c", Status: "running", Cmd: "go run ./slippage -book l2"}}}, 4*time.Minute, turn("iteration 2 of 6", "Fitting.")...)
	sess(res, backend.Session{Name: "sol-mev", Title: "which searchers land the most bundles on Solana this month?"}, 5*time.Hour,
		turn("which searchers land the most bundles on Solana this month?", "Three of them land 61%.")...)
	sess(res, backend.Session{Name: "papers", Title: "summarise the restaking slashing papers", Unread: 3}, 47*time.Minute,
		turn("summarise the restaking slashing papers", "Three papers, one page.")...)

	bld := grp("builder", "claude-opus-5", "", false)
	sess(bld, backend.Session{Name: "default", Title: "set up the web client as a goal",
		Goals: []backend.Goal{{Name: "mygo-web", Status: "paused", Iteration: 1, Max: 8}}},
		3*time.Hour, turn("set up the web client as a goal", "Goal mygo-web is set.")...)
	sess(bld, backend.Session{Name: "goal-mygo-web", Title: "scaffold the mygo web client, phase 1",
		Jobs: []backend.Job{{ID: "wasm01", Status: "orphaned", Cmd: "GOOS=js GOARCH=wasm go build"}}}, 3*time.Hour,
		turn("scaffold the mygo web client, phase 1", "Ledger created with 12 items.")...)
	sess(bld, backend.Session{Name: "kernel", Title: "rebuild the guest kernel with the csum_start fix"}, 50*time.Hour,
		turn("rebuild the guest kernel with the csum_start fix", "Built.")...)

	cod := grp("codex", "gpt-5.5-codex", "high", true)
	sess(cod, backend.Session{Name: "default", Title: "review the proxy allowlist for the minimax upstream"}, 30*time.Second,
		turn("review the proxy allowlist for the minimax upstream", "Reading daemon/proxy.go.")...)
	sess(cod, backend.Session{Name: "tests", Title: "make the otel tests deterministic", Mode: "confirm"}, 18*time.Hour,
		turn("make the otel tests deterministic", "Done, 40 runs without a failure.")...)
	sess(cod, backend.Session{Name: "docs", Title: "docs"}, 4*24*time.Hour, assistant("Docs updated."))

	inf := grp("infrastructure-nightly-sweeps", "claude-opus-5", "high", true)
	sess(inf, backend.Session{Name: "default", Title: "sweep every open port on the staging hosts"}, 12*time.Minute,
		turn("sweep every open port on the staging hosts", "Scanning.")...)
	sess(inf, backend.Session{Name: "disk", Title: "why does the staging disk fill up every night at three o'clock?"}, 31*time.Hour,
		turn("why does the staging disk fill up every night at three o'clock?", "Log rotation is off.")...)
	sess(inf, backend.Session{Name: "certs", Title: "renew the internal certificates"}, 6*24*time.Hour,
		turn("renew the internal certificates", "Renewed.")...)

	// A job of a goal that is not listed any more, and enough sessions to scroll.
	sess(inf, backend.Session{Name: "goal-port-audit", Gone: true, Jobs: []backend.Job{
		{ID: "Zq7nMb3v", Status: "running", Cmd: "nmap -p- staging"}, {ID: "Xc1vBn5m", Status: "done", Cmd: "nmap -p 1-1024 staging"}}}, 0)
	for i := range 14 {
		name := fmt.Sprintf("nightly-sweep-eu-central-host-%02d", i+1)
		sess(inf, backend.Session{Name: name, Title: "sweep host " + name + " and report every service that answers"}, time.Duration(8+i)*24*time.Hour,
			turn("sweep host "+name+" and report every service that answers", "Nothing new.")...)
	}
	m.groups = []backend.Group{*main, *res, *bld, *cod, *inf}
	act := func(group, session, phase string, turn time.Duration) backend.Event {
		return backend.Event{T: backend.EvActivity, Group: group, Session: session, Phase: phase, Since: m.ts(-turn)}
	}
	m.live = []backend.Event{
		act("codex", "default", "work", 65*time.Second),
		act("infrastructure-nightly-sweeps", "default", "retry", 12*time.Minute),
		act("researcher", "goal-btc-signal", "llm", 9*time.Second),
	}
	m.sess[key{"researcher", "goal-btc-signal"}].stats = &backend.Stats{TokS: 38, TokSAll: 61, Ctx: 0.34, Cache: 0.92, RL5h: 0.41, RL7d: 0.15, CPU: 0.88, Mem: 0.63, Space: 0.27}
	m.sess[key{"main", "release-1.19.0-candidate-with-a-long-session-name"}].stats = &backend.Stats{TokS: 23, TokSAll: 61, Ctx: 1, Cache: 0.4, RL5h: 0.41, RL7d: 0.15, CPU: 0.05, Mem: 0.37, Space: 0.71}
}
