package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"koto-protocol/pb"
)

// queueTexts is the listed queue as one line, "+x" a steer, "*x" starting.
func queueTexts(g, session string) string {
	ps, _ := listQueue(g, session)
	var out []string
	for _, p := range ps {
		s := p.Text
		if p.Steer {
			s = "+" + s
		}
		if p.Starting {
			s = "*" + s
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func wantQueue(t *testing.T, g, session, want string) {
	t.Helper()
	got := ""
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if got = queueTexts(g, session); got == want {
			return
		}
	}
	t.Fatalf("queue = %q, want %q", got, want)
}

func mustEnqueue(t *testing.T, g, session string, msgs ...string) {
	t.Helper()
	for _, m := range msgs {
		if _, err := enqueueSend(g, session, m); err != nil {
			t.Fatal(err)
		}
	}
}

// ringEvents are the kinds of the session's recorded events, in order.
func ringEvents(g, session string) []string {
	subsLock.Lock()
	defer subsLock.Unlock()
	var out []string
	for _, ev := range eventRing[g] {
		if ev.Session == session {
			out = append(out, ev.Event)
		}
	}
	return out
}

func waitQueueEvents(t *testing.T, g, session string, more int) {
	t.Helper()
	n := 0
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		n = 0
		for _, e := range ringEvents(g, session) {
			if e == "queue" {
				n++
			}
		}
		if n >= more {
			return
		}
	}
	t.Fatalf("%d queue events, want at least %d", n, more)
}

// The list through a session's life: enqueue, start, prompt in the log,
// steer, promote, end, drain, each with its event.
func TestQueueListFollowsTheQueue(t *testing.T) {
	const g, s = "qv-life", "chat"
	clearEventRing(g)
	r := newSteerRecorder()
	withSteerInterrupt(t, func(string, string) error { return nil })
	withTurnFn(r.turn, func() {
		mustEnqueue(t, g, s, "block-1")
		waitStarted(t, r, "block-1")
		wantQueue(t, g, s, "*block-1") // in flight, not in the chat yet
		promptLogged(g, s)
		wantQueue(t, g, s, "")
		waitQueueEvents(t, g, s, 3)

		mustEnqueue(t, g, s, "a", "block-2", "a", "c")
		wantQueue(t, g, s, "a block-2 a c")
		if got := queuedPrompts(g); len(got) != 1 || got[s] != 4 {
			t.Fatalf("counts %v", got)
		}
		waitQueueEvents(t, g, s, 7)

		// Promote by id: the prompt meant, not the later one of that text.
		ps, _ := listQueue(g, s)
		if _, _, err := steerQueuedID(g, s, "", "", "0-0"); !errors.Is(err, errNoQueued) {
			t.Fatalf("unknown id: %v", err)
		}
		wantQueue(t, g, s, "a block-2 a c")
		_, text, err := steerQueuedID(g, s, "stale text", "", ps[1].Id)
		if err != nil || text != "block-2" {
			t.Fatalf("promoted %q, %v", text, err)
		}
		waitStarted(t, r, "block-2")
		wantQueue(t, g, s, "*+block-2 a a c")
		if _, _, err := steerQueuedID(g, s, "", "", ps[1].Id); !errors.Is(err, errNoQueued) {
			t.Fatalf("promoted twice: %v", err)
		}
		waitQueueEvents(t, g, s, 9)

		// A steer waits ahead of the rest, and a drain empties the list.
		if n := dropQueuedDrain(g, s, true); n != 3 {
			t.Fatalf("drained %d", n)
		}
		wantQueue(t, g, s, "*+block-2")
		waitQueueEvents(t, g, s, 10)
		requestTurnCancel(g, s)
		wantQueue(t, g, s, "") // ended without a prompt in the log
		waitQueueEvents(t, g, s, 11)
	})
}

// Equal texts: the first of two is the one that goes.
func TestQueuePromoteByIDAmongEqualTexts(t *testing.T) {
	const g, s = "qv-equal", "chat"
	r := newSteerRecorder()
	withSteerInterrupt(t, func(string, string) error { return nil })
	withTurnFn(r.turn, func() {
		mustEnqueue(t, g, s, "block-0")
		waitStarted(t, r, "block-0")
		mustEnqueue(t, g, s, "block-same", "x", "block-same")
		ps, _ := listQueue(g, s)
		if _, _, err := steerQueuedID(g, s, "", "", ps[1].Id); err != nil {
			t.Fatal(err)
		}
		waitStarted(t, r, "block-same")
		now, _ := listQueue(g, s)
		if len(now) != 3 || now[0].Id != ps[1].Id || now[2].Id != ps[3].Id {
			t.Fatalf("listed %v", now)
		}
		dropQueued(g)
		wantQueue(t, g, s, "*+block-same")
		requestTurnCancel(g, s)
		wantQueue(t, g, s, "")
	})
}

// A prompt the worker already took and holds back for a steer still waits,
// so it is listed, once.
func TestQueueListsTheHeldPrompt(t *testing.T) {
	const g, s = "qv-held", "chat"
	r := newSteerRecorder()
	withSteerInterrupt(t, func(string, string) error { return nil })
	took, goOn := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	hook := func(gg string, job sendJob) {
		if gg == g && job.msg == "held" && once.CompareAndSwap(false, true) {
			close(took)
			<-goOn
		}
	}
	preInFlightHook.Store(&hook)
	t.Cleanup(func() { preInFlightHook.Store(nil) })
	withTurnFn(r.turn, func() {
		mustEnqueue(t, g, s, "held", "next")
		<-took
		wantQueue(t, g, s, "held next")
		if _, err := steerSession(g, s, "block-steer"); err != nil {
			t.Fatal(err)
		}
		wantQueue(t, g, s, "+block-steer held next")
		close(goOn)
		waitStarted(t, r, "block-steer")
		wantQueue(t, g, s, "*+block-steer held next")
		requestTurnCancel(g, s)
		waitStarted(t, r, "held")
		waitStarted(t, r, "next")
		wantQueue(t, g, s, "")
	})
}

// Reading while the worker takes the head: every prompt runs once, in order,
// and no read shows one twice, out of order, or misses one that waits.
func TestQueueReadRacesTheWorker(t *testing.T) {
	const g, s, n = "qv-race", "chat", 2000
	var started atomic.Int64 // the prompts whose turn has begun
	ran := make(chan int, n)
	withTurnFn(func(_, _, msg string) error {
		var i int
		_, _ = fmt.Sscanf(msg, "p%d", &i)
		started.Store(int64(i))
		ran <- i
		return nil
	}, func() {
		var queued atomic.Int64
		stop, bad := make(chan struct{}), make(chan string, 1)
		done := make(chan int)
		go func() {
			reads := 0
			defer func() { done <- reads }()
			for ; ; reads++ {
				select {
				case <-stop:
					return
				default:
				}
				hi := queued.Load()
				ps, more := listQueue(g, s)
				last, lo := 0, started.Load()
				for _, p := range ps {
					var i int
					_, _ = fmt.Sscanf(p.Text, "p%d", &i)
					if last != 0 && i != last+1 {
						select {
						case bad <- fmt.Sprintf("p%d after p%d", i, last):
						default:
						}
					}
					last = i
				}
				// What was queued before the read and has not begun after it.
				if more == 0 && int64(last) < hi && lo < hi {
					select {
					case bad <- fmt.Sprintf("queued up to p%d, begun p%d, listed up to p%d", hi, lo, last):
					default:
					}
				}
			}
		}()
		for i := 1; i <= n; {
			if _, err := enqueueSend(g, s, fmt.Sprintf("p%d", i)); err != nil {
				time.Sleep(20 * time.Microsecond) // full
				continue
			}
			queued.Store(int64(i))
			i++
		}
		for i := 1; i <= n; i++ {
			if got := <-ran; got != i {
				t.Fatalf("ran p%d, want p%d", got, i)
			}
		}
		close(stop)
		t.Logf("%d reads", <-done)
		select {
		case b := <-bad:
			t.Fatal(b)
		default:
		}
		wantQueue(t, g, s, "")
	})
}

// A steer that goes back to the lane before its prompt was logged is listed
// there, and not as starting too.
func TestQueueListsARequeuedSteerOnce(t *testing.T) {
	const g, s = "qv-requeue", "chat"
	r := newSteerRecorder()
	withTurnFn(r.turn, func() {
		mustEnqueue(t, g, s, "block")
		waitStarted(t, r, "block") // the worker is busy: the lane stays as it is
		job := sendJob{session: s, msg: "again", steer: true, id: newJobID(), at: time.Now(), done: make(chan error, 1)}
		queuesMu.Lock()
		startingJob[sessKey(g, s)] = job
		queuesMu.Unlock()
		if !requeueRefusedSteer(g, job, &modeRestart{}) {
			t.Fatal("not requeued")
		}
		wantQueue(t, g, s, "+again")
		dropQueued(g)
		requestTurnCancel(g, s)
		wantQueue(t, g, s, "")
	})
}

// A stop empties the list for good: also of a prompt the worker had taken.
func TestQueueListAfterAStop(t *testing.T) {
	const g, s = "qv-stop", "chat"
	clearEventRing(g)
	took, goOn := make(chan struct{}), make(chan struct{})
	hook := func(gg string, job sendJob) {
		if gg == g && job.msg == "taken" {
			close(took)
			<-goOn
		}
	}
	preInFlightHook.Store(&hook)
	t.Cleanup(func() { preInFlightHook.Store(nil) })
	withTurnFn(func(_, _, msg string) error { t.Errorf("%q ran", msg); return nil }, func() {
		mustEnqueue(t, g, s, "taken", "b")
		<-took
		groupBarrierBegin(g)
		dropQueued(g)
		close(goOn)
		wantQueue(t, g, s, "")
		waitQueueEvents(t, g, s, 4) // two queued, one dropped, one discarded by the worker
		groupBarrierEnd(g)
		if n := queuedPrompts(g); n != nil {
			t.Fatalf("counts %v", n)
		}
	})
}

func TestQueueListIsBounded(t *testing.T) {
	const g, s = "qv-bound", "chat"
	r := newSteerRecorder()
	withTurnFn(r.turn, func() {
		mustEnqueue(t, g, s, "block")
		waitStarted(t, r, "block")
		promptLogged(g, s)
		if _, err := enqueueSendFrom(g, s, "look\x1b[2J", "phone", true); err != nil {
			t.Fatal(err)
		}
		long := strings.Repeat("é", queueTextMax) // two bytes each
		for i := 1; i < sendQueueDepth; i++ {
			mustEnqueue(t, g, s, long)
		}
		res, err := (&kotoServer{}).Queue(context.Background(), &pb.QueueReq{Group: g, Session: s})
		if err != nil || !res.Ok {
			t.Fatalf("%v %v", res, err)
		}
		ps := res.Prompts
		if len(ps) != queueListMax || int(res.More) != sendQueueDepth-queueListMax {
			t.Fatalf("%d listed, %d more", len(ps), res.More)
		}
		if p := ps[0]; p.Text != "look" || !p.Image || p.By != "phone" || p.Ts == 0 || p.Id == "" {
			t.Fatalf("first %v", p)
		}
		total := 0
		for _, p := range ps[1:] {
			if !p.Truncated || p.Bytes != int64(len(long)) || len(p.Text) < queueTextMin-1 || !strings.HasPrefix(long, p.Text) {
				t.Fatalf("%d bytes of %d, cut %v", len(p.Text), p.Bytes, p.Truncated)
			}
			total += len(p.Text)
		}
		if limit := queueTextTotal + queueListMax*queueTextMin; total > limit {
			t.Fatalf("%d bytes listed, over %d", total, limit)
		}
		dropQueued(g)
		requestTurnCancel(g, s)
		wantQueue(t, g, s, "")
	})
}

// A compaction waits in the same FIFO and is no prompt.
func TestQueueListLeavesOutCompactions(t *testing.T) {
	const g, s = "qv-compact", "chat"
	r := newSteerRecorder()
	withTurnFn(r.turn, func() {
		mustEnqueue(t, g, s, "block")
		waitStarted(t, r, "block")
		if _, err := enqueue(g, sendJob{session: s, compact: &compactReq{}}); err != nil {
			t.Fatal(err)
		}
		mustEnqueue(t, g, s, "after")
		wantQueue(t, g, s, "*block after")
		if n := queuedPrompts(g)[s]; n != 1 || queueDepth(g) != 2 {
			t.Fatalf("%d prompts of %d jobs", n, queueDepth(g))
		}
		dropQueued(g)
		requestTurnCancel(g, s)
		wantQueue(t, g, s, "")
	})
}

// Who may read the conversation may read what waits in it, and nobody else.
func TestQueueACLIsHistory(t *testing.T) {
	inboxRig(t)
	inboxACL(t, `{"viewer":{"history":["tg"]},"sender":{"send":"*","queue":"*","subscribe_group":"*"}}`)
	verb := verbFromMethod(pb.Koto_Queue_FullMethodName)
	for _, tc := range []struct {
		role, group string
		want        codes.Code
	}{
		{"viewer", "tg", codes.OK}, {"viewer", "main", codes.PermissionDenied}, {"viewer", "", codes.PermissionDenied},
		{"sender", "tg", codes.PermissionDenied}, {defaultRole, "main", codes.OK},
	} {
		id := clientIdentity{Name: "q-" + tc.role, Roles: []string{tc.role}}
		if got := rfCode(aclCheck(t.Context(), id, verb, &pb.QueueReq{Group: tc.group})); got != tc.want {
			t.Fatalf("%s on %q: %v, want %v", tc.role, tc.group, got, tc.want)
		}
	}
}

// The ninth steer is refused, and the answer says that Send would take it.
func TestSteerRefusalSaysQueueable(t *testing.T) {
	if !steerQueueable(steerLaneFull{errors.New("full")}) || steerQueueable(errSteerGoalSession) || steerQueueable(errSessionWedged) {
		t.Fatal("wrong refusals can be queued")
	}
	const g, s = "qv-lane", "chat"
	r := newSteerRecorder()
	cut := make(chan struct{})
	withSteerInterrupt(t, func(string, string) error { <-cut; return nil }) // holds the turn in flight
	withTurnFn(r.turn, func() {
		mustEnqueue(t, g, s, "block")
		waitStarted(t, r, "block")
		go func() { _, _ = steerSession(g, s, "s0") }()
		wantQueue(t, g, s, "+s0") // the cut turn is held in flight, its prompt done with
		for i := 1; i < steerLaneMax; i++ {
			go func() { _, _ = steerSession(g, s, "s") }()
		}
		wantQueue(t, g, s, "+s0"+strings.Repeat(" +s", steerLaneMax-1))
		_, err := steerSession(g, s, "one more")
		if err == nil || !steerQueueable(err) {
			t.Fatalf("full lane: %v", err)
		}
		close(cut)
		wantQueue(t, g, s, "")
	})
}

// A change of the counts alone reaches the watchers.
func TestQueuedSessionsInTheStateFrame(t *testing.T) {
	a := map[string]GroupInfo{"g": {}}
	b := map[string]GroupInfo{"g": {QueuedSessions: map[string]int32{"": 2}}}
	if stateHash(a) == stateHash(b) {
		t.Fatal("the count is not in the hash")
	}
	if got := toStateFrame(b).Groups["g"].QueuedSessions[""]; got != 2 {
		t.Fatalf("sent %d", got)
	}
}

// The started prompt is on the stream before the word that it left the list,
// so whoever follows the stream never sees the list without the prompt.
func TestQueueEventComesAfterThePrompt(t *testing.T) {
	const g = "qv-order"
	clearEventRing(g)
	p := slotLogPath(g, 0)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(vol(g)) })
	release := make(chan struct{})
	withTurnFn(func(string, string, string) error { <-release; return nil }, func() {
		mustEnqueue(t, g, "chat", "hi there")
		wantQueue(t, g, "chat", "*hi there")
		ensureSlotTail(g, 0)
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("[[session]] chat\n>>> hi there\n")
		_ = f.Close()
		wantQueue(t, g, "chat", "")
		waitQueueEvents(t, g, "chat", 3)
		close(release)
		if got := strings.Join(ringEvents(g, "chat"), " "); got != "queue queue prompt queue" {
			t.Fatalf("events: %s", got)
		}
	})
}
