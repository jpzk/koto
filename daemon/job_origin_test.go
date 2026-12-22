package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Job origin, end to end on the guest side of the wire (brief origin-check,
// 2026-12-22): a job started by `cs-job run` or `cs-job spawn` in a turn of
// session S must
//  1. record S in .cs/jobs/<id>/session (written by the real sidecar script
//     from KOTO_SESSION, which fcguest/turn.go exports per turn),
//  2. surface as JobInfo.Session == S through jobsListScript + parseJobsTSV
//     (the daemon mirror the TUI nests job rows by), and
//  3. post its job_done callback naming S, accepted by S's own ctl endpoint
//     (ctlBindEndpoint), so the daemon routes the wake-up to S.
//
// Default, named and goal sessions are all covered. A goal session's
// callback is then folded to default by recordJobDone (audit M42), which
// TestGoalOriginKeepsM42JobDoneFold pins; this test stops at the wire.
func TestJobOriginRunAndSpawnEveryKind(t *testing.T) {
	for _, bin := range []string{"sh", "flock", "setsid", "mktemp", "timeout", "base64", "stat"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH: %v", bin, err)
		}
	}
	src, err := os.ReadFile("../sidecar/cs-job")
	if err != nil {
		t.Fatal(err)
	}
	const jobsLine = "JOBS=/workspace/.cs/jobs\n"
	const notifyCall = "/sidecar/cs-job _notify"
	for _, want := range []string{jobsLine, notifyCall} {
		if !bytes.Contains(src, []byte(want)) {
			t.Fatalf("sidecar/cs-job no longer contains %q; update this test", strings.TrimSpace(want))
		}
	}
	dir := t.TempDir()
	jobs := filepath.Join(dir, "jobs")
	script := filepath.Join(dir, "cs-job")
	patched := bytes.Replace(src, []byte(jobsLine), []byte("JOBS="+jobs+"\n"), 1)
	patched = bytes.ReplaceAll(patched, []byte(notifyCall), []byte(script+" _notify"))
	if err := os.WriteFile(script, patched, 0o755); err != nil {
		t.Fatal(err)
	}
	// spawn = run -- cs-subagent; a stub keeps the LLM out of the test.
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "cs-subagent"), []byte("#!/bin/sh\necho \"sub: $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	type tc struct {
		name    string
		env     []string // KOTO_SESSION as the guest exports it
		want    string   // JobInfo.Session / normalized job_done session
		ep      string   // ctl endpoint session (ctl.d/<sess>)
		fileVal string   // raw .cs/jobs/<id>/session content
	}
	cases := []tc{
		{"default", []string{"KOTO_SESSION=default"}, "", "default", "default"},
		{"default-unset", nil, "", "default", "default"},
		{"named", []string{"KOTO_SESSION=triage"}, "triage", "triage", "triage"},
		{"goal", []string{"KOTO_SESSION=goal-x"}, "goal-x", "goal-x", "goal-x"},
	}
	type started struct {
		tc   tc
		verb string
		id   string
		ctl  string
	}
	var all []started
	for _, c := range cases {
		for _, verb := range []string{"run", "spawn"} {
			ctl := filepath.Join(dir, "ctl-"+c.name+"-"+verb)
			args := []string{script, "run", "--", "echo", "hi"}
			if verb == "spawn" {
				args = []string{script, "spawn", "summarise", "x"}
			}
			cmd := exec.Command("sh", args...)
			env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "KOTO_CTL=" + ctl}
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "KOTO_") && !strings.HasPrefix(kv, "PATH=") {
					env = append(env, kv)
				}
			}
			cmd.Env = append(env, c.env...)
			out, err := cmd.CombinedOutput()
			id := strings.TrimSpace(string(out))
			if err != nil || !jobIDRE.MatchString(id) {
				t.Fatalf("%s %s: cs-job: %v: %q", c.name, verb, err, out)
			}
			all = append(all, started{c, verb, id, ctl})
		}
	}

	// Wait for every job to finish and post its callback.
	deadline := time.Now().Add(30 * time.Second)
	for _, s := range all {
		for {
			b, _ := os.ReadFile(s.ctl)
			st, _ := os.ReadFile(filepath.Join(jobs, s.id, "status"))
			if strings.TrimSpace(string(st)) == "done" && bytes.HasSuffix(b, []byte("}\n")) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s %s: job %s never finished/notified (status %q, ctl %q)", s.tc.name, s.verb, s.id, st, b)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// (2) the daemon's mirror: run the real list walk over the job dir. This
	// is the JobInfo.Session assertion, the core of the origin question, so it
	// never skips. The guest runs the walk as /bin/sh, which is bash there,
	// and the script is bash-only (arrays, read -N, ${v//...}). Run it under a
	// busybox/dash sh and it dies with a syntax error, exit 2, before printing
	// a single record. So bash is required, and a host without it fails.
	walk := strings.ReplaceAll(jobsListScript, "/workspace/.cs/jobs", jobs)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash not on PATH (%v): the jobsListScript walk is bash-only and is this test's JobInfo.Session check, so it cannot be skipped", err)
	}
	lo, err := exec.Command(bash, "--posix", "-c", walk).Output()
	if err != nil {
		t.Fatalf("jobsListScript: %v\n%s", err, lo)
	}
	byID := map[string]JobInfo{}
	for _, j := range parseJobsTSV(string(lo)) {
		byID[j.ID] = j
	}

	for _, s := range all {
		label := s.tc.name + " " + s.verb
		// (1) the session file.
		raw, err := os.ReadFile(filepath.Join(jobs, s.id, "session"))
		if err != nil || string(raw) != s.tc.fileVal {
			t.Errorf("%s: session file = %q (%v), want %q", label, raw, err, s.tc.fileVal)
		}
		if s.verb == "spawn" {
			if o, _ := os.ReadFile(filepath.Join(jobs, s.id, "out")); !strings.Contains(string(o), "sub: summarise x") {
				t.Errorf("%s: spawn did not run cs-subagent: out %q", label, o)
			}
		}
		// (2) JobInfo.Session.
		j, ok := byID[s.id]
		switch {
		case !ok:
			t.Errorf("%s: job %s missing from the daemon mirror", label, s.id)
		case j.Session != s.tc.want:
			t.Errorf("%s: JobInfo.Session = %q, want %q", label, j.Session, s.tc.want)
		case s.verb == "spawn" && !strings.HasPrefix(j.Cmd, "cs-subagent summarise x"):
			t.Errorf("%s: spawn cmd = %q", label, j.Cmd)
		}
		// (3) the callback, as the guest's ctl endpoint for this session
		// would forward it.
		line, _ := os.ReadFile(s.ctl)
		req, err := ctlRequestFromJSON(bytes.TrimSpace(line))
		if err != nil {
			t.Errorf("%s: job_done does not parse: %v: %q", label, err, line)
			continue
		}
		if req.GetJobDone().GetId() != s.id {
			t.Errorf("%s: job_done id = %q, want %s", label, req.GetJobDone().GetId(), s.id)
		}
		req.EndpointSession = s.tc.ep
		if err := ctlBindEndpoint(req); err != nil {
			t.Errorf("%s: own endpoint refused the callback: %v", label, err)
			continue
		}
		got, err := normalizeSession(req.GetJobDone().GetSession())
		if err != nil || got != s.tc.want {
			t.Errorf("%s: job_done session = %q (%v), want %q", label, req.GetJobDone().GetSession(), err, s.tc.want)
		}
	}
}

