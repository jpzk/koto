package main

// client_telemetry_e2e_test.go: client telemetry over its whole way (#288):
//
//	the app (clients/mygo/e2e/telemetry, a process) -> koto-web (a process)
//	-> this daemon's gRPC stack, mTLS -> its OTel exporters -> a real OTLP receiver
//
// The app logs in, sends a prompt in two sessions, switches back, opens a file
// that is not there and crashes; its next start tells of the crash. Every text
// and name it meets carries a mark that must be nowhere in what is exported.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"koto/otlprecv"

	"koto-protocol/pb"
)

func TestClientTelemetryE2E(t *testing.T) {
	const (
		prompt = "sekritprompt with token sk-ant-api03-sekritkey for 10.98.76.54"
		answer = "sekritanswer"
		file   = "sekritfile.md"
		sess   = "sekritsession"
	)
	fcHarness(t)
	quietLogAlerts(t)
	goalTestSetup(t)
	registerSession("tg", sess)

	// ---- the two programs ----
	bin := t.TempDir()
	build := func(name, dir, pkg string) string {
		out := filepath.Join(bin, name)
		c := exec.Command("go", "build", "-o", out, pkg)
		c.Dir, c.Env = dir, append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
		if msg, err := c.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, msg)
		}
		return out
	}
	web := build("koto-web", "../clients/mygo/bridge", ".")
	app := build("app", "../clients/mygo", "./e2e/telemetry")

	// ---- the daemon ----
	prev := setTurnFn(func(g, sess, msg string) error {
		hold, ok := acquireSlot(g, sess, nil)
		if !ok {
			return fmt.Errorf("no slot")
		}
		defer releaseSlot(hold)
		ensureSlotTail(g, hold.slot)
		ensureTail(g)
		writeTurnHeader(slotLogPath(g, hold.slot), sess, msg)
		fcExpectTurn(g, hold.slot, sess)
		host, guest := net.Pipe()
		done := make(chan struct{})
		go func() { defer close(done); fcTurnSink(g, host) }()
		for _, f := range []*pb.TurnFrame{
			{Kind: &pb.TurnFrame_Open{Open: &pb.TurnOpen{Slot: int32(hold.slot)}}},
			{Kind: &pb.TurnFrame_Text{Text: []byte(answer + "\n")}},
			{Kind: &pb.TurnFrame_TurnEnd{TurnEnd: true}},
		} {
			if err := fcWriteFrame(guest, f); err != nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		guest.Close()
		<-done
		return nil
	})
	t.Cleanup(func() { setTurnFn(prev) })
	recv, flush := clientOtel(t)
	creds := filepath.Join(HERE, "creds")
	if err := os.MkdirAll(creds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := pkiInit(creds, []string{"DNS:koto-daemon"}); err != nil {
		t.Fatal(err)
	}
	tok, err := pkiClient(creds, "web", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := serverTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)), grpc.ChainUnaryInterceptor(authUnary), grpc.ChainStreamInterceptor(authStream))
	pb.RegisterKotoServer(srv, &kotoServer{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(srv.Stop)

	// ---- koto-web ----
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	w := exec.Command(web, "-addr", addr, "-static", t.TempDir())
	w.Env = append(os.Environ(), "KOTO_ENDPOINT="+l.Addr().String(), "KOTO_SERVER_NAME=koto-daemon", "KOTO_TOKEN="+tok,
		"KOTO_CA="+filepath.Join(creds, "ca.crt"), "KOTO_CERT="+filepath.Join(creds, "client-web.crt"), "KOTO_KEY="+filepath.Join(creds, "client-web.key"))
	var webLog lockedText
	w.Stderr = &webLog
	stdout, err := w.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Process.Kill(); _ = w.Wait() })
	codes := make(chan string, 1)
	go func() {
		re := regexp.MustCompile(`login code .*: (\S.*)$`)
		for sc := bufio.NewScanner(stdout); sc.Scan(); {
			if m := re.FindStringSubmatch(sc.Text()); m != nil {
				codes <- m[1]
			}
		}
	}()
	var code string
	select {
	case code = <-codes:
	case <-time.After(30 * time.Second):
		t.Fatalf("koto-web printed no code: %s", &webLog)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(end) {
			t.Fatalf("koto-web does not listen: %s", &webLog)
		}
	}

	// ---- the app, twice ----
	store := t.TempDir()
	run := func(mode string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		c := exec.CommandContext(ctx, app, mode, "http://"+addr, store)
		c.Env = append(os.Environ(), "CODE="+code, "PROMPT="+prompt, "ANSWER="+answer, "FILE="+file)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := run("use"); err == nil || !strings.Contains(out, "used\n") || !strings.Contains(out, "panic: assignment to entry in nil map") {
		t.Fatalf("the app should have been used and then crash: %v\n%s\nkoto-web: %s", err, out, &webLog)
	}
	if out, err := run("again"); err != nil {
		t.Fatalf("the next start: %v\n%s", err, out)
	}
	flush()

	// ---- what the receiver has ----
	var points []otlprecv.Point
	frames, switches := uint64(0), uint64(0)
	for _, p := range recv.Points() {
		if !strings.HasPrefix(p.Metric, "koto.client.") {
			continue
		}
		points = append(points, p)
		switch {
		case p.Metric == "koto.client.frame.duration":
			frames += p.Count
			if len(p.Buckets) != 10 || p.Attrs["client"] != "app" || p.Attrs["layout"] != "desktop" {
				t.Errorf("frames = %+v", p)
			}
		case p.Metric == "koto.client.session.duration" && p.Attrs["what"] == "switch":
			switches += p.Count
		case p.Metric == "koto.client.refused":
			t.Errorf("a batch was refused: %+v", p)
		}
	}
	if frames < 5 || switches != 1 {
		t.Errorf("%d frames, %d switches", frames, switches)
	}
	var logs []otlprecv.Log
	failed, crashed := false, false
	for _, l := range recv.Logs() {
		if l.Attrs["subsystem"] != "client" { // the body is withheld by default
			continue
		}
		logs = append(logs, l)
		switch l.Attrs["event"] {
		case "file_failed":
			failed = true
		case "panic_map":
			crashed = strings.HasPrefix(l.Attrs["exception.stacktrace"], "main.main.func") && strings.Contains(l.Attrs["exception.stacktrace"], " main.go:")
		}
	}
	if !failed || !crashed {
		t.Errorf("file error %v, crash with its stack %v, in %+v", failed, crashed, logs)
	}

	// ---- and what it has not ----
	login, err := os.ReadFile(filepath.Join(store, "login"))
	if err != nil {
		t.Fatal(err)
	}
	var half struct{ Cookie, Secret string }
	if err := json.Unmarshal(login, &half); err != nil || half.Cookie == "" || half.Secret == "" {
		t.Fatalf("no login to look for: %v", err)
	}
	exported, err := json.Marshal([]any{points, logs})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string // koto-web's own log has the events too
	for _, s := range strings.Split(webLog.String(), "\n") {
		if strings.Contains(s, "koto-web: client ") {
			lines = append(lines, s)
		}
	}
	if len(lines) < 2 {
		t.Errorf("koto-web logged %q", lines)
	}
	for where, text := range map[string]string{"the export": string(exported), "koto-web's log": strings.Join(lines, "\n")} {
		for what, mark := range map[string]string{"a marked text": "sekrit", "an address": "10.98.76.54", "koto-web's address": addr,
			"a loopback address": "127.0.0.1", "a key": "sk-ant", "the group": `"tg"`, "the code": code, "the cookie": half.Cookie, "the secret": half.Secret,
			"the daemon's token": tok, "a path": store} {
			if strings.Contains(text, mark) {
				t.Errorf("%s has %s", where, what)
			}
		}
	}
}

// lockedText is what a process writes.
type lockedText struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedText) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
