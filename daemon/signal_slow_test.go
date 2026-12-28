//go:build linux

package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"koto-protocol/pb"
)

// eachShell runs fn once per POSIX shell on this host: the guest's /bin/sh is
// dash or bash depending on the image, and the Go image has busybox ash.
func eachShell(t *testing.T, fn func(t *testing.T, sh string)) {
	t.Helper()
	seen := map[string]bool{}
	for _, name := range []string{"sh", "dash", "bash"} {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		t.Run(name+"="+filepath.Base(real), func(t *testing.T) { fn(t, p) })
	}
}

// runAttempt runs one signal script to its end and returns its output.
func runAttempt(t *testing.T, sh, script string) string {
	t.Helper()
	out, _ := exec.Command(sh, "-c", script).CombinedOutput()
	return string(out)
}

// procState is the state letter of pid, "" when it is gone.
func procState(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	s := string(b)
	if i := strings.LastIndex(s, ") "); i >= 0 && i+2 < len(s) {
		return s[i+2 : i+3]
	}
	return ""
}

func waitPidFile(t *testing.T, path string) int {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		b, err := os.ReadFile(path)
		if p, perr := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && perr == nil {
			t.Cleanup(func() { _ = syscall.Kill(p, syscall.SIGKILL) })
			return p
		}
	}
	t.Fatalf("no pid in %s", path)
	return 0
}

// TestSignalAgentSlowGuest: a guest where a fork+exec costs a second and about
// 100 processes run. The old script ran sed (and cut) for every process and
// never got past its walk inside the host's 15 s.
func TestSignalAgentSlowGuest(t *testing.T) {
	slow := t.TempDir()
	for _, tool := range []string{"sed", "cut", "tr"} {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		// exec -a is not POSIX: busybox needs its applet name as an argument.
		run := real
		if r, _ := filepath.EvalSymlinks(real); filepath.Base(r) == "busybox" {
			run = r + " " + tool
		}
		if err := os.WriteFile(filepath.Join(slow, tool), []byte("#!/bin/sh\nsleep 1\nexec "+run+" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 100; i++ {
		c := exec.Command("sleep", "300")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	}
	t.Setenv("PATH", slow+":"+os.Getenv("PATH"))
	eachShell(t, func(t *testing.T, sh string) {
		for _, sig := range []string{"INT", "KILL"} {
			t.Run(sig, func(t *testing.T) {
				root := t.TempDir()
				_, wDone, pids, dir := cutTree(t, root, "slow", `'exit 130'`)
				start := time.Now()
				out := runAttempt(t, sh, signalAgentScript(root, "slow", sig))
				took := time.Since(start)
				t.Logf("%s: %v", sig, took)
				if out != "" {
					t.Errorf("output %q, want none", out)
				}
				if took > 7*time.Second {
					t.Errorf("took %v, the host gives up at %v", took, signalAgentTimeout)
				}
				if !dead(wDone) {
					t.Fatal("worker survived")
				}
				assertCutTreeGone(t, sig, pids, dir)
			})
		}
	})
}

// commTree is a worker whose detached tool has a name made to mislead a parser
// of /proc/<pid>/stat, and that tool's own detached child: the walk only
// reaches the child by reading the tool's line right.
func commTree(t *testing.T, root, sess, comm string) (w int, done chan struct{}, tool, child int) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, comm)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsetsid sh -c 'echo $$ >\"$D/child\"; while :; do sleep 1; done' &\necho $$ >\"$D/tool\"\nwhile :; do sleep 1; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", `trap 'exit 130' INT; setsid "$BIN" & while :; do sleep 1; done`)
	c.Env = append(os.Environ(), "D="+dir, "BIN="+bin)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done = make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	t.Cleanup(func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); <-done })
	register(t, root, sess, c.Process.Pid)
	tool, child = waitPidFile(t, filepath.Join(dir, "tool")), waitPidFile(t, filepath.Join(dir, "child"))
	b, err := os.ReadFile("/proc/" + strconv.Itoa(tool) + "/comm")
	if err != nil || string(b) != comm+"\n" {
		t.Fatalf("comm = %q, %v; want %q", b, err, comm)
	}
	return c.Process.Pid, done, tool, child
}