// A job whose session file was rewritten to another session (any session in
// the group can, they share one uid) is attributed to the rewritten session
// in the mirror, and its callback is refused by the launching session's
// endpoint. Pins the current behaviour reported in origin-check REPORT.md:
// attribution is not a security boundary, and a tampered job loses its
// callback rather than waking a session it was not started in.
func TestJobOriginTamperedSessionCallbackRefused(t *testing.T) {
	req, err := ctlRequestFromJSON([]byte(`{"cmd":"job_done","id":"aaaaaaaa","rc":"0","total":0,"session":"other","out":""}`))
	if err != nil {
		t.Fatal(err)
	}
	req.EndpointSession = "triage"
	if err := ctlBindEndpoint(req); err == nil {
		t.Fatal("a job_done naming another session was accepted by triage's endpoint")
	}
	jobs := parseJobsTSV("aaaaaaaa\tdone\t0\tother\t1\t0\techo\n")
	if len(jobs) != 1 || jobs[0].Session != "other" {
		t.Fatalf("mirror = %+v", jobs)
	}
}

// goal_set as the guest tools send it: cs-goal writes to KOTO_CTL, the
// session's own ctl endpoint, so the daemon learns the caller from the
// endpoint (ctlBindEndpoint) rather than from the JSON. Default and named
// endpoints record themselves as the origin and surface in
// goalSessionOrigins (the TUI nests goal-<name> under that row). A goal
// session's endpoint is folded to default by resolveGoalOrigin: a goal set
// from inside a goal nests under the default row, not under the goal.
func TestGoalOriginViaEndpointEveryKind(t *testing.T) {
	const g = "orig-ep"
	goalOriginSetup(t, g)
	registerSession(g, "triage")
	registerSession(g, "goal-x")
	cases := []struct{ ep, name, want string }{
		{"default", "fromdef", ""},
		{"triage", "fromnamed", "triage"},
		{"goal-x", "fromgoal", ""},
	}
	withTurnFn(func(_, _, _ string) error { return nil }, func() {
		for _, c := range cases {
			req, err := ctlRequestFromJSON(ctlLine(t, map[string]any{
				"cmd": "goal_set", "name": c.name, "text": "t", "criteria": "1. c", "plan": true,
			}))
			if err != nil {
				t.Fatal(err)
			}
			req.EndpointSession = c.ep
			resp := ctlDispatchPB(g, req)
			if !resp.GetOk() {
				t.Fatalf("goal_set via endpoint %s: %s", c.ep, resp.GetError())
			}
			it := resp.GetGoal().GetItem()
			if it.GetOriginSession() != c.want {
				t.Errorf("goal_set via endpoint %s: origin = %q, want %q", c.ep, it.GetOriginSession(), c.want)
			}
			waitGoalByID(t, it.GetId(), goalStatusAwaiting)
			waitDriverIdle(t, it.GetId())
		}
		orig := goalSessionOrigins(g)
		if orig["goal-fromnamed"] != "triage" {
			t.Errorf("goalSessionOrigins = %v, want goal-fromnamed -> triage", orig)
		}
		for _, s := range []string{"goal-fromdef", "goal-fromgoal"} {
			if o, ok := orig[s]; ok {
				t.Errorf("default-origin goal %s listed with origin %q", s, o)
			}
		}
		// A JSON session that contradicts the endpoint is refused, not
		// silently re-attributed (one session claiming another's goal).
		req, _ := ctlRequestFromJSON(ctlLine(t, map[string]any{
			"cmd": "goal_set", "session": "triage", "name": "spoof", "text": "t", "criteria": "1. c", "plan": true,
		}))
		req.EndpointSession = "default"
		if resp := ctlDispatchPB(g, req); resp.GetOk() {
			t.Fatalf("default endpoint set a goal claiming origin triage: %+v", resp)
		}
	})
}
