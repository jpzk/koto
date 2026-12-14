package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"koto-protocol/pb"
)

// TestGoalTreeE2E is the DAEMON half of scripts/e2e-goal-tree.sh. It runs an
// ISOLATED daemon (fresh HERE/ROOT/creds under t.TempDir, production mTLS
// gRPC stack on 127.0.0.1:<ephemeral>; never :8443 or /var/lib/koto) and
// talks to two other processes through files in $KOTO_GOALTREE_DIR:
//
//   - the GUEST half (fcguest TestGoalTreeE2EGuest, in a container): fcguest's
//     real ctl forwarders (per-session ctl.d/<session> endpoints and the
//     legacy shared ctl) dial ctl.sock here, which is served by the daemon's
//     real guest ctl handler fcCtlConn, exactly what the vsock ctl port runs;
//   - the real koto-tui binary in a detached tmux, started by the script with
//     daemon.env, which renders the tree the script captures and asserts on.
//
// Only the agent is faked: turns go to a stub (setTurnFn) that holds every
// goal's worker turn, then its judge turn, until the script has captured the
// tree, then lets the real goal driver finish each run (done note + met
// verdict). The driver's finished handoff then goes through the real queue,
// and the stub records which session it lands in.
//
// Skipped unless KOTO_GOALTREE_E2E=1.
func TestGoalTreeE2E(t *testing.T) {
	if os.Getenv("KOTO_GOALTREE_E2E") != "1" {
		t.Skip("KOTO_GOALTREE_E2E=1 not set (scripts/e2e-goal-tree.sh)")
	}
	dir := os.Getenv("KOTO_GOALTREE_DIR")
	if dir == "" {
		t.Fatal("KOTO_GOALTREE_DIR not set")
	}
	const g = "peer"
	// goal name -> the origin session it must nest under and hand off to
	// ("" = the default session). Set by the guest half.
	want := map[string]string{"epdef": "", "eplab": "lab", "lgdef": "", "lglab": "lab"}
	logf := func(f string, a ...any) { t.Logf("E2E "+f, a...) }
	var soft []string
	fail := func(f string, a ...any) {
		s := fmt.Sprintf(f, a...)
		logf("FAIL: %s", s)
		soft = append(soft, s)
	}

	// ---- isolated daemon state -------------------------------------------
	inboxRig(t)
	registerSession(g, "lab") // the named chat session the operator opened
	logf("sessions of %s: %v", g, listSessions(g))

	// ---- the agent stub ---------------------------------------------------
	workRel, judgeRel := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	inWork, inJudge := map[string]bool{}, map[string]bool{}
	handoffs := map[string][]string{} // goal name -> sessions its handoff landed in
	goalOf := func(sess string) (id, name string, judge bool) {
		goalLock.Lock()
		defer goalLock.Unlock()
		for i := range goals {
			it := goals[i]
			if it.Group != g {
				continue
			}
			slug := goalSessionSlug(it)
			if sess == goalWorkSessionFor(slug) {
				return it.ID, it.Name, false
			}
			if sess == goalJudgeSessionFor(slug) {
				return it.ID, it.Name, true
			}
		}
		return "", "", false
	}
	wait := func(ch chan struct{}) error {
		select {
		case <-ch:
			return nil
		case <-time.After(4 * time.Minute):
			return fmt.Errorf("e2e: never released")
		}
	}
	prevTurn := setTurnFn(func(gg, sess, msg string) error {
		if gg != g {
			return nil
		}
		if id, name, judge := goalOf(sess); id != "" {
			mu.Lock()
			if judge {
				inJudge[name] = true
			} else {
				inWork[name] = true
			}
			mu.Unlock()
			if judge {
				if err := wait(judgeRel); err != nil {
					return err
				}
				return recordGoalVerdict(g, id, true, "")
			}
			if err := wait(workRel); err != nil {
				return err
			}
			return recordGoalDone(g, id, "e2e: worker says done")
		}
		if strings.HasPrefix(sess, "goal-") {
			return nil
		}
		// A turn into a chat session: the finished-goal handoff.
		for name := range want {
			if strings.Contains(msg, fmt.Sprintf("run %q", name)) {
				mu.Lock()
				handoffs[name] = append(handoffs[name], sess)
				mu.Unlock()
				logf("handoff turn for goal %s landed in session %q: %s", name, sess, firstLineE2E(msg))
				return nil
			}
		}
		logf("other turn into %q: %s", sess, firstLineE2E(msg))
		return nil
	})
	t.Cleanup(func() { setTurnFn(prevTurn) })

	// ---- production gRPC stack, mTLS, ephemeral port ------------------------
	creds := filepath.Join(HERE, "creds")
	if err := pkiInit(creds, []string{"DNS:koto-daemon"}); err != nil {
		t.Fatal(err)
	}
	opTok, err := pkiClient(creds, "e2e-tui", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := serverTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)),
		grpc.ChainUnaryInterceptor(authUnary), grpc.ChainStreamInterceptor(authStream))
	pb.RegisterKotoServer(srv, &kotoServer{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	// daemonMain's state broadcaster: WatchState sends one snapshot, then
	// every change rides this loop's 1s tick (it never returns; the test
	// process exits after the test).
	go stateWatchLoop()
	// Sanity: the creds the TUI gets do work (a failed handshake would only
	// show up as an empty tree otherwise).
	if err := goalTreeDialCheck(l.Addr().String(), creds); err != nil {
		t.Fatal(err)
	}

	// ---- guest ctl socket: the daemon's real guest ctl handler ---------------
	sock := filepath.Join(dir, "ctl.sock")
	_ = os.Remove(sock)
	cl, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })
	go func() {
		for {
			c, err := cl.Accept()
			if err != nil {
				return
			}
			go fcCtlConn(g, c)
		}
	}()

	env := fmt.Sprintf("export KOTO_ENDPOINT='%s'\nexport KOTO_SERVER_NAME='koto-daemon'\n"+
		"export KOTO_CA='%s'\nexport KOTO_CERT='%s'\nexport KOTO_KEY='%s'\nexport KOTO_TOKEN='%s'\n",
		l.Addr(), filepath.Join(creds, "ca.crt"), filepath.Join(creds, "client-e2e-tui.crt"),
		filepath.Join(creds, "client-e2e-tui.key"), opTok)
	if err := os.WriteFile(filepath.Join(dir, "daemon.env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	mark := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mark("daemon.ready")
	logf("daemon: HERE=%s listen=%s ctl=%s (isolated, mTLS)", HERE, l.Addr(), sock)

	poll := func(what string, d time.Duration, ok func() bool) bool {
		dl := time.Now().Add(d)
		for time.Now().Before(dl) {
			if ok() {
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		fail("timed out after %s waiting for: %s", d, what)
		return false
	}
	awaitFile := func(name string) bool {
		return poll("file "+name, 3*time.Minute, func() bool {
			_, err := os.Stat(filepath.Join(dir, name))
			return err == nil
		})
	}

	// ---- stage 1: guest sets the goals; worker turns held -------------------
	if !awaitFile("guest.done") {
		t.Fatalf("guest half never finished: %v", soft)
	}
	allIn := func(m map[string]bool) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			for n := range want {
				if !m[n] {
					return false
				}
			}
			return true
		}
	}
	poll("every goal's worker turn in flight", 30*time.Second, allIn(inWork))
	goalLock.Lock()
	var names []string
	for _, it := range goals {
		if it.Group != g {
			continue
		}
		names = append(names, it.Name)
		w, expected := want[it.Name]
		logf("goal %s name=%s status=%s origin=%q (want %q)", it.ID, it.Name, it.Status, it.OriginSession, w)
		if !expected {
			fail("unexpected goal %q (origin %q) was created", it.Name, it.OriginSession)
		}
	}
	goalLock.Unlock()
	sort.Strings(names)
	logf("goals of %s: %v", g, names)
	logf("session origins served to clients: %v", goalSessionOrigins(g))
	mark("stage1.ready")
	awaitFile("stage1.captured")

	// ---- stage 2: workers done, judge turns held ----------------------------
	close(workRel)
	poll("every goal's judge turn in flight", 30*time.Second, allIn(inJudge))
	logf("session origins served to clients: %v", goalSessionOrigins(g))
	mark("stage2.ready")
	awaitFile("stage2.captured")

	// ---- stage 3: verdicts; the handoff lands in the origin session ----------
	close(judgeRel)
	poll("a handoff turn for every goal", 30*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for n := range want {
			if len(handoffs[n]) == 0 {
				return false
			}
		}
		return true
	})
	var hl strings.Builder
	mu.Lock()
	for _, n := range []string{"epdef", "eplab", "lgdef", "lglab"} {
		got := handoffs[n]
		fmt.Fprintf(&hl, "%s want=%q got=%q\n", n, want[n], got)
		if len(got) != 1 || got[0] != want[n] {
			fail("goal %s: handoff landed in %q, want exactly [%q]", n, got, want[n])
		}
	}
	mu.Unlock()
	_ = os.WriteFile(filepath.Join(dir, "handoffs.txt"), []byte(hl.String()), 0o644)
	logf("handoffs:\n%s", hl.String())
	if len(soft) > 0 {
		mark("daemon.fail")
		t.Fatalf("%d failure(s): %s", len(soft), strings.Join(soft, "; "))
	}
	mark("daemon.pass")
	logf("PASS")
}

func firstLineE2E(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

func goalTreeDialCheck(addr, creds string) error {
	cert, err := tls.LoadX509KeyPair(filepath.Join(creds, "client-e2e-tui.crt"), filepath.Join(creds, "client-e2e-tui.key"))
	if err != nil {
		return err
	}
	caPEM, err := os.ReadFile(filepath.Join(creds, "ca.crt"))
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	c, err := tls.Dial("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool,
		ServerName: "koto-daemon", MinVersion: tls.VersionTLS13, NextProtos: []string{"h2"}})
	if err != nil {
		return err
	}
	return c.Close()
}
