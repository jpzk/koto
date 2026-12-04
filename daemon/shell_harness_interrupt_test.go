//go:build linux

package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"koto-protocol/pb"
)

// An interactive harness in the shared terminal (`claude` from /shell,
// fcguest/shellharness.go) must survive the turn's interrupt, steer and
// escalation KILL — and the reverse: ending the shell harness leaves the turn
// worker alone. Runs the REAL signalAgent script (fake guest exec runs it
// locally) against a registered turn worker and an unregistered "shell
// harness" that looks as much like a claude worker as possible: argv
// "claude-code", even KOTO_SESSION=default in its env (the shim strips it,
// but the registry path must not depend on that), in its own session like a
// tmux pane.
func TestInterruptSparesShellHarness(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid(1) not available")
	}
	fcHarness(t)
	ln := fakeFC(t, "tg", func(port int, c net.Conn) {
		defer c.Close()
		req := &pb.AgentRequest{}
		if err := fcReadFrame(c, fcFrameMaxHost, req); err != nil {
			return
		}
		ex := req.GetExec()
		if ex == nil {
			fcWriteFrame(c, &pb.AgentResponse{Ok: false, Error: "unexpected op"})
			return
		}
		out, err := exec.Command("sh", "-c", ex.Script).CombinedOutput()
		rc := 0
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		}
		fcWriteFrame(c, &pb.AgentResponse{Ok: true, Out: out, Rc: int32(rc)})
	})
	defer ln.Close()
	fcMu.Lock()
	prevVM := fcVMs["tg"]
	fcVMs["tg"] = &fcVM{pid: os.Getpid()}
	fcMu.Unlock()
	t.Cleanup(func() {
		fcMu.Lock()
		if prevVM == nil {
			delete(fcVMs, "tg")
		} else {
			fcVMs["tg"] = prevVM
		}
		fcMu.Unlock()
	})

	start := func(setsid bool) *exec.Cmd {
		cmd := exec.Command("sh", "-c", "trap 'exit 0' INT; while :; do sleep 0.1; done", "claude-code")
		cmd.Env = append(os.Environ(), "KOTO_SESSION=default")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: !setsid, Setsid: setsid}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Process.Kill() })
		return cmd
	}
	reg := t.TempDir()
	prevReg := workerRegistryRoot
	workerRegistryRoot = reg
	t.Cleanup(func() { workerRegistryRoot = prevReg })
	register := func(pid int) {
		d := filepath.Join(reg, workerSessionKey(""))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, strconv.Itoa(pid)), []byte("default\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	waitDone := func(cmd *exec.Cmd) chan struct{} {
		ch := make(chan struct{})
		go func() { _ = cmd.Wait(); close(ch) }()
		return ch
	}

	shell := start(true)
	shellDone := waitDone(shell)
	alive := func(what string) {
		t.Helper()
		select {
		case <-shellDone:
			t.Fatalf("shell harness died on %s", what)
		case <-time.After(300 * time.Millisecond):
		}
	}

	// interrupt (= the steer cut too: steer interrupts then resends)
	w1 := start(false)
	w1Done := waitDone(w1)
	register(w1.Process.Pid)
	time.Sleep(200 * time.Millisecond)
	if err := interruptAgent("tg", ""); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	select {
	case <-w1Done:
	case <-time.After(5 * time.Second):
		t.Fatal("turn worker survived the interrupt")
	}
	alive("interrupt")
	_ = os.RemoveAll(filepath.Join(reg, workerSessionKey("")))

	// escalation KILL
	w2 := start(false)
	w2Done := waitDone(w2)
	register(w2.Process.Pid)
	time.Sleep(200 * time.Millisecond)
	if err := signalAgent("tg", "", "KILL"); err != nil {
		t.Fatalf("kill: %v", err)
	}
	select {
	case <-w2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("turn worker survived the KILL")
	}
	alive("KILL")
	_ = os.RemoveAll(filepath.Join(reg, workerSessionKey("")))

	// no worker at all: the interrupt finds nothing rather than the shell
	if err := interruptAgent("tg", ""); err == nil {
		t.Fatal("interrupt with no turn worker must report none, not pick the shell harness")
	}
	alive("interrupt without a worker")

	// vice versa: the shell harness ending (Ctrl-C, exit) leaves a turn alone
	w3 := start(false)
	w3Done := waitDone(w3)
	register(w3.Process.Pid)
	_ = syscall.Kill(-shell.Process.Pid, syscall.SIGINT)
	select {
	case <-shellDone:
	case <-time.After(5 * time.Second):
		t.Fatal("shell harness ignored its own SIGINT")
	}
	select {
	case <-w3Done:
		t.Fatal("turn worker died with the shell harness")
	case <-time.After(300 * time.Millisecond):
	}
}

// The shell attach carries the group's current config.json (the shims'
// provider/model source before any turn) and no MCP grants when the gateway
// is off — names only, never a credential.
func TestShellAttachReqCarriesHarnessState(t *testing.T) {
	fcHarness(t)
	dir := filepath.Join(vol("tg"), ".cs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := []byte(`{"provider":"openai","model":"gpt-y"}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	req := fcShellAttachReq("tg", "koto-shell", 100, 30)
	if !req.GetHarnessState() || string(req.GetConfigJson()) != string(cfg) ||
		req.GetSession() != "koto-shell" || req.GetCols() != 100 || req.GetRows() != 30 {
		t.Fatalf("attach req %+v", req)
	}
	if !mcpGatewayEnabled() && len(req.GetMcpServers()) != 0 {
		t.Fatalf("grants without gateway: %q", req.GetMcpServers())
	}
}
