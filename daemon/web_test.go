package main

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// renderUnitNoWeb is the pre-web renderUnit call shape for the unit tests
// that do not care about koto web.
func renderUnitNoWeb(t *testing.T, me *user.User, stateDir, claude string) string {
	t.Helper()
	u, err := renderUnit(me, stateDir, claude, nil)
	if err != nil {
		t.Fatalf("renderUnit: %v", err)
	}
	return u
}

func TestParseDaemonArgsWeb(t *testing.T) {
	w, err := parseDaemonArgs([]string{"--web", "127.0.0.1:7414", "--web-allow-host", "host.ts.net",
		"--web-allow-host", "host.ts.net:8444", "--web-pair-url", "https://host.ts.net:8444/", "--web-shell"})
	if err != nil {
		t.Fatal(err)
	}
	if w.Addr != "127.0.0.1:7414" || len(w.AllowHosts) != 2 || !w.Shell || w.PairURL != "https://host.ts.net:8444/" {
		t.Fatalf("parsed %+v", w)
	}
	if w, err := parseDaemonArgs(nil); err != nil || w.enabled() {
		t.Fatalf("no flags: %+v %v", w, err)
	}
	bad := [][]string{
		{"--web", "localhost:7414"},   // not an IP literal
		{"--web", "127.0.0.1"},        // no port
		{"--web", "127.0.0.1:0"},      // port 0
		{"--web", "127.0.0.1:70000"},  // port range
		{"--web", "127.0.0.1:+80"},    // non-canonical port
		{"--web", "0.0.0.0:7414"},     // non-loopback without TLS
		{"--web", "192.168.1.5:7414"}, // same
		{"--web", "127.0.0.1:7414\nExecStartPre=/bin/sh"},
		{"--web", "127.0.0.1:7414", "--web-allow-host", "a b"},
		{"--web", "127.0.0.1:7414", "--web-allow-host", "h\rX=1"},
		{"--web", "127.0.0.1:7414", "--web-allow-host", "h$USER"},
		{"--web", "127.0.0.1:7414", "--web-pair-url", "ftp://h/"},
		{"--web", "127.0.0.1:7414", "--web-pair-url", "https://h/#x"},
		{"--web", "127.0.0.1:7414", "--web-pair-url", "https://u@h/"},
		{"--web", "127.0.0.1:7414", "--web-pair-url", "https://h/%s"},
		{"--web", "127.0.0.1:7414", "--web-pair-url", "https://h/\x00"},
		{"--web", "127.0.0.1:7414", "--web-tls-cert", "/etc/c.pem"}, // key missing
		{"--web", "127.0.0.1:7414", "--web-static", "rel/dir"},
		{"--web", "127.0.0.1:7414", "--web-bin", "/usr/bin/koto web"},
		{"--web-shell"}, // web flags without --web
		{"--web", "127.0.0.1:7414", "stray"},
	}
	for _, a := range bad {
		if _, err := parseDaemonArgs(a); err == nil {
			t.Errorf("accepted %q", a)
		}
	}
	// Non-loopback is fine with TLS.
	if _, err := parseDaemonArgs([]string{"--web", "0.0.0.0:7414", "--web-tls-cert", "/etc/koto/w.crt",
		"--web-tls-key", "/etc/koto/w.key"}); err != nil {
		t.Errorf("remote+tls refused: %v", err)
	}
}