// TestSignalAgentOddComm: names with spaces, parentheses and a newline are cut
// at the LAST ") ", and a bystander whose name spells out "child of the
// worker" is not taken for one.
func TestSignalAgentOddComm(t *testing.T) {
	eachShell(t, func(t *testing.T, sh string) {
		for _, comm := range []string{"a b (c) d", ") S 1 1 1 (x", "x) R 1\n1 (y", "((  ))"} {
			t.Run(strconv.Quote(comm), func(t *testing.T) {
				root := t.TempDir()
				w, done, tool, child := commTree(t, root, "odd", comm)
				lie := ") S " + strconv.Itoa(w) + " 1"
				if len(lie) > 15 {
					t.Fatalf("comm %q too long", lie)
				}
				_, lieDone := fakeWorker(t, t.TempDir(), lie)
				if out := runAttempt(t, sh, signalAgentScript(root, "odd", "INT")); out != "" {
					t.Errorf("output %q", out)
				}
				if treeProcLive(tool) || treeProcLive(child) {
					t.Errorf("tool live=%v, its child live=%v", treeProcLive(tool), treeProcLive(child))
				}
				if !dead(done) {
					t.Error("worker survived INT")
				}
				if !alive(lieDone) {
					t.Error("a bystander was killed for its name")
				}
			})
		}
	})
}

// cutAt returns the script with extra put in front of its one line `anchor`.
func cutAt(t *testing.T, script, anchor, extra string) string {
	t.Helper()
	if n := strings.Count(script, anchor); n != 1 {
		t.Fatalf("anchor %q found %d times", anchor, n)
	}
	return strings.Replace(script, anchor, extra+"\n"+anchor, 1)
}

// TestSignalAgentCutOffAttemptRecovered: an attempt that dies half way leaves
// the worker stopped; the next one ends the turn all the same, the tools
// included, and nothing of another session is touched by either.
func TestSignalAgentCutOffAttemptRecovered(t *testing.T) {
	cuts := map[string][2]string{
		"worker stopped": {"    T=\" $roots \"\n", "kill -KILL $$"},
		"tree stopped":   {"    left=\n    if [ \"$SIG\" = KILL ]; then\n", "kill -KILL $$"},
		// Only the first (deepest) member is dead.
		"half killed": {"    left=\n    if [ \"$SIG\" = KILL ]; then\n", "set -- $K; kill -KILL $1; kill -KILL $$"},
	}
	eachShell(t, func(t *testing.T, sh string) {
		for name, cut := range cuts {
			for _, second := range []string{"INT", "KILL"} {
				t.Run(name+"/"+second, func(t *testing.T) {
					root := t.TempDir()
					w, done, tool, child := commTree(t, root, "op", "tool (1) x")
					ow, oDone, oTool, oChild := commTree(t, root, "op2", "tool (1) x")

					runAttempt(t, sh, cutAt(t, signalAgentScript(root, "op", "INT"), cut[0], cut[1]))
					for end := time.Now().Add(3 * time.Second); procState(w) != "T"; time.Sleep(10 * time.Millisecond) {
						if time.Now().After(end) {
							t.Fatalf("worker state %q after the cut, want T", procState(w))
						}
					}
					if out := runAttempt(t, sh, signalAgentScript(root, "op", second)); out != "" {
						t.Errorf("second attempt: %q", out)
					}
					if treeProcLive(tool) || treeProcLive(child) {
						t.Errorf("tool live=%v, its child live=%v", treeProcLive(tool), treeProcLive(child))
					}
					if !dead(done) {
						t.Fatal("worker survived the second attempt")
					}
					if !alive(oDone) {
						t.Error("other session's worker died")
					}
					for _, p := range []int{ow, oTool, oChild} {
						if s := procState(p); s == "" || s == "Z" || s == "T" {
							t.Errorf("other session's process %d is in state %q", p, s)
						}
					}
				})
			}
		}
	})
}

