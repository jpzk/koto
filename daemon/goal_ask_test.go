package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// askRig: a running goal ga1 in tg whose work turn window is open.
func askRig(t *testing.T, mode string) {
	t.Helper()
	fcHarness(t)
	quietLogAlerts(t)
	resetApprovals(t)
	goalOriginSetup(t)
	steerMirrorRec(t)
	goalLock.Lock()
	goals = append(goals, goalItem{ID: "ga1", Group: "tg", Name: "w", Text: "t", Criteria: "c",
		Status: goalStatusRunning, Iteration: 2, MaxIterations: 5, Mode: mode, CreatedAt: goalNow()})
	goalDoneOpen["ga1"] = "tg"
	goalLock.Unlock()
	t.Cleanup(func() {
		goalLock.Lock()
		delete(goalDoneOpen, "ga1")
		goalLock.Unlock()
	})
	if _, err := storeSessionMode("tg", "goal-w", mode); err != nil {
		t.Fatal(err)
	}
}

// startAsk runs the ctl ask verb in the background; the result arrives on ch.
func startAsk(t *testing.T, q string, opts []string) chan any {
	t.Helper()
	ch := make(chan any, 1)
	line := ctlLine(t, map[string]any{"cmd": "ask", "id": "ga1", "question": q, "options": opts})
	go func() { ch <- ctlDispatch("tg", line) }()
	return ch
}

func askIDT(t *testing.T) string {
	t.Helper()
	waitPending(t, "tg", "goal-w", 1)
	lp := listPendingApprovals("tg")
	if len(lp) != 1 || lp[0].Kind != kindAsk {
		t.Fatalf("pending = %v", lp)
	}
	return lp[0].Id
}

func askResult(t *testing.T, ch chan any) askResp {
	t.Helper()
	select {
	case v := <-ch:
		r, ok := v.(askResp)
		if !ok {
			t.Fatalf("ask returned %T %+v", v, v)
		}
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("ask never returned")
	}
	return askResp{}
}

// A goal asks: the request is queued like an approval (kind ask, question,
// options, no deadline), goal_status reads waiting_decision, the stall clock
// is paused; the operator's answer is the ctl response AND a durable steer.
func TestGoalAskQueuedAnsweredAndSteered(t *testing.T) {
	askRig(t, modeYolo)
	ch := startAsk(t, "  which db?\nnow ", []string{"postgres", " sqlite ", "", "postgres"})
	id := askIDT(t)
	p := listPendingApprovals("tg")[0]
	if p.Session != "goal-w" || p.Summary != "which db? now" || p.Deadline != 0 ||
		strings.Join(p.Options, "|") != "postgres|sqlite" {
		t.Fatalf("pending ask = %v", p)
	}
	sawEv := false
	for _, ev := range replayFrom("tg", 0) {
		if ev.Event == "approval_request" && ev.Id == id && ev.Kind == kindAsk && len(ev.Options) == 2 && ev.Text == "which db? now" {
			sawEv = true
		}
	}
	if !sawEv {
		t.Fatal("no approval_request event with kind ask + options")
	}
	l := goalList("tg")
	if len(l) != 1 || !l[0].WaitingDecision || l[0].WaitingConfirm || l[0].Status != goalStatusWaitingDecision || l[0].Pending != 1 {
		t.Fatalf("goal_status = %+v", l)
	}
	if c := newStallClock("tg", "goal-w", time.Now()); c.due(time.Now().Add(turnWaitTimeout + time.Hour)) {
		t.Fatal("stall clock ran while a decision was pending")
	}
	if rp := approveOperator("tg", "goal-w", id, true, "", "alice"); rp.GetError() == "" {
		t.Fatal("allow with no answer text must be refused")
	}
	if rp := approveOperator("tg", "goal-w", id, true, "sqlite", "alice"); rp.GetError() != "" || rp.GetDecision() != decAllow {
		t.Fatalf("answer: %v", rp)
	}
	r := askResult(t, ch)
	if !r.OK || !r.Answered || r.Answer != "sqlite" || r.AskID != id {
		t.Fatalf("ask resp = %+v", r)
	}
	it := goalByIDT(t, "ga1")
	if len(it.SteerLog) != 1 || it.SteerLog[0].Source != "decision" || it.SteerLog[0].Text != "Q: which db? now → A: sqlite" || it.SteerLog[0].Who != "alice" {
		t.Fatalf("steer log = %+v", it.SteerLog)
	}
	if !strings.Contains(goalWorkerMsg(it), "OPERATOR STEER (authoritative)") || !strings.Contains(goalWorkerMsg(it), "A: sqlite") {
		t.Fatal("decision missing from the next iteration prompt")
	}
	if l := goalList("tg"); l[0].WaitingDecision || l[0].Status != goalStatusRunning {
		t.Fatalf("after answer: %+v", l[0])
	}
	// Wire: the ctl response maps onto CtlResponse.ask.
	pbr, err := ctlRespToPB(r)
	if err != nil || pbr.GetAsk().GetAnswer() != "sqlite" || !pbr.GetAsk().GetAnswered() {
		t.Fatalf("pb = %v %v", pbr, err)
	}
}

