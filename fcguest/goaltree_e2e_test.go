package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestGoalTreeE2EGuest is the GUEST half of scripts/e2e-goal-tree.sh (the
// daemon half is daemon TestGoalTreeE2E). It runs fcguest's real ctl
// forwarders: the per-session endpoints ensureCtlEndpoint creates for a turn
// (ctl.d/default, ctl.d/lab) and the legacy shared ctl, with ctlDial pointed
// at the isolated daemon's ctl.sock instead of the vsock port. The "agent"
// is sh writing the raw lines prompts/global.md documents, to $KOTO_CTL (as
// the turn env exports it) or to the shared ctl.
//
// Skipped unless KOTO_GOALTREE_E2E=1.
func TestGoalTreeE2EGuest(t *testing.T) {
	if os.Getenv("KOTO_GOALTREE_E2E") != "1" {
		t.Skip("KOTO_GOALTREE_E2E=1 not set (scripts/e2e-goal-tree.sh)")
	}
	dir := os.Getenv("KOTO_GOALTREE_DIR")
	if dir == "" {
		t.Fatal("KOTO_GOALTREE_DIR not set")
	}
	logf := func(f string, a ...any) { t.Logf("E2E guest "+f, a...) }
	dl := time.Now().Add(2 * time.Minute)
	for {
		if _, err := os.Stat(filepath.Join(dir, "daemon.ready")); err == nil {
			break
		}
		if time.Now().After(dl) {
			t.Fatal("daemon never became ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
	cs := filepath.Join(dir, "ws", ".cs")
	if err := os.MkdirAll(cs, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "ctl.sock")
	ctlDial = func() *vconn {
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Errorf("dial %s: %v", sock, err)
			return nil
		}
		f, err := c.(*net.UnixConn).File()
		c.Close()
		if err != nil {
			t.Errorf("conn file: %v", err)
			return nil
		}
		return &vconn{f}
	}
	ctlEndpointDirPath = filepath.Join(cs, "ctl.d")
	ctlOutPath = filepath.Join(cs, "ctl.out")
	ctlEPs = map[string]string{}

	// The legacy shared ctl, as ctlForward runs it.
	legacy := filepath.Join(cs, "ctl")
	if err := unix.Mkfifo(legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(legacy, unix.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	go ctlPump(os.NewFile(uintptr(fd), "ctl-fifo"), "")

	// The endpoints a turn of each session gets (turn.go: ensureCtlEndpoint
	// with KOTO_SESSION's value, exported as KOTO_CTL).
	epDefault, epLab := ensureCtlEndpoint("default"), ensureCtlEndpoint("lab")
	if epDefault == "" || epLab == "" {
		t.Fatalf("endpoints: default=%q lab=%q", epDefault, epLab)
	}
	logf("endpoints: %s %s, legacy %s", epDefault, epLab, legacy)

	type write struct {
		what, ctl, sess, line string
		wantErr               string // "" = must be ok
	}
	gs := func(name, extra string) string {
		return `{"cmd":"goal_set","name":"` + name + `","text":"e2e goal ` + name +
			`","criteria":"1. e2e","plan":false,"max_iterations":3` + extra + `}`
	}
	writes := []write{
		{"default endpoint, no session field", epDefault, "default", gs("epdef", ""), ""},
		{"lab endpoint, no session field", epLab, "lab", gs("eplab", ""), ""},
		{"legacy ctl, no session field", legacy, "", gs("lgdef", ""), ""},
		{"legacy ctl, session lab in JSON", legacy, "", gs("lglab", `,"session":"lab"`), ""},
		{"lab endpoint, JSON session disagrees", epLab, "lab", gs("mism", `,"session":"default"`), "does not match"},
	}
	for i, w := range writes {
		env := append(os.Environ(), "KOTO_CTL="+w.ctl, "LINE="+w.line)
		if w.sess != "" {
			env = append(env, "KOTO_SESSION="+w.sess)
		}
		cmd := exec.Command("sh", "-c", `printf '%s\n' "$LINE" > "$KOTO_CTL"`)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", w.what, err, out)
		}
		// One at a time, so ctl.out line i answers write i.
		var resp string
		dl := time.Now().Add(20 * time.Second)
		for {
			b, _ := os.ReadFile(ctlOutPath)
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(b) > 0 && len(lines) > i {
				resp = lines[i]
				break
			}
			if time.Now().After(dl) {
				t.Fatalf("%s: no ctl.out reply", w.what)
			}
			time.Sleep(50 * time.Millisecond)
		}
		logf("%s -> %s\n    line:  %s\n    reply: %s", w.what, filepath.Base(w.ctl), w.line, resp)
		ok := strings.Contains(resp, `"ok":true`)
		if w.wantErr == "" && !ok {
			t.Errorf("FAIL %s: want ok, got %s", w.what, resp)
		}
		if w.wantErr != "" && (ok || !strings.Contains(resp, w.wantErr)) {
			t.Errorf("FAIL %s: want refusal containing %q, got %s", w.what, w.wantErr, resp)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "guest.done"), []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
