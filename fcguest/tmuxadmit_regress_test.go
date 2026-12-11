package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// VG-2 regression: tmux keys its server socket by the CALLER's uid
// (${TMUX_TMPDIR:-/tmp}/tmux-<uid>/default). Sessions are spawned as the
// worker, so the shell-session cap must count them by asking as the worker
// too. A fake tmux on PATH models that: as workerUID it reports more than
// shellSessionMax sessions; as anyone else it fails like a missing server.
// The admit query must see the worker's sessions and refuse a new name.
func TestTmuxSessionAdmitQueriesWorkerServer(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to drop to the worker uid (run in the test container)")
	}
	dir, err := os.MkdirTemp("", "vg2-tmux-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil { // the worker must be able to exec it
		t.Fatal(err)
	}
	held := shellSessionMax + 6
	script := fmt.Sprintf(`#!/bin/sh
if [ "$(id -u)" != "%d" ]; then
  echo "error connecting to /tmp/tmux-$(id -u)/default (No such file or directory)" >&2
  exit 1
fi
i=0
while [ $i -lt %d ]; do echo "s$i"; i=$((i+1)); done
`, workerUID, held)
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	type res struct {
		ok bool
		n  int
	}
	admit := func(name string) res {
		done := make(chan res, 1)
		go func() { ok, n := tmuxSessionAdmit(name); done <- res{ok, n} }()
		// Stand in for PID 1's wait4(-1) reaper while the query runs.
		deadline := time.After(20 * time.Second)
		for {
			select {
			case r := <-done:
				return r
			case <-deadline:
				t.Fatal("tmuxSessionAdmit did not return")
			default:
			}
			var ws unix.WaitStatus
			pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
			if err == nil && pid > 0 {
				onReaped(pid, ws)
				continue
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	if r := admit("brand-new"); r.ok || r.n != held {
		t.Fatalf("new session with %d worker sessions held: admit=(%v,%d), want (false,%d) - the cap query did not reach the worker's tmux server", held, r.ok, r.n, held)
	}
	// Attaching to an existing session is still allowed at the cap.
	if r := admit("s3"); !r.ok {
		t.Fatalf("attach to existing session refused: admit=(%v,%d)", r.ok, r.n)
	}
}