// TestSignalAgentKillsHungPredecessor: fc-agent lets a script run on after the
// host gave up on it, so the next attempt ends it before it starts. A stale
// or foreign entry in the file (right pid, wrong start time) is left alone.
func TestSignalAgentKillsHungPredecessor(t *testing.T) {
	eachShell(t, func(t *testing.T, sh string) {
		root := t.TempDir()
		sess := "hung" + strconv.Itoa(os.Getpid())
		last := "/tmp/koto-stop-" + workerSessionKey(sess)
		t.Cleanup(func() { _ = os.Remove(last) })
		w, done, _, child := commTree(t, root, sess, "tool")
		old := exec.Command(sh, "-c", cutAt(t, signalAgentScript(root, sess, "INT"), "    T=\" $roots \"\n", "while :; do sleep 1; done"))
		if err := old.Start(); err != nil {
			t.Fatal(err)
		}
		oldDone := make(chan struct{})
		go func() { _ = old.Wait(); close(oldDone) }()
		t.Cleanup(func() { _ = old.Process.Kill(); <-oldDone })
		for end := time.Now().Add(5 * time.Second); procState(w) != "T"; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("first attempt never stopped the worker")
			}
		}
		runAttempt(t, sh, signalAgentScript(root, sess, "INT"))
		if !dead(oldDone) {
			t.Error("the hung attempt still runs")
		}
		if !dead(done) || treeProcLive(child) {
			t.Error("the tree survived")
		}

		by, byDone := fakeWorker(t, t.TempDir(), "bystander")
		if err := os.WriteFile(last, []byte(strconv.Itoa(by.Process.Pid)+" 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runAttempt(t, sh, signalAgentScript(root, sess, "INT"))
		if !alive(byDone) {
			t.Error("a process that only shares the pid was killed")
		}
	})
}

// TestSignalAgentLegacyWalk: a guest without the registry. Worker and session
// must both match; the session is a whole value, not a prefix.
func TestSignalAgentLegacyWalk(t *testing.T) {
	eachShell(t, func(t *testing.T, sh string) {
		bin, sess := t.TempDir(), "leg"+strconv.Itoa(os.Getpid())
		_, hit := fakeWorker(t, bin, "claude-code", "KOTO_SESSION="+sess)
		_, longer := fakeWorker(t, bin, "claude-code", "KOTO_SESSION="+sess+"2")
		_, other := fakeWorker(t, bin, "something", "KOTO_SESSION="+sess)
		script := signalAgentScript("/nonexistent/reg", sess, "INT")
		if out := runAttempt(t, sh, script); out != "" {
			t.Errorf("output %q", out)
		}
		if !dead(hit) {
			t.Error("worker survived")
		}
		if !alive(longer) || !alive(other) {
			t.Error("a process of another session, or no worker, was signalled")
		}
		if out := runAttempt(t, sh, script); !strings.Contains(out, "no-agent-process") {
			t.Errorf("nothing left: got %q", out)
		}
	})
}

// TestSignalAgentOneAttemptAtATime: while one attempt runs, INT gives way at
// once and KILL waits; and a script that was itself killed is an error, not a
// delivered signal.
func TestSignalAgentOneAttemptAtATime(t *testing.T) {
	fcHarness(t)
	began, release := make(chan string, 4), make(chan int32)
	ln := fakeFC(t, "tg", func(port int, c net.Conn) {
		defer c.Close()
		req := &pb.AgentRequest{}
		if err := fcReadFrame(c, fcFrameMaxHost, req); err != nil {
			return
		}
		s := req.GetExec().GetScript()
		began <- strings.SplitN(s[strings.Index(s, "SIG='")+5:], "'", 2)[0]
		fcWriteFrame(c, &pb.AgentResponse{Ok: true, Rc: <-release})
	})
	defer ln.Close()
	fcMu.Lock()
	prev := fcVMs["tg"]
	fcVMs["tg"] = &fcVM{pid: os.Getpid()}
	fcMu.Unlock()
	t.Cleanup(func() {
		fcMu.Lock()
		defer fcMu.Unlock()
		if prev == nil {
			delete(fcVMs, "tg")
		} else {
			fcVMs["tg"] = prev
		}
	})

	first, kill := make(chan error, 1), make(chan error, 1)
	go func() { first <- signalAgent("tg", "", "INT") }()
	if s := <-began; s != "INT" {
		t.Fatalf("first attempt sent %q", s)
	}
	if err := signalAgent("tg", "", "INT"); !errors.Is(err, errSignalBusy) {
		t.Errorf("second INT: %v, want errSignalBusy", err)
	}
	go func() { kill <- signalAgent("tg", "", "KILL") }()
	select {
	case s := <-began:
		t.Fatalf("%s reached the guest beside the first attempt", s)
	case <-time.After(300 * time.Millisecond):
	}
	release <- 0
	if err := <-first; err != nil {
		t.Errorf("first attempt: %v", err)
	}
	if s := <-began; s != "KILL" {
		t.Fatalf("then %q ran, want KILL", s)
	}
	release <- 137
	if err := <-kill; err == nil {
		t.Error("a script killed in the guest was reported as a delivered signal")
	}
}