// Default "stop and wait" (deny, no text) answers declined and records no
// steer; deny WITH text records it. The turn ending DETACHES an open ask.
func TestGoalAskDeclineAndTurnEnd(t *testing.T) {
	askRig(t, modeConfirm)
	ch := startAsk(t, "ship it?", []string{"yes", "no"})
	id := askIDT(t)
	if rp := approveOperator("tg", "goal-w", id, false, "", "alice"); rp.GetError() != "" {
		t.Fatal(rp.GetError())
	}
	r := askResult(t, ch)
	if !r.OK || r.Answered || !strings.Contains(r.Answer, "stop and wait") {
		t.Fatalf("declined resp = %+v", r)
	}
	if n := len(goalByIDT(t, "ga1").SteerLog); n != 0 {
		t.Fatalf("plain decline recorded %d steers", n)
	}

	ch = startAsk(t, "ship it?", []string{"yes", "no"})
	id = askIDT(t)
	approveOperator("tg", "goal-w", id, false, "wait for the audit", "bob")
	if r := askResult(t, ch); r.Answered || !strings.Contains(r.Answer, "wait for the audit") {
		t.Fatalf("decline+msg = %+v", r)
	}
	if sl := goalByIDT(t, "ga1").SteerLog; len(sl) != 1 || !strings.Contains(sl[0].Text, "declined (stop and wait): wait for the audit") {
		t.Fatalf("steer = %+v", sl)
	}

	// The goal turn ends before an answer: the ask is DETACHED, not
	// cancelled. The waiting call returns pending, the item stays in the
	// inbox, and a later answer becomes a decision steer for the next
	// iteration (criterion: goal ask survives turn end).
	ch = startAsk(t, "again?", nil)
	id = askIDT(t)
	detachAsks("tg", "goal-w")
	if r := askResult(t, ch); !r.OK || !r.Pending || r.Answered || r.AskID != id || !strings.Contains(r.Answer, "next iteration") {
		t.Fatalf("turn-end resp = %+v", r)
	}
	if lp := listPendingApprovals("tg"); len(lp) != 1 || lp[0].Id != id {
		t.Fatalf("detached goal ask left the inbox: %v", lp)
	}
	if c := newStallClock("tg", "goal-w", time.Now()); !c.due(time.Now().Add(turnWaitTimeout + time.Hour)) {
		t.Fatal("a detached ask still pauses the next turn's stall clock")
	}
	if rp := approveOperator("tg", "goal-w", id, true, "after lunch", "carol"); rp.GetError() != "" {
		t.Fatal(rp.GetError())
	}
	waitSteers(t, "ga1", 2)
	sl := goalByIDT(t, "ga1").SteerLog
	if last := sl[len(sl)-1]; last.Source != "decision" || last.Text != "Q: again? → A: after lunch" || last.Who != "carol" {
		t.Fatalf("steer = %+v", sl)
	}
	if !strings.Contains(goalWorkerMsg(goalByIDT(t, "ga1")), "A: after lunch") {
		t.Fatal("detached decision missing from the next iteration prompt")
	}
	if lp := listPendingApprovals("tg"); len(lp) != 0 {
		t.Fatalf("answered ask still listed: %v", lp)
	}

	// A bare decline of a detached goal ask is recorded too, so the next
	// iteration knows the operator said "stop and wait".
	ch = startAsk(t, "deploy friday?", []string{"yes"})
	id = askIDT(t)
	detachAsks("tg", "goal-w")
	askResult(t, ch)
	approveOperator("tg", "goal-w", id, false, "", "carol")
	waitSteers(t, "ga1", 3)
	if sl := goalByIDT(t, "ga1").SteerLog; !strings.Contains(sl[2].Text, "deploy friday? → A: declined (stop and wait)") {
		t.Fatalf("decline steer = %+v", sl)
	}

	// Cancelling the goal still clears its open asks.
	ch = startAsk(t, "cancel me?", nil)
	askIDT(t)
	cancelGoalAsks("tg", "goal-w")
	if r := askResult(t, ch); r.OK || !strings.Contains(r.Error, "cancelled") {
		t.Fatalf("goal-cancel resp = %+v", r)
	}
	if lp := listPendingApprovals("tg"); len(lp) != 0 {
		t.Fatalf("cancelled ask still listed: %v", lp)
	}
}

