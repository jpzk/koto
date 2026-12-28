package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"koto-protocol/pb"
)

// chatAskRig: group tg, no goal; turns run through the real send queue with
// a stub turn function (setTurnFn) that records every prompt it gets.
type chatAskRig struct {
	mu    sync.Mutex
	turns []string
	// during, when set, runs inside the next turn (the guest's cs-ask).
	during func(session, msg string)
}

func newChatAskRig(t *testing.T) *chatAskRig {
	t.Helper()
	fcHarness(t)
	quietLogAlerts(t)
	resetApprovals(t)
	inboxMu.Lock()
	inboxLoaded, inboxNotes = "", nil
	inboxMu.Unlock()
	r := &chatAskRig{}
	prev := setTurnFn(func(_, session, msg string) error {
		r.mu.Lock()
		r.turns = append(r.turns, session+"|"+msg)
		fn := r.during
		r.during = nil
		r.mu.Unlock()
		if fn != nil {
			fn(session, msg)
		}
		return nil
	})
	t.Cleanup(func() { setTurnFn(prev) })
	return r
}

func (r *chatAskRig) setDuring(fn func(session, msg string)) {
	r.mu.Lock()
	r.during = fn
	r.mu.Unlock()
}

// waitTurn waits for a recorded turn in session whose prompt contains want.
func (r *chatAskRig) waitTurn(t *testing.T, session, want string) string {
	t.Helper()
	for i := 0; i < 500; i++ {
		r.mu.Lock()
		for _, tn := range r.turns {
			if strings.HasPrefix(tn, session+"|") && strings.Contains(tn, want) {
				r.mu.Unlock()
				return strings.TrimPrefix(tn, session+"|")
			}
		}
		r.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Fatalf("no turn in %q containing %q; turns = %q", session, want, r.turns)
	return ""
}

// chatAsk dispatches a non-goal ask from session (as cs-ask does: session +
// nonce, no goal id) in the background.
func chatAsk(t *testing.T, session, nonce, q string, opts []string) chan any {
	t.Helper()
	ch := make(chan any, 1)
	line := ctlLine(t, map[string]any{"cmd": "ask", "session": session, "nonce": nonce, "question": q, "options": opts})
	go func() { ch <- ctlDispatch("tg", line) }()
	return ch
}

func askInSession(t *testing.T, session, q string) *pb.PendingApproval {
	t.Helper()
	for i := 0; i < 300; i++ {
		for _, a := range listPendingApprovals("tg") {
			if a.GetSession() == session && a.GetKind() == kindAsk && a.GetSummary() == q {
				return a
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no open ask %q in session %q: %v", q, session, listPendingApprovals("tg"))
	return nil
}

// Criterion 1, in-turn half: an ask from a NON-goal chat session (named
// session "lab") becomes an inbox item (WatchInbox, kind ask, session link),
// and the operator's Approve answer reaches the blocked ask inside the turn.
func TestChatAskInboxAnsweredInTurn(t *testing.T) {
	rig := newChatAskRig(t)
	w := watchInbox(t, context.Background())
	w.nextFrame(t, "initial empty snapshot", func(it []*pb.InboxItem) bool { return len(it) == 0 })

	got := make(chan askResp, 1)
	rig.setDuring(func(session, _ string) {
		r := askResult(t, chatAsk(t, session, "n-lab-1", "which db?", []string{"postgres", "sqlite"}))
		got <- r
	})
	if _, err := enqueueSend("tg", "lab", "please pick a db"); err != nil {
		t.Fatal(err)
	}
	a := askInSession(t, "lab", "which db?")
	items := w.nextFrame(t, "chat ask appears", func(it []*pb.InboxItem) bool { return hasApproval(it, a.GetId()) })
	for _, it := range items {
		if x := it.GetApproval(); x.GetId() == a.GetId() && (x.GetKind() != kindAsk || x.GetSession() != "lab" || x.GetGroup() != "tg" || len(x.GetOptions()) != 2) {
			t.Fatalf("inbox item = %v", x)
		}
	}
	if !sessionBusy("tg", "lab") || approvalsPending("tg", "lab") != 1 {
		t.Fatal("the asking turn should be in flight with the ask attached")
	}
	s := &kotoServer{}
	if r, err := s.Approve(inboxCtx(defaultRole), &pb.ApproveReq{Group: "tg", Session: "lab", Id: a.GetId(), Allow: true, Option: 2}); err != nil || r.GetError() != "" {
		t.Fatalf("Approve: %v %v", r, err)
	}
	var r askResp
	select {
	case r = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("answer never reached the turn")
	}
	if !r.OK || !r.Answered || r.Answer != "sqlite" || r.AskID != a.GetId() || r.Nonce != "n-lab-1" || r.Pending {
		t.Fatalf("in-turn answer = %+v", r)
	}
	w.nextFrame(t, "answered ask gone", func(it []*pb.InboxItem) bool { return !hasApproval(it, a.GetId()) })
	// No extra turn: the answer was consumed in-band.
	time.Sleep(50 * time.Millisecond)
	rig.mu.Lock()
	n := len(rig.turns)
	rig.mu.Unlock()
	if n != 1 {
		t.Fatalf("in-turn answer also produced a new turn: %q", rig.turns)
	}
	// Wire: pending/nonce map onto CtlResponse.ask.
	if pbr, err := ctlRespToPB(r); err != nil || pbr.GetAsk().GetNonce() != "n-lab-1" || pbr.GetAsk().GetAnswer() != "sqlite" {
		t.Fatalf("pb = %v %v", pbr, err)
	}
}

// Criterion 1, after-turn-end half: the turn that asked ENDS before the
// operator answers. The ask returns pending, the item stays in the inbox
// (WatchInbox still lists it), and the operator's later answer is delivered
// to the same session as a NEW turn.
func TestChatAskSurvivesTurnEndAnswerIsNewTurn(t *testing.T) {
	rig := newChatAskRig(t)
	w := watchInbox(t, context.Background())
	w.nextFrame(t, "initial empty snapshot", func(it []*pb.InboxItem) bool { return len(it) == 0 })

	asked := make(chan chan any, 1)
	rig.setDuring(func(session, _ string) {
		ch := chatAsk(t, session, "n-def-1", "merge the PR?", []string{"yes", "no"})
		askInSession(t, session, "merge the PR?")
		asked <- ch // the turn ends here (cs-ask timed out / the turn finished)
	})
	if _, err := enqueueSend("tg", "", "wrap up the PR"); err != nil {
		t.Fatal(err)
	}
	ch := <-asked
	r := askResult(t, ch)
	if !r.OK || !r.Pending || r.Answered || r.Nonce != "n-def-1" || !strings.Contains(r.Answer, "new turn") {
		t.Fatalf("turn-end resp = %+v", r)
	}
	a := askInSession(t, "", "merge the PR?")
	if approvalsPending("tg", "") != 0 {
		t.Fatal("a detached ask still counts as holding the session's turn")
	}
	w.nextFrame(t, "detached ask still in the inbox", func(it []*pb.InboxItem) bool { return hasApproval(it, a.GetId()) })

	s := &kotoServer{}
	if rp, err := s.Approve(inboxCtx(defaultRole), &pb.ApproveReq{Group: "tg", Session: "", Id: a.GetId(), Allow: true, Msg: "yes, squash it"}); err != nil || rp.GetError() != "" {
		t.Fatalf("Approve: %v %v", rp, err)
	}
	msg := rig.waitTurn(t, "", "[koto] decision answered: merge the PR? -> yes, squash it")
	if !strings.Contains(msg, a.GetId()) {
		t.Fatalf("answer turn = %q", msg)
	}
	w.nextFrame(t, "answered ask gone", func(it []*pb.InboxItem) bool { return !hasApproval(it, a.GetId()) })

	// A decline after turn end is delivered too ("stop and wait").
	rig.setDuring(func(session, _ string) {
		ch := chatAsk(t, session, "n-def-2", "rotate keys?", nil)
		askInSession(t, session, "rotate keys?")
		asked <- ch
	})
	if _, err := enqueueSend("tg", "", "keys"); err != nil {
		t.Fatal(err)
	}
	askResult(t, <-asked)
	a = askInSession(t, "", "rotate keys?")
	approveOperator("tg", "", a.GetId(), false, "", "alice")
	rig.waitTurn(t, "", "[koto] decision answered: rotate keys? -> declined")
}

// Criterion 3: two asks in flight at once in ONE group (two sessions, and two
// in the same session) each get only their own answer, tagged with their own
// nonce, whatever order the operator answers in.
func TestChatAskConcurrentAsksGetOwnAnswers(t *testing.T) {
	newChatAskRig(t)
	a1 := chatAsk(t, "lab", "nonce-a", "first?", []string{"x"})
	a2 := chatAsk(t, "ops", "nonce-b", "second?", []string{"y"})
	a3 := chatAsk(t, "lab", "nonce-c", "third?", nil)
	i1 := askInSession(t, "lab", "first?")
	i2 := askInSession(t, "ops", "second?")
	i3 := askInSession(t, "lab", "third?")
	// Answer newest first: independent decisions, no ordering constraint.
	for _, x := range []struct {
		sess, id, ans string
	}{{"lab", i3.GetId(), "answer-3"}, {"ops", i2.GetId(), "answer-2"}, {"lab", i1.GetId(), "answer-1"}} {
		if rp := approveOperator("tg", x.sess, x.id, true, x.ans, "alice"); rp.GetError() != "" {
			t.Fatalf("answer %s: %v", x.id, rp)
		}
	}
	for _, x := range []struct {
		ch           chan any
		id, nonce, a string
	}{{a1, i1.GetId(), "nonce-a", "answer-1"}, {a2, i2.GetId(), "nonce-b", "answer-2"}, {a3, i3.GetId(), "nonce-c", "answer-3"}} {
		r := askResult(t, x.ch)
		if !r.Answered || r.AskID != x.id || r.Nonce != x.nonce || r.Answer != x.a {
			t.Fatalf("ask %s got %+v, want answer %q nonce %q", x.id, r, x.a, x.nonce)
		}
	}
}