func TestRenderUnitWebFlags(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip("no current user")
	}
	w := &webConfig{Addr: "127.0.0.1:7414", AllowHosts: []string{"host.ts.net"},
		PairURL: "https://host.ts.net:8444/", Shell: true}
	unit, err := renderUnit(me, "/var/lib/koto", "", w)
	if err != nil {
		t.Fatal(err)
	}
	want := "ExecStart=/usr/local/bin/koto daemon --web 127.0.0.1:7414 --web-allow-host host.ts.net " +
		"--web-pair-url https://host.ts.net:8444/ --web-shell\n"
	if !strings.Contains(unit, want) {
		t.Fatalf("unit lacks %q\n---\n%s", want, unit)
	}
	// Round trip: an upgrade reads the same flags back out of the unit.
	got := webFromUnit(unit)
	if got == nil || strings.Join(got.daemonArgs(), " ") != strings.Join(w.daemonArgs(), " ") {
		t.Fatalf("webFromUnit = %+v", got)
	}
	// Off: the historical ExecStart, byte for byte.
	plain, err := renderUnit(me, "/var/lib/koto", "", nil)
	if err != nil || !strings.Contains(plain, "ExecStart=/usr/local/bin/koto daemon\n") || webFromUnit(plain) != nil {
		t.Fatalf("plain unit: %v\n%s", err, plain)
	}
	// The hardening must still let koto-web bind and dial: AF_INET(6).
	if !strings.Contains(unit, "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6") || strings.Contains(unit, "SocketBindDeny") {
		t.Error("unit hardening would stop koto-web from binding")
	}

	bad := []*webConfig{
		{Addr: "127.0.0.1:7414\nExecStartPre=/bin/touch /x"},
		{Addr: "127.0.0.1:7414", AllowHosts: []string{"h\nUser=root"}},
		{Addr: "127.0.0.1:7414", PairURL: "https://h/\r\nX=y"},
		{Addr: "127.0.0.1:7414", Static: "/srv/web\x00"},
		{Addr: "127.0.0.1:7414", Bin: "/opt/a b"},
		{Addr: "127.0.0.1:7414", PairURL: "https://h/$HOME"},
		{Addr: "host:7414"},
		{Addr: "127.0.0.1:99999"},
		{Addr: "[::]:7414"},                                           // non-loopback, no TLS
		{Addr: "10.0.0.1:7414"},                                       // same
		{Addr: "127.0.0.1:7414", Static: "/home/op/web"},              // ProtectHome hides it
		{Addr: "127.0.0.1:7414", TLSCert: "/tmp/c", TLSKey: "/tmp/k"}, // PrivateTmp
		{PairURL: "https://h/"},                                       // web-* without --web
	}
	for _, b := range bad {
		if u, err := renderUnit(me, "/var/lib/koto", "", b); err == nil {
			t.Errorf("renderUnit accepted %+v\n%s", b, u)
		}
	}
}

// Operator steer: a fresh install leaves koto web OFF, with a commented
// example right above ExecStart that is itself a valid flag set.
func TestRenderUnitDefaultWebOffWithExample(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip("no current user")
	}
	unit, err := renderUnit(me, "/var/lib/koto", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	example := "#ExecStart=/usr/local/bin/koto daemon " + webUnitExampleArgs + "\nExecStart=/usr/local/bin/koto daemon\n"
	if !strings.Contains(unit, example) {
		t.Fatalf("default unit lacks the commented example directly above ExecStart\n---\n%s", unit)
	}
	for _, line := range strings.Split(unit, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "ExecStart=") && strings.Contains(l, "--web") {
			t.Fatalf("default unit has an active --web: %q", l)
		}
	}
	if webFromUnit(unit) != nil {
		t.Fatal("webFromUnit picked up the commented example")
	}
	w, err := parseDaemonArgs(strings.Fields(webUnitExampleArgs))
	if err != nil || !w.enabled() {
		t.Fatalf("example flags do not validate: %v", err)
	}
	if _, err := webUnitArgs(w); err != nil {
		t.Fatalf("example flags rejected for the unit: %v", err)
	}
}

func TestWebChildArgsNoSecrets(t *testing.T) {
	w := &webConfig{Addr: "0.0.0.0:7414", TLSCert: "/etc/koto/c", TLSKey: "/etc/koto/k", Shell: true,
		PairURL: "https://h/", AllowHosts: []string{"h"}}
	a := strings.Join(w.childArgs("/st"), " ")
	for _, want := range []string{"-addr 0.0.0.0:7414", "-allow-remote", "-tls-cert /etc/koto/c", "-tls-key /etc/koto/k",
		"-session-file /st/web/sessions.json", "-creds /st/creds", "-pair-url https://h/", "-shell", "-allow-host h"} {
		if !strings.Contains(a, want) {
			t.Errorf("child args %q lack %q", a, want)
		}
	}
	if strings.Contains(strings.ToLower(a), "token") {
		t.Errorf("token on argv: %q", a)
	}
	if loop := (&webConfig{Addr: "127.0.0.1:1"}).childArgs("/st"); strings.Contains(strings.Join(loop, " "), "-allow-remote") {
		t.Error("loopback got -allow-remote")
	}
}

func TestWebEndpoint(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"127.0.0.1", "9443"}: "127.0.0.1:9443", {"0.0.0.0", "1"}: "127.0.0.1:1",
		{"::", "1"}: "[::1]:1", {"100.64.0.2", "8443"}: "100.64.0.2:8443",
	} {
		if got := webEndpoint(in[0], in[1]); got != want {
			t.Errorf("webEndpoint(%v) = %s, want %s", in, got, want)
		}
	}
}

