package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"koto-protocol/pb"
)

// An ask rides its own round trip (the shared forwarder is not held), every
// live turn clock is paused until the answer, and the answer line lands in
// ctl.out in the flat shape cs-ask parses.
func TestCtlAskPausesClocksAndAppendsAnswer(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	prevRT, prevOut := ctlAskRoundTrip, ctlAskOut
	t.Cleanup(func() { ctlAskRoundTrip, ctlAskOut = prevRT, prevOut })
	ctlAskRoundTrip = func(req *pb.CtlRequest) (*pb.CtlResponse, error) {
		if req.GetAsk().GetQuestion() != "which db?" {
			t.Errorf("req = %v", req)
		}
		close(entered)
		<-release
		return &pb.CtlResponse{Ok: true, Result: &pb.CtlResponse_Ask{Ask: &pb.AskResp{AskId: "ask-1", Answered: true, Answer: `use "pg"`}}}, nil
	}
	got := make(chan string, 1)
	ctlAskOut = func(b []byte) { got <- string(b) }

	clk := newWorkerClock(50*time.Millisecond, 0)
	fired := make(chan struct{}, 1)
	defer registerLiveClock(clk)()
	clk.start(func() { fired <- struct{}{} })
	defer clk.stop()

	req, err := ctlRequestFromJSON([]byte(`{"cmd":"ask","id":"g1","question":"which db?","options":["pg","sqlite"]}`))
	if err != nil {
		t.Fatal(err)
	}
	startCtlAsk(req)
	<-entered
	if clk.pausedN() != 1 {
		t.Fatalf("clock paused = %d", clk.pausedN())
	}
	select {
	case <-fired:
		t.Fatal("turn budget ran out while the operator was deciding")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	line := <-got
	for _, want := range []string{`"ok":true`, `"ask_id":"ask-1"`, `"answered":true`, `"answer":"use \"pg\""`} {
		if !strings.Contains(line, want) {
			t.Fatalf("ctl.out line %q lacks %s", line, want)
		}
	}
	select {
	case <-fired: // resumed: the remaining budget runs again
	case <-time.After(2 * time.Second):
		t.Fatal("clock never resumed after the answer")
	}
}

// Asks beyond ctlAskMax are refused at once instead of queueing goroutines.
func TestCtlAskBounded(t *testing.T) {
	release := make(chan struct{})
	prevRT, prevOut := ctlAskRoundTrip, ctlAskOut
	t.Cleanup(func() { close(release); ctlAskRoundTrip, ctlAskOut = prevRT, prevOut })
	ctlAskRoundTrip = func(*pb.CtlRequest) (*pb.CtlResponse, error) { <-release; return &pb.CtlResponse{Ok: true}, nil }
	got := make(chan string, ctlAskMax+2)
	ctlAskOut = func(b []byte) { got <- string(b) }
	req, _ := ctlRequestFromJSON([]byte(`{"cmd":"ask","question":"q"}`))
	for i := 0; i < ctlAskMax; i++ {
		startCtlAsk(req)
	}
	for len(ctlAskSem) < ctlAskMax {
		time.Sleep(time.Millisecond)
	}
	startCtlAsk(req)
	select {
	case l := <-got:
		if !strings.Contains(l, "already waiting") {
			t.Fatalf("excess ask = %q", l)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("excess ask not refused")
	}
}

// Every ask line in ctl.out carries the asker's nonce — answers, guest-side
// refusals and parse errors alike — so cs-ask can match its own.
func TestCtlAskLinesCarryNonce(t *testing.T) {
	for i := 0; len(ctlAskSem) > 0 && i < 500; i++ {
		time.Sleep(5 * time.Millisecond) // an earlier test's asks still draining
	}
	prevRT, prevOut := ctlAskRoundTrip, ctlAskOut
	t.Cleanup(func() { ctlAskRoundTrip, ctlAskOut = prevRT, prevOut })
	ctlAskRoundTrip = func(req *pb.CtlRequest) (*pb.CtlResponse, error) {
		if req.GetAsk().GetSession() != "lab" {
			t.Errorf("session not forwarded: %v", req)
		}
		return &pb.CtlResponse{Ok: false, Error: "ctl: ask: nope"}, nil
	}
	got := make(chan string, 1)
	ctlAskOut = func(b []byte) { got <- string(b) }
	req, err := ctlRequestFromJSON([]byte(`{"cmd":"ask","session":"lab","nonce":"ab12-x_9","question":"q?"}`))
	if err != nil {
		t.Fatal(err)
	}
	startCtlAsk(req)
	if line := <-got; !strings.Contains(line, `"nonce":"ab12-x_9"`) || !strings.Contains(line, `"error":"ctl: ask: nope"`) {
		t.Fatalf("error line lacks the nonce: %q", line)
	}
	if n := rawAskNonce([]byte(`{"cmd":"ask","nonce":"zz9","bogus":1}`)); n != "zz9" {
		t.Fatalf("rawAskNonce = %q", n)
	}
	for _, bad := range []string{`{"cmd":"notify","nonce":"zz9"}`, `{"cmd":"ask","nonce":"a\"b"}`, `not json`} {
		if n := rawAskNonce([]byte(bad)); n != "" {
			t.Fatalf("rawAskNonce(%s) = %q", bad, n)
		}
	}
	if l := string(withAskNonce([]byte(`{"ok":true}`+"\n"), "")); l != `{"ok":true}`+"\n" {
		t.Fatalf("empty nonce changed the line: %q", l)
	}
}

// Criterion 3 at the tool level: two cs-ask processes of one group wait at
// the same time on the shared ctl.out; answers land in REVERSE order and
// interleaved with unrelated lines, and each process prints only its own.
func TestCsAskConcurrentReadsOnlyOwnAnswer(t *testing.T) {
	script, err := filepath.Abs("../sidecar/cs-ask")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "ctl.out")
	if err := os.WriteFile(out, []byte(`{"ok":true,"ask_id":"ask-old","answered":true,"answer":"stale"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	type res struct {
		out string
		rc  int
	}
	run := func(sess, q string, req string) (chan res, error) {
		cmd := exec.Command("sh", script, q, "a", "b")
		cmd.Env = append(os.Environ(), "KOTO_CS_DIR="+dir, "KOTO_SESSION="+sess, "KOTO_CTL="+req)
		var so strings.Builder
		cmd.Stdout = &so
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		ch := make(chan res, 1)
		go func() {
			err := cmd.Wait()
			rc := 0
			if ee, ok := err.(*exec.ExitError); ok {
				rc = ee.ExitCode()
			}
			ch <- res{so.String(), rc}
		}()
		return ch, nil
	}
	nonceOf := func(path string) string {
		for i := 0; i < 500; i++ {
			b, _ := os.ReadFile(path)
			var m struct {
				Nonce, Session, Question string
			}
			if json.Unmarshal(b, &m) == nil && m.Nonce != "" {
				return m.Nonce
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no ask written to %s", path)
		return ""
	}
	r1 := filepath.Join(dir, "req1")
	r2 := filepath.Join(dir, "req2")
	c1, err := run("lab", "first?", r1)
	if err != nil {
		t.Skip("no sh: ", err)
	}
	n1 := nonceOf(r1)
	c2, _ := run("ops", "second?", r2)
	n2 := nonceOf(r2)
	if n1 == n2 {
		t.Fatalf("nonces collide: %s", n1)
	}
	f, err := os.OpenFile(out, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(f, `{"ok":true}`+"\n")
	fmt.Fprintf(f, `{"ok":true,"ask_id":"ask-2","answered":true,"answer":"for second","nonce":"%s"}`+"\n", n2)
	fmt.Fprintf(f, `{"ok":true,"ask_id":"ask-9","answered":true,"answer":"someone else","nonce":"zzz"}`+"\n")
	fmt.Fprintf(f, `{"ok":true,"ask_id":"ask-1","answered":false,"pending":true,"answer":"later","nonce":"%s"}`+"\n", n1)
	f.Close()
	for _, x := range []struct {
		ch   chan res
		want string
		rc   int
	}{{c2, "for second\n", 0}, {c1, "PENDING: later\n", 4}} {
		select {
		case r := <-x.ch:
			if r.out != x.want || r.rc != x.rc {
				t.Fatalf("cs-ask printed %q rc=%d, want %q rc=%d", r.out, r.rc, x.want, x.rc)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("cs-ask never returned")
		}
	}
}
