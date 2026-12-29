package main

import (
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSteerQueuedPromotesMostRecent: with a turn in flight and B, C queued,
// a bare promote takes C (the most recent), cuts the running turn, runs C
// framed as an interrupted steer ahead of B, and C's ORIGINAL producer gets
// its one result. B still runs after it.
func TestSteerQueuedPromotesMostRecent(t *testing.T) {
	const g = "sq-recent"
	const sess = "chat"
	r := newSteerRecorder()
	withSteerInterrupt(t, func(string, string) error { return nil })
	withTurnFn(r.turn, func() {
		dA, err := enqueueSend(g, sess, "block-A")
		if err != nil {
			t.Fatal(err)
		}
		waitStarted(t, r, "block-A")
		dB, _ := enqueueSend(g, sess, "B")
		dC, _ := enqueueSend(g, sess, "C")
		if n := queueDepth(g); n != 2 {
			t.Fatalf("queueDepth=%d before promote, want 2", n)
		}
		res, text, err := steerQueuedSession(g, sess, "", "")
		if err != nil {
			t.Fatalf("promote: %v", err)
		}
		// Moved, not copied: FIFO + lane + whatever already started never
		// exceeds the two prompts that were queued.
		if n := queueDepth(g); n > 2 {
			t.Fatalf("queueDepth=%d after promote, want <= 2", n)
		}
		if text != "C" {
			t.Fatalf("promoted %q, want the most recent queued prompt C", text)
		}
		if !res.Interrupted {
			t.Fatal("promote did not report the in-flight turn as interrupted")
		}
		waitStarted(t, r, "C")
		waitStarted(t, r, "B")
		<-dA
		for name, d := range map[string]<-chan error{"B": dB, "C": dC} {
			select {
			case err := <-d:
				if err != nil {
					t.Fatalf("%s result: %v", name, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s producer never got a result", name)
			}
		}
		if got := strings.Join(r.snapshot(), ","); got != "block-A,C,B" {
			t.Fatalf("order %s, want block-A,C,B", got)
		}
		r.mu.Lock()
		framed := r.framed[1]
		r.mu.Unlock()
		if !strings.HasPrefix(framed, steerFrameInterrupted) {
			t.Fatalf("promoted prompt not framed as an interrupting operator steer: %q", framed)
		}
	})
}

// TestSteerQueuedMatchAndMiss: msg names the queued prompt exactly; a miss
// leaves the FIFO untouched (same jobs, same order) and promotes nothing.
func TestSteerQueuedMatchAndMiss(t *testing.T) {
	const g = "sq-match"
	const sess = "chat"
	r := newSteerRecorder()
	withSteerInterrupt(t, func(string, string) error { return nil })
	withTurnFn(r.turn, func() {
		if _, err := enqueueSend(g, sess, "block-A"); err != nil {
			t.Fatal(err)
		}
		waitStarted(t, r, "block-A")
		for _, m := range []string{"B", "C", "D"} {
			if _, err := enqueueSend(g, sess, m); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := steerQueuedSession(g, sess, "nope", ""); !errors.Is(err, errNoQueued) {
			t.Fatalf("miss: err=%v, want errNoQueued", err)
		}
		if n := queueDepth(g); n != 3 {
			t.Fatalf("a miss changed the queue: depth=%d, want 3", n)
		}
		if _, text, err := steerQueuedSession(g, sess, "B", ""); err != nil || text != "B" {
			t.Fatalf("match B: text=%q err=%v", text, err)
		}
		waitStarted(t, r, "B")
		waitStarted(t, r, "C")
		waitStarted(t, r, "D")
		if got := strings.Join(r.snapshot(), ","); got != "block-A,B,C,D" {
			t.Fatalf("order %s, want block-A,B,C,D", got)
		}
	})
}

// TestSteerQueuedNothingQueued: an empty session (no queue at all, or a
// queue the worker has drained) is errNoQueued, not a silent no-op.
func TestSteerQueuedNothingQueued(t *testing.T) {
	if _, _, err := steerQueuedSession("sq-none", "chat", "", ""); !errors.Is(err, errNoQueued) {
		t.Fatalf("no queue: err=%v, want errNoQueued", err)
	}
	r := newSteerRecorder()
	withTurnFn(r.turn, func() {
		d, err := enqueueSend("sq-none2", "chat", "X")
		if err != nil {
			t.Fatal(err)
		}
		<-d
		if _, _, err := steerQueuedSession("sq-none2", "chat", "", ""); !errors.Is(err, errNoQueued) {
			t.Fatalf("drained queue: err=%v, want errNoQueued", err)
		}
	})
}

// TestSteerQueuedGoalSessionRefused: goal sessions are refused like steer,
// at both the request layer and the core.
func TestSteerQueuedGoalSessionRefused(t *testing.T) {
	if _, _, err := steerQueuedRequestBy("sq-goal", "goal-x", "", "", ""); !errors.Is(err, errSteerGoalSession) {
		t.Fatalf("request: err=%v, want errSteerGoalSession", err)
	}
	if _, _, err := steerQueuedSession("sq-goal", "goal-x", "", ""); !errors.Is(err, errSteerReserved) {
		t.Fatalf("core: err=%v, want errSteerReserved", err)
	}
}

// TestSteerQueuedAtomicUnderConcurrentDequeue is the atomicity proof. Each
// round: a turn is in flight with prompts queued behind it; the turn ends ON
// ITS OWN at a random instant (so the worker pulls the next prompt off the
// FIFO, unlocked) while a promote of one of those prompts runs concurrently,
// its critical section widened by steerQueuedHook. Whatever interleaving
// happens, every queued prompt must run EXACTLY once and its producer must
// get exactly one result: a promote that lost the race reports errNoQueued
// and the prompt ran as a plain turn; one that won ran it as the steer. A
// duplicate (run twice) or a drop (never runs, producer never answered) fails.
// Run with -race.
func TestSteerQueuedAtomicUnderConcurrentDequeue(t *testing.T) {
	const g = "sq-atomic"
	const rounds = 150
	withSteerInterrupt(t, func(string, string) error { return nil })
	hook := func(string, string) {
		if rand.Intn(2) == 0 {
			runtime.Gosched()
		} else {
			time.Sleep(time.Duration(rand.Intn(50)) * time.Microsecond)
		}
	}
	steerQueuedHook.Store(&hook)
	t.Cleanup(func() { steerQueuedHook.Store(nil) })

	var mu sync.Mutex
	runs := map[string]int{}
	started := make(chan string, 1024)
	turn := func(gg, session, msg string) error {
		msg = unframeSteer(msg)
		mu.Lock()
		runs[session+"|"+msg]++
		mu.Unlock()
		started <- msg
		if strings.HasPrefix(msg, "head") {
			// Ends by itself after a random beat, or when a steer cuts it.
			select {
			case <-turnCancelCh(gg, session):
				return errors.New("turn interrupted")
			case <-time.After(time.Duration(rand.Intn(400)) * time.Microsecond):
			}
		}
		return nil
	}
	promoted, lost := 0, 0
	withTurnFn(turn, func() {
		for i := 0; i < rounds; i++ {
			sess := fmt.Sprintf("r%d", i)
			if _, err := enqueueSend(g, sess, "head"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatalf("round %d: head never started", i)
			}
			n := 1 + rand.Intn(4)
			dones := make([]<-chan error, n)
			for j := 0; j < n; j++ {
				d, err := enqueueSend(g, sess, fmt.Sprintf("p%d", j))
				if err != nil {
					t.Fatal(err)
				}
				dones[j] = d
			}
			target := fmt.Sprintf("p%d", rand.Intn(n))
			match := target
			if rand.Intn(3) == 0 {
				match = "" // bare promote: the most recent, p<n-1>
				target = fmt.Sprintf("p%d", n-1)
			}
			if rand.Intn(2) == 0 {
				time.Sleep(time.Duration(rand.Intn(400)) * time.Microsecond)
			}
			_, text, err := steerQueuedSession(g, sess, match, "")
			switch {
			case err == nil:
				if text != target {
					t.Fatalf("round %d: promoted %q, want %q", i, text, target)
				}
				promoted++
			case errors.Is(err, errNoQueued):
				lost++
			default:
				t.Fatalf("round %d: promote: %v", i, err)
			}
			for j, d := range dones {
				select {
				case <-d:
				case <-time.After(5 * time.Second):
					t.Fatalf("round %d: p%d producer never got a result (dropped)", i, j)
				}
			}
			// Let any (wrong) duplicate surface before counting.
			deadline := time.Now().Add(2 * time.Second)
			for queueDepth(g) > 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			time.Sleep(2 * time.Millisecond)
			mu.Lock()
			for j := 0; j < n; j++ {
				if c := runs[fmt.Sprintf("%s|p%d", sess, j)]; c != 1 {
					mu.Unlock()
					t.Fatalf("round %d: p%d ran %d times, want exactly 1", i, j, c)
				}
			}
			mu.Unlock()
			for len(started) > 0 {
				<-started
			}
		}
	})
	t.Logf("rounds=%d promoted=%d lost-race(errNoQueued)=%d", rounds, promoted, lost)
	if promoted == 0 {
		t.Fatal("no round promoted: the test never exercised the promote path")
	}
}