func TestWebFilterRedacts(t *testing.T) {
	var logged []string
	var got []webPayload
	take := false
	f := &webFilter{log: func(s string) { logged = append(logged, s) },
		deliver: func(k string, rows []string) bool {
			if take {
				got = append(got, webPayload{k, rows})
			}
			return take
		}}
	feed := "2026/12/15 koto-web listening\n" +
		"koto-web login code (single use, expires in 10m0s): SECRETCODE1\n" +
		"koto-web pairing QR begin (single use, expires in 10m0s)\n" +
		"\x1b[30;107m █▀▄ SECRETQR1\x1b[0m\n" +
		"koto-web pairing QR end\n"
	f.run(strings.NewReader(feed))
	take = true
	f.run(strings.NewReader(strings.ReplaceAll(strings.ReplaceAll(feed, "SECRETCODE1", "SECRETCODE2"), "SECRETQR1", "SECRETQR2")))
	all := strings.Join(logged, "\n")
	for _, s := range []string{"SECRET", "█", "▀"} {
		if strings.Contains(all, s) {
			t.Fatalf("log leaked %q:\n%s", s, all)
		}
	}
	if !strings.Contains(all, "koto-web listening") || !strings.Contains(all, "<redacted>") {
		t.Fatalf("log lost the ordinary lines or the redaction notes:\n%s", all)
	}
	if len(got) != 2 || got[0].kind != "code" || got[0].rows[0] != "SECRETCODE2" || got[1].kind != "qr" ||
		len(got[1].rows) != 1 || !strings.Contains(got[1].rows[0], "SECRETQR2") {
		t.Fatalf("delivered %+v", got)
	}
	// A begin marker without an end: the block is dropped, then resync.
	logged = nil
	var b strings.Builder
	b.WriteString("koto-web pairing QR begin\n")
	for i := 0; i < webQRMaxLines+5; i++ {
		b.WriteString("SECRETROW\n")
	}
	(&webFilter{log: func(s string) { logged = append(logged, s) }}).run(strings.NewReader(b.String()))
	// The capped block (webQRMaxLines rows) never reaches the log; only the
	// rows past the cap can (a real QR is under 100 rows, so in practice none).
	n := strings.Count(strings.Join(logged, "\n"), "SECRETROW")
	if n > 5 {
		t.Fatalf("%d rows of an unterminated QR block reached the log", n)
	}
	// Overlong line: cut, not split into a second record that could carry a
	// marker-less tail.
	logged = nil
	(&webFilter{log: func(s string) { logged = append(logged, s) }}).run(strings.NewReader(strings.Repeat("x", 200<<10) + "\nnext\n"))
	if len(logged) != 2 || logged[1] != "next" {
		t.Fatalf("overlong line handling: %d records", len(logged))
	}
}

