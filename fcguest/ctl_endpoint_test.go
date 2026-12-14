package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"koto-protocol/pb"

	"golang.org/x/sys/unix"
)

// ctlEndpointTestEnv points the endpoint dir, ctl.out and the host dial at a
// temp dir and a socketpair; frames written by a forwarder arrive on the
// returned channel, each answered ok.
func ctlEndpointTestEnv(t *testing.T) (dir, out string, got chan *pb.CtlRequest) {
	t.Helper()
	base := t.TempDir()
	dir, out = filepath.Join(base, "ctl.d"), filepath.Join(base, "ctl.out")
	oDir, oOut, oDial, oEPs := ctlEndpointDirPath, ctlOutPath, ctlDial, ctlEPs
	ctlEndpointDirPath, ctlOutPath, ctlEPs = dir, out, map[string]string{}
	got = make(chan *pb.CtlRequest, 16)
	ctlDial = func() *vconn {
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Error(err)
			return nil
		}
		host := os.NewFile(uintptr(fds[1]), "host")
		go func() {
			defer host.Close()
			r := bufio.NewReader(host)
			for {
				req := &pb.CtlRequest{}
				if err := readFrame(r, frameMaxHost, req); err != nil {
					return
				}
				got <- req
				if err := writeFrame(host, &pb.CtlResponse{Ok: true}); err != nil {
					return
				}
			}
		}()
		return &vconn{os.NewFile(uintptr(fds[0]), "guest")}
	}
	t.Cleanup(func() { ctlEndpointDirPath, ctlOutPath, ctlDial, ctlEPs = oDir, oOut, oDial, oEPs })
	return dir, out, got
}

func ctlEPWrite(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func ctlEPRecv(t *testing.T, got chan *pb.CtlRequest) *pb.CtlRequest {
	t.Helper()
	select {
	case r := <-got:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no frame forwarded")
		return nil
	}
}

// Each session gets its own FIFO under ctl.d; a line written there reaches
// the host stamped with that session, even when the JSON names another
// (the daemon refuses that, ctl_endpoint.go), and the default session's
// endpoint is "default". Repeat calls reuse the forwarder.
func TestCtlEndpointStampsSession(t *testing.T) {
	dir, out, got := ctlEndpointTestEnv(t)
	pDef := ensureCtlEndpoint("")
	pChat := ensureCtlEndpoint("chat2")
	if pDef != filepath.Join(dir, "default") || pChat != filepath.Join(dir, "chat2") {
		t.Fatalf("paths %q %q", pDef, pChat)
	}
	if again := ensureCtlEndpoint("chat2"); again != pChat || len(ctlEPs) != 2 {
		t.Fatalf("second ensure: %q, %d endpoints", again, len(ctlEPs))
	}
	for _, p := range []string{pDef, pChat} {
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			t.Fatalf("%s not a FIFO: %v", p, err)
		}
	}
	ctlEPWrite(t, pChat, `{"cmd":"goal_set","text":"t","criteria":"c"}`)
	if r := ctlEPRecv(t, got); r.GetEndpointSession() != "chat2" || r.GetGoalSet().GetSession() != "" {
		t.Fatalf("chat2 frame: endpoint %q session %q", r.GetEndpointSession(), r.GetGoalSet().GetSession())
	}
	ctlEPWrite(t, pDef, `{"cmd":"goal_set","text":"t","criteria":"c","session":"chat2"}`)
	if r := ctlEPRecv(t, got); r.GetEndpointSession() != "default" || r.GetGoalSet().GetSession() != "chat2" {
		t.Fatalf("default frame: endpoint %q session %q", r.GetEndpointSession(), r.GetGoalSet().GetSession())
	}
	// Replies land in the shared ctl.out.
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(out)
		if strings.Count(string(b), `"ok":true`) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ctl.out: %q", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Names outside the daemon's session charset get no endpoint (the turn then
// has no KOTO_CTL and its tools use the shared ctl); so does a session past
// the cap. A non-FIFO left at an endpoint path is replaced.
func TestCtlEndpointRefusals(t *testing.T) {
	dir, _, _ := ctlEndpointTestEnv(t)
	for _, s := range []string{"../x", "a/b", ".hidden", strings.Repeat("a", 33), "-x"} {
		if p := ensureCtlEndpoint(s); p != "" {
			t.Errorf("%q got endpoint %q", s, p)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "chat9")); err != nil {
		t.Fatal(err)
	}
	p := ensureCtlEndpoint("chat9")
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("symlink not replaced by a FIFO: %v %v", fi, err)
	}
	ctlEPMu.Lock()
	for i := len(ctlEPs); i < ctlEndpointMax; i++ {
		ctlEPs["fill"+string(rune('a'+i%26))+strings.Repeat("x", i/26)] = "x"
	}
	ctlEPMu.Unlock()
	if p := ensureCtlEndpoint("late"); p != "" {
		t.Fatalf("endpoint past the cap: %q", p)
	}
}
