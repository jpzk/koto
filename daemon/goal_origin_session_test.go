package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// markBusy flags sessions of g as having a turn in flight (what the queue
// worker does around a real turn) until the returned func is called.
func markBusy(t *testing.T, g string, sessions ...string) func() {
	t.Helper()
	queuesMu.Lock()
	for _, s := range sessions {
		inFlightSess[sessKey(g, s)] = true
	}
	queuesMu.Unlock()
	done := false
	undo := func() {
		if done {
			return
		}
		done = true
		queuesMu.Lock()
		for _, s := range sessions {
			delete(inFlightSess, sessKey(g, s))
		}
		queuesMu.Unlock()
	}
	t.Cleanup(undo)
	return undo
}

// ctlGoalSet runs a ctl goal_set as owner and returns the created item.
func ctlGoalSet(t *testing.T, owner string, m map[string]any) goalItem {
	t.Helper()
	m["cmd"] = "goal_set"
	raw := ctlDispatch(owner, ctlLine(t, m))
	resp, ok := raw.(goalResp)
	if !ok || !resp.OK {
		t.Fatalf("ctl goal_set %v: %+v", m, raw)
	}
	return resp.Item
}

// A ctl goal_set without "session" (raw JSON, as every goal example in the
// prompt used to be written) takes its origin from the one named chat
// session with a turn in flight: that turn is the writer. No turn, several,
// the default session or a goal session keep the default origin; an explicit
// session always wins; a goal set on a peer never takes an origin. Inferred
// origins nest the run under that session (goalSessionOrigins).
func TestCtlGoalSetOriginWithAndWithoutSession(t *testing.T) {
	const g, peer = "orig-infer", "orig-infer-peer"
	goalOriginSetup(t, g, peer, ctlMainGroup)
	for _, s := range []string{"chat2", "chat3"} {
		registerSession(g, s)
	}
	registerSession(peer, "chat2")
	withTurnFn(func(_, _, _ string) error { return nil }, func() {
		cases := []struct {
			name    string
			session any // nil = key omitted
			busy    []string
			want    string
		}{
			{"explicit", "chat3", []string{"chat2"}, "chat3"},
			{"omitted-busy-chat", nil, []string{"chat2"}, "chat2"},
			{"empty-busy-chat", "", []string{"chat2"}, "chat2"},
			{"omitted-idle", nil, nil, ""},
			{"omitted-default-busy", nil, []string{""}, ""},
			{"omitted-two-busy", nil, []string{"chat2", "chat3"}, ""},
			{"omitted-chat-and-default", nil, []string{"chat2", ""}, ""},
			{"omitted-goal-session", nil, []string{"goal-other"}, ""},
			{"explicit-default", "default", []string{"chat2"}, ""},
		}
		for i, c := range cases {
			undo := markBusy(t, g, c.busy...)
			m := map[string]any{"name": "inf" + string(rune('a'+i)), "text": "t", "criteria": "1. c", "plan": true}
			if c.session != nil {
				m["session"] = c.session
			}
			it := ctlGoalSet(t, g, m)
			undo()
			if it.OriginSession != c.want {
				t.Errorf("%s: origin %q, want %q", c.name, it.OriginSession, c.want)
			}
			waitGoalByID(t, it.ID, goalStatusAwaiting)
			orig := goalSessionOrigins(g)
			work := goalWorkSessionFor(goalSessionSlug(it))
			if c.want == "" {
				if o, ok := orig[work]; ok {
					t.Errorf("%s: default-origin run nested under %q", c.name, o)
				}
			} else if orig[work] != c.want {
				t.Errorf("%s: goalSessionOrigins[%s] = %q, want %q (TUI nesting)", c.name, work, orig[work], c.want)
			}
			if _, err := goalCancel(g, it.Name); err != nil {
				t.Fatal(err)
			}
			waitDriverIdle(t, it.ID)
		}

		// main -> peer: main's busy session is not the peer's origin, and a
		// busy chat in the PEER does not make main's goal look self-set.
		undo := markBusy(t, ctlMainGroup, "chat2")
		undoPeer := markBusy(t, peer, "chat2")
		it := ctlGoalSet(t, ctlMainGroup, map[string]any{"group": peer, "name": "fromain", "text": "t", "criteria": "1. c"})
		undo()
		undoPeer()
		if it.OriginSession != "" {
			t.Fatalf("main->peer goal got origin %q", it.OriginSession)
		}
		waitDriverIdle(t, it.ID)
	})
}