// fakeWebBin writes a stand-in koto-web: prints a code + QR at start and on
// every SIGHUP, like the real one, and records its environment.
func fakeWebBin(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-koto-web")
	script := `#!/bin/sh
env > "$HOME/env.txt"
echo "$@" > "$HOME/argv.txt"
n=0
emit() {
  n=$((n+1))
  echo "koto-web login code (single use, expires in 10m0s): FAKECODE$n"
  echo "koto-web pairing QR begin (single use, expires in 10m0s)"
  echo "ROW-A-$n"
  echo "ROW-B-$n"
  echo "koto-web pairing QR end"
}
trap emit HUP
trap 'echo "koto-web sessions logged out: 3"' USR1
trap 'exit 0' TERM
emit
echo "koto-web listening on http://$2"
while :; do sleep 0.05; done
`
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWebSupervisorLifecycle(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	st := t.TempDir()
	if err := pkiInit(filepath.Join(st, "creds"), nil); err != nil {
		t.Fatal(err)
	}
	cfg := &webConfig{Addr: "127.0.0.1:7999", PairURL: "https://h.example/", Bin: fakeWebBin(t, st)}
	s := newWebSupervisor(cfg, st, "127.0.0.1:1", "")
	s.backoffMin, s.backoffMax, s.killAfter = 50*time.Millisecond, 100*time.Millisecond, time.Second
	if err := s.servePair(); err != nil {
		t.Fatal(err)
	}
	s.start()
	defer s.stop()
	pid1 := waitPid(t, s, 0)

	// Identity: minted, handed over in env, never argv; sessions dir 0700.
	if fi, err := os.Stat(filepath.Join(st, "web")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("web dir: %v %v", fi.Mode(), err)
	}
	tok, _ := os.ReadFile(filepath.Join(st, "creds", "token-web"))
	waitFile(t, filepath.Join(st, "web", "env.txt"))
	env, _ := os.ReadFile(filepath.Join(st, "web", "env.txt"))
	argv, _ := os.ReadFile(filepath.Join(st, "web", "argv.txt"))
	if len(tok) == 0 || !strings.Contains(string(env), "KOTO_TOKEN="+string(tok)) || strings.Contains(string(argv), string(tok)) {
		t.Fatalf("token handoff: env has it=%v argv has it=%v", strings.Contains(string(env), string(tok)), strings.Contains(string(argv), string(tok)))
	}
	if webCredsProblem(filepath.Join(st, "creds")) != "" {
		t.Fatalf("minted identity not usable: %s", webCredsProblem(filepath.Join(st, "creds")))
	}

	// Pair over the socket: QR rows to the caller.
	rows, err := webPairRequest(webPairSockPath(st), "qr", 5*time.Second)
	if err != nil || len(rows) != 2 || !strings.HasPrefix(rows[0], "ROW-A-") {
		t.Fatalf("pair qr: %v %q", err, rows)
	}
	code, err := webPairRequest(webPairSockPath(st), "code", 5*time.Second)
	if err != nil || len(code) != 1 || !strings.HasPrefix(code[0], "FAKECODE") {
		t.Fatalf("pair code: %v %q", err, code)
	}
	if n, err := webPairRequest(webPairSockPath(st), "logout", 5*time.Second); err != nil || len(n) != 1 || n[0] != "3" {
		t.Fatalf("logout-all: %v %q", err, n)
	}
	if fi, err := os.Stat(webPairSockPath(st)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("pair socket mode: %v %v", fi, err)
	}

	// Killed: restarted, same identity reused.
	_ = syscall.Kill(pid1, syscall.SIGKILL)
	pid2 := waitPid(t, s, pid1)
	if pid2 == pid1 {
		t.Fatal("not restarted")
	}
	tok2, _ := os.ReadFile(filepath.Join(st, "creds", "token-web"))
	if string(tok2) != string(tok) {
		t.Error("restart re-minted a still-valid identity")
	}

	// Stop: child gone, socket gone.
	s.stop()
	if err := syscall.Kill(pid2, 0); err == nil {
		time.Sleep(200 * time.Millisecond)
		if err := syscall.Kill(pid2, 0); err == nil {
			t.Fatal("child survives stop")
		}
	}
	if _, err := os.Stat(webPairSockPath(st)); err == nil {
		time.Sleep(100 * time.Millisecond)
		if _, err := os.Stat(webPairSockPath(st)); err == nil {
			t.Error("pair socket left behind")
		}
	}
	// No code or QR in the daemon log ring.
	logSubsLock.Lock()
	defer logSubsLock.Unlock()
	for _, ev := range logRing {
		if strings.Contains(ev.Msg, "FAKECODE") || strings.Contains(ev.Msg, "ROW-") {
			t.Fatalf("daemon log leaked: %q", ev.Msg)
		}
	}
}

func TestWebEnsureCredsRemint(t *testing.T) {
	cd := filepath.Join(t.TempDir(), "creds")
	if err := pkiInit(cd, nil); err != nil {
		t.Fatal(err)
	}
	t1, err := webEnsureCreds(cd)
	if err != nil {
		t.Fatal(err)
	}
	if t2, _ := webEnsureCreds(cd); t2 != t1 {
		t.Fatal("valid identity re-minted")
	}
	old := webAllowLines(cd)
	// Token no longer matches tokens.json: re-mint, and the old cert's
	// clients.allow line goes.
	if err := os.WriteFile(filepath.Join(cd, "token-web"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	t3, err := webEnsureCreds(cd)
	if err != nil || t3 == t1 || t3 == "tampered" {
		t.Fatalf("re-mint: %v", err)
	}
	now := webAllowLines(cd)
	if len(now) != 1 {
		t.Fatalf("clients.allow web lines = %d, want 1", len(now))
	}
	for fp := range old {
		if now[fp] {
			t.Error("replaced cert still allowed")
		}
	}
}

func waitPid(t *testing.T, s *webSupervisor, not int) int {
	t.Helper()
	for i := 0; i < 200; i++ {
		if p := s.pid(); p != 0 && p != not {
			return p
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("koto-web (fake) did not start")
	return 0
}

func waitFile(t *testing.T, p string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", p)
}