// waitSteers waits until goal id's steer log has n entries (a detached ask's
// steer is recorded by the answer path, asynchronously for a bare decline).
func waitSteers(t *testing.T, id string, n int) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if len(goalByIDT(t, id).SteerLog) >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("steer log of %s = %+v, want %d entries", id, goalByIDT(t, id).SteerLog, n)
}

// A goal turn re-asking the same open question (the next iteration, or the
// same turn after a tool timeout) re-attaches instead of queueing a copy; a
// goal ask outside its turn window is refused.
func TestGoalAskReattachAndWindow(t *testing.T) {
	askRig(t, modeYolo)
	ch := startAsk(t, "which region?", []string{"eu", "us"})
	id := askIDT(t)
	detachAsks("tg", "goal-w")
	if r := askResult(t, ch); !r.Pending {
		t.Fatalf("resp = %+v", r)
	}
	ch2 := startAsk(t, "which region?", []string{"eu", "us"})
	waitPending(t, "tg", "goal-w", 1) // attached again
	if lp := listPendingApprovals("tg"); len(lp) != 1 || lp[0].Id != id {
		t.Fatalf("re-ask queued a duplicate: %v", lp)
	}
	approveOperator("tg", "goal-w", id, true, "eu", "alice")
	if r := askResult(t, ch2); !r.Answered || r.Answer != "eu" || r.AskID != id {
		t.Fatalf("re-attached resp = %+v", r)
	}
}

// Decision requests sit in the session's inbox next to tool approvals but are
// not part of their strict oldest-first queue (an ask may be answered while a
// tool call waits, and vice versa); a session holds at most askMaxPerSession
// open asks; a goal ask is refused outside its goal's work turn.
func TestGoalAskQueueOrderAndWindow(t *testing.T) {
	askRig(t, modeConfirm)
	r := newApprovalRig(t, 1, "goal-w")
	r.request("t-1", "Bash")
	waitPending(t, "tg", "goal-w", 1)
	time.Sleep(5 * time.Millisecond)
	ch := startAsk(t, "q?", []string{"a"})
	waitPending(t, "tg", "goal-w", 2)
	lp := listPendingApprovals("tg")
	if len(lp) != 2 || lp[0].Id != "t-1" || lp[1].Kind != kindAsk {
		t.Fatalf("queue = %v", lp)
	}
	if l := goalList("tg"); !l[0].WaitingConfirm || l[0].Pending != 2 {
		t.Fatalf("oldest is the tool: %+v", l[0])
	}
	if rp := approveOperator("tg", "goal-w", lp[1].Id, true, "a", "alice"); rp.GetError() != "" {
		t.Fatalf("ask answer blocked by the tool queue: %v", rp)
	}
	if a := askResult(t, ch); a.Answer != "a" {
		t.Fatalf("ask = %+v", a)
	}
	approveOperator("tg", "goal-w", "t-1", true, "", "alice")
	r.reply()
	r.end()

	// Cap: askMaxPerSession distinct open asks, the next one is refused.
	var chs []chan any
	for i := 0; i < askMaxPerSession; i++ {
		chs = append(chs, startAsk(t, fmt.Sprintf("q%d?", i), nil))
		waitPending(t, "tg", "goal-w", i+1)
	}
	over, _ := ctlDispatch("tg", ctlLine(t, map[string]any{"cmd": "ask", "id": "ga1", "question": "one more?"})).(askResp)
	if over.OK || !strings.Contains(over.Error, "already open in this session") {
		t.Fatalf("ask over the cap = %+v", over)
	}
	cancelGoalAsks("tg", "goal-w")
	for _, c := range chs {
		askResult(t, c)
	}

	goalLock.Lock()
	delete(goalDoneOpen, "ga1")
	goalLock.Unlock()
	for _, line := range []map[string]any{
		{"cmd": "ask", "id": "ga1", "question": "q?"},
		{"cmd": "ask", "session": "goal-w", "question": "q?"},
	} {
		br, _ := ctlDispatch("tg", ctlLine(t, line)).(askResp)
		if br.OK || !strings.Contains(br.Error, "goal's work turn") {
			t.Fatalf("goal ask outside a goal turn %v = %+v", line, br)
		}
	}
	if br, _ := ctlDispatch("tg", ctlLine(t, map[string]any{"cmd": "ask", "question": " "})).(askResp); br.OK {
		t.Fatal("empty question accepted")
	}
	if br, _ := ctlDispatch("tg", ctlLine(t, map[string]any{"cmd": "ask", "session": "goal-w-judge", "question": "q?"})).(askResp); br.OK || !strings.Contains(br.Error, "judge") {
		t.Fatalf("judge ask = %+v", br)
	}
	if br, _ := ctlDispatch("tg", ctlLine(t, map[string]any{"cmd": "ask", "nonce": "bad nonce\"", "question": "q?"})).(baseResp); br.OK {
		t.Fatal("malformed nonce accepted")
	}
}