// A goal set over ctl WITHOUT "session" from a busy named chat session hands
// both its accepted and its cap-terminated turn back to THAT session.
func TestCtlGoalSetOmittedSessionHandoffToOrigin(t *testing.T) {
	const g = "orig-hand"
	goalOriginSetup(t, g)
	registerSession(g, "lab")
	type turn struct{ sess, msg string }
	handoff := make(chan turn, 4)
	withTurnFn(func(gg, session, msg string) error {
		switch goalRole(session) {
		case roleWork:
			if strings.Contains(msg, "meet me") {
				_ = recordGoalDone(gg, "", "did it")
			}
		case roleJudge:
			_ = recordGoalVerdict(gg, "", true, "")
		default:
			if gg == g {
				handoff <- turn{session, msg}
			}
		}
		return nil
	}, func() {
		expect := func(wantSess, wantText string) {
			t.Helper()
			select {
			case tr := <-handoff:
				if tr.sess != wantSess || !strings.Contains(tr.msg, wantText) {
					t.Fatalf("handoff went to %q (%q...), want %q containing %q", tr.sess, firstLine(tr.msg), wantSess, wantText)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no handoff turn (want session %q)", wantSess)
			}
		}
		for _, c := range []struct{ name, text, want string }{
			{"acc1", "meet me", "goal finished"},
			{"cap1", "never done", "WITHOUT completing"},
		} {
			undo := markBusy(t, g, "lab")
			m := map[string]any{"name": c.name, "text": c.text, "criteria": "1. c", "plan": false}
			if c.name == "cap1" {
				m["max_iterations"] = 1
			}
			it := ctlGoalSet(t, g, m)
			undo()
			if it.OriginSession != "lab" {
				t.Fatalf("%s: origin %q, want lab", c.name, it.OriginSession)
			}
			waitGoalTerminal(t, g)
			expect("lab", c.want)
			waitDriverIdle(t, it.ID)
		}
	})
}

// Mode check on an omitted "session": it counts as the DEFAULT session,
// never as "no restriction"; a busy confirm session restricts; and a running
// background job of a confirm session restricts after its turn ended (the
// gap: only the default session's mode was counted, so a cs-job from a
// confirm session could start a yolo goal).
func TestCtlGoalSetOmittedSessionModeCheck(t *testing.T) {
	const g = "orig-mode"
	goalOriginSetup(t, g)
	registerSession(g, "careful")
	registerSession(g, "chat")
	if _, err := storeSessionMode(g, "careful", modeConfirm); err != nil {
		t.Fatal(err)
	}
	setJobs := func(jobs []JobInfo) {
		jobsMu.Lock()
		jobsCache[g] = jobsCacheEntry{jobs: jobs, at: time.Now()}
		jobsMu.Unlock()
	}
	t.Cleanup(func() { jobsMu.Lock(); delete(jobsCache, g); jobsMu.Unlock() })
	withTurnFn(func(_, _, _ string) error { return nil }, func() {
		run := func(label string, busy []string, jobs []JobInfo, defMode, want string) {
			t.Helper()
			if _, err := storeSessionMode(g, "", defMode); err != nil {
				t.Fatal(err)
			}
			setJobs(jobs)
			undo := markBusy(t, g, busy...)
			it := ctlGoalSet(t, g, map[string]any{"name": label, "text": "t", "criteria": "1. c", "mode": "yolo", "plan": true})
			undo()
			setJobs(nil)
			if it.Mode != want {
				t.Errorf("%s: goal mode %q, want %q", label, it.Mode, want)
			}
			waitGoalByID(t, it.ID, goalStatusAwaiting)
			if _, err := goalCancel(g, label); err != nil {
				t.Fatal(err)
			}
			waitDriverIdle(t, it.ID)
		}
		run("m-idle", nil, nil, modeYolo, modeYolo)
		run("m-defconf", nil, nil, modeConfirm, modeConfirm)
		run("m-busy", []string{"careful"}, nil, modeYolo, modeConfirm)
		run("m-job", nil, []JobInfo{{ID: "j1", Session: "careful", Status: "running"}}, modeYolo, modeConfirm)
		run("m-jobdone", nil, []JobInfo{{ID: "j2", Session: "careful", Status: "done"}}, modeYolo, modeYolo)
		run("m-jobchat", nil, []JobInfo{{ID: "j3", Session: "chat", Status: "running"}}, modeYolo, modeYolo)
	})
}

// csGoalScript installs sidecar/cs-goal into dir with its /workspace/.cs
// paths pointed at csDir (the only change, as in TestInboxE2E).
func csGoalScript(t *testing.T, dir, csDir string) string {
	t.Helper()
	for _, b := range []string{"sh", "sed", "tr", "timeout", "tail", "head", "wc", "cat", "sleep"} {
		if _, err := exec.LookPath(b); err != nil {
			t.Fatalf("cs-goal needs %s: %v", b, err)
		}
	}
	b, err := os.ReadFile(filepath.Join("..", "sidecar", "cs-goal"))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "cs-goal")
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(string(b), "/workspace/.cs", csDir)), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// cs-goal builds one JSON line per call: hostile text cannot add keys,
// change the verb or break the framing; session comes from $KOTO_SESSION;
// numbers and enums are validated before anything is written.
func TestCsGoalQuoting(t *testing.T) {
	dir := t.TempDir()
	csDir := filepath.Join(dir, "cs")
	if err := os.MkdirAll(csDir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := csGoalScript(t, dir, csDir)
	ctlFile := filepath.Join(csDir, "ctl") // a plain file: captures the line
	text := "a\"b\\c\nline2\tTAB $(id) `id` ',\"cmd\":\"stop\",\"group\":\"x\"} é☃\x01"
	crit := "1. \"},{\"cmd\":\"goal_cancel"
	sess := "lab\",\"mode\":\"yolo"
	runCS := func(env []string, args ...string) (string, int) {
		c := exec.Command(script, args...)
		c.Env = append(os.Environ(), append([]string{"CS_GOAL_WAIT=0"}, env...)...)
		out, err := c.CombinedOutput()
		rc := 0
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), rc
	}
	readLine := func() map[string]any {
		t.Helper()
		b, err := os.ReadFile(ctlFile)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), "\n"); n != 1 || !strings.HasSuffix(string(b), "\n") {
			t.Fatalf("want exactly one line, got %d: %q", n, b)
		}
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("not JSON: %v: %q", err, b)
		}
		if _, err := ctlRequestFromJSON(b); err != nil {
			t.Fatalf("strict ctl decode refused %q: %v", b, err)
		}
		_ = os.Remove(ctlFile)
		return m
	}
	keys := func(m map[string]any) []string {
		var k []string
		for x := range m {
			k = append(k, x)
		}
		sort.Strings(k)
		return k
	}

	out, rc := runCS([]string{"KOTO_SESSION=" + sess}, "set", "-n", "flaky", "-t", text, "-c", crit, "-i", "7", "-p", "noplan", "-m", "confirm")
	if rc != 0 {
		t.Fatalf("set rc=%d: %s", rc, out)
	}
	m := readLine()
	if want := []string{"cmd", "criteria", "max_iterations", "mode", "name", "plan", "session", "text"}; !reflect.DeepEqual(keys(m), want) {
		t.Fatalf("keys %v, want %v", keys(m), want)
	}
	wantText := strings.ReplaceAll(strings.ReplaceAll(text, "\t", " "), "\x01", "")
	if m["cmd"] != "goal_set" || m["text"] != wantText || m["criteria"] != crit || m["session"] != sess ||
		m["name"] != "flaky" || m["mode"] != "confirm" || m["plan"] != false || m["max_iterations"] != json.Number("7") {
		t.Fatalf("set line = %#v", m)
	}

	_, rc = runCS(nil, "set", "-t", "t", "-c", "c")
	if rc != 0 {
		t.Fatal("minimal set failed")
	}
	if m := readLine(); m["session"] != "" || !reflect.DeepEqual(keys(m), []string{"cmd", "criteria", "session", "text"}) {
		t.Fatalf("minimal set without KOTO_SESSION = %#v", m)
	}

	for _, verb := range []string{"approve", "pause", "resume", "cancel", "interrupt"} {
		_, rc = runCS([]string{"KOTO_SESSION=chat"}, verb, "a\"b", "-G", "g\\1")
		if rc != 0 {
			t.Fatalf("%s rc=%d", verb, rc)
		}
		m := readLine()
		if m["cmd"] != "goal_"+verb || m["name"] != "a\"b" || m["group"] != "g\\1" || len(m) != 3 {
			t.Fatalf("%s line = %#v (GoalGroupReq has no session field)", verb, m)
		}
	}
	if _, rc = runCS(nil, "status"); rc != 0 {
		t.Fatal("status failed")
	}
	if m := readLine(); !reflect.DeepEqual(m, map[string]any{"cmd": "goal_status"}) {
		t.Fatalf("status line = %#v", m)
	}
	if _, rc = runCS([]string{"KOTO_SESSION=chat"}, "steer", "flaky", "db \"first\"\nthen ui"); rc != 0 {
		t.Fatal("steer failed")
	}
	if m := readLine(); m["cmd"] != "goal_steer" || m["name"] != "flaky" || m["text"] != "db \"first\"\nthen ui" || m["from_session"] != "chat" || len(m) != 4 {
		t.Fatalf("steer line = %#v", m)
	}

	// Validation: nothing is written for a bad number, enum or verb.
	for _, args := range [][]string{
		{"set", "-t", "t", "-c", "c", "-i", "7,\"group\":\"x\""},
		{"set", "-t", "t", "-c", "c", "-i", "0"},
		{"set", "-t", "t", "-c", "c", "-i", "1000"},
		{"set", "-t", "t", "-c", "c", "-p", "true"},
		{"set", "-t", "t", "-c", "c", "-m", "yolo\""},
		{"set", "-t", "t"},
		{"set", "-t", "t", "-c", "c", "-x", "y"},
		{"status", "name"},
		{"stop"},
		{"steer", "only-name"},
	} {
		if out, rc := runCS(nil, args...); rc != 2 {
			t.Errorf("%q: rc=%d (want 2 usage): %s", args, rc, out)
		}
		if _, err := os.Stat(ctlFile); err == nil {
			t.Errorf("%q wrote a ctl line", args)
			_ = os.Remove(ctlFile)
		}
	}
}

// End to end through the guest ctl path (strict protojson -> ctlDispatchPB,
// the e2eGuestShim of TestInboxE2E): cs-goal set from a named session
// records that session as the origin and nests the run; status, steer and
// cancel are accepted; a hostile name is refused without
// creating anything.
func TestCsGoalThroughCtl(t *testing.T) {
	const g = "orig-csgoal"
	goalOriginSetup(t, g)
	registerSession(g, "chat2")
	dir := t.TempDir()
	csDir := filepath.Join(dir, "cs")
	if err := os.MkdirAll(csDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(csDir, "ctl"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := csGoalScript(t, dir, csDir)
	withTurnFn(func(_, _, _ string) error { return nil }, func() {
		stop := e2eGuestShim(t, g, csDir, t.Logf)
		defer stop()
		run := func(args ...string) (string, int) {
			c := exec.Command(script, args...)
			c.Env = append(os.Environ(), "KOTO_SESSION=chat2", "CS_GOAL_WAIT=10")
			out, err := c.CombinedOutput()
			if ee, ok := err.(*exec.ExitError); ok {
				return string(out), ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			return string(out), 0
		}
		text := "make \"it\" pass\nreliably $(id)"
		out, rc := run("set", "-n", "viacs", "-t", text, "-c", "1. tests \\ pass", "-i", "3")
		if rc != 0 || !strings.Contains(out, `"ok":true`) {
			t.Fatalf("cs-goal set rc=%d: %s", rc, out)
		}
		it := waitGoal(t, g, goalStatusAwaiting)
		if it.Name != "viacs" || it.Text != text || it.Criteria != "1. tests \\ pass" || it.MaxIterations != 3 {
			t.Fatalf("goal = %+v", it)
		}
		if it.OriginSession != "chat2" {
			t.Fatalf("origin %q, want chat2 (from KOTO_SESSION)", it.OriginSession)
		}
		if o := goalSessionOrigins(g)[goalWorkSessionFor(goalSessionSlug(it))]; o != "chat2" {
			t.Fatalf("not nested under chat2: %q", o)
		}
		for _, args := range [][]string{{"status"}} {
			if out, rc := run(args...); rc != 0 {
				t.Fatalf("cs-goal %v rc=%d: %s", args, rc, out)
			}
		}
		if out, rc := run("steer", "viacs", "focus on \"db\" first"); rc != 0 {
			t.Fatalf("cs-goal steer rc=%d: %s", rc, out)
		}
		if out, rc := run("cancel", "viacs"); rc != 0 {
			t.Fatalf("cs-goal cancel rc=%d: %s", rc, out)
		}
		waitDriverIdle(t, it.ID)

		before := len(goalsOf(g))
		if out, rc := run("set", "-n", "a\",\"b", "-t", "t", "-c", "c"); rc != 1 || strings.Contains(out, `"ok":true`) {
			t.Fatalf("hostile name accepted rc=%d: %s", rc, out)
		}
		if n := len(goalsOf(g)); n != before {
			t.Fatalf("hostile name created a goal (%d -> %d)", before, n)
		}
	})
}

func goalsOf(g string) []goalItem {
	goalLock.Lock()
	defer goalLock.Unlock()
	var out []goalItem
	for _, it := range goals {
		if it.Group == g {
			out = append(out, it)
		}
	}
	return out
}

// The goal section of prompts/global.md is what agents copy. Every goal_set
// example must carry the caller's session (cs-goal does, raw JSON must say
// "session"), cs-goal must be shipped, and the handoff must be described as
// going to the session that set the goal, not the default session.
func TestGlobalPromptGoalExamplesCarrySession(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "prompts", "global.md"))
	if err != nil {
		t.Fatal(err)
	}
	p := string(b)
	if _, err := os.Stat(filepath.Join("..", "sidecar", "cs-goal")); err != nil {
		t.Fatalf("prompt relies on sidecar/cs-goal: %v", err)
	}
	if !strings.Contains(p, "cs-goal set ") {
		t.Fatal("no cs-goal set example in prompts/global.md")
	}
	for i, line := range strings.Split(p, "\n") {
		if strings.Contains(line, `"cmd":"goal_set"`) && !strings.Contains(line, `"session":"'"$KOTO_SESSION"'"`) {
			t.Errorf("global.md:%d: raw goal_set example without the caller session: %s", i+1, strings.TrimSpace(line))
		}
	}
	flat := strings.Join(strings.Fields(p), " ")
	for _, stale := range []string{
		"handed back to this default session",
		"your default session receives",
		"default unless you passed",
	} {
		if strings.Contains(flat, stale) {
			t.Errorf("global.md still says %q", stale)
		}
	}
	if !strings.Contains(flat, "the session that set it receives") {
		t.Error("global.md does not say the setting session receives the finished turn")
	}
}
