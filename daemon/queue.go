package main

// queue.go — per-session send queues and the per-group slot pool.
//
// A group used to run exactly ONE turn at a time. That made the group, not the
// session, the unit of contention: a goal iteration grinding for twenty
// minutes locked the operator out of a group whose goal session they were
// never allowed to type into anyway. Now:
//
//   - Each SESSION has its own bounded FIFO channel drained by a single worker
//     goroutine. Within a conversation, turns stay strictly ordered and
//     single-flight — a claude conversation is sequential, and two turns of one
//     session at once would interleave into the same --resume thread. Between
//     conversations there is no ordering relationship and no head-of-line
//     blocking: a busy session never delays another one's queue.
//   - Concurrency is capped per GROUP by a pool of `groupSlots` slots. A turn
//     acquires a slot before delivery and releases it when the turn retires, so
//     at most that many turns are in flight in one microVM regardless of how
//     many sessions are waiting. The cap exists because the guest is a small VM
//     (2 vCPU by default) running a full agent per turn, and because every
//     concurrent turn needs its own log stream (below).
//
// A SLOT is also the transport lane. The log marker grammar is a block state
// machine ([[think_begin]]…[[think_end]], tool_out, and the sticky [[session]]
// attribution), so two turns writing one stream interleave mid-block with no
// way to reassemble them. Each slot therefore owns a log FIFO in the guest, its
// own vsock connection, and its own host-side file + tailer + parser — which is
// exactly the old "one turn per group" world, replicated `groupSlots` times.
// Everything that used to be keyed per group and assumed single-flight is keyed
// per (group, slot): the completion channel (send.go turnDoneCh), the stall
// flag, and the log path (logtail.go slotLogPath).
//
// Slots are assigned per TURN, not per session: a session's frames may land in
// different slot files across turns, which is harmless because attribution
// rides in the [[session]] marker at the head of each turn and History merges
// every stream on ts.
//
// The workspace is NOT partitioned. Concurrent turns can edit and commit the
// same files; single-flight used to prevent that, and nothing replaces it.
//
// Producers — socket dispatch, the ctl plane, the scheduler, the goal driver —
// enqueue and return immediately. Overflow is rejected (backpressure) so a
// producer cannot OOM the daemon. Workers are never torn down: a
// destroyed-then-respawned group reuses its queues, and an idle worker is a
// goroutine blocked on an empty channel (a few KB).

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const sendQueueDepth = 64

// groupSlots is the number of turns one group may run at once. Fixed rather
// than configurable: it bounds guest CPU/RAM contention, the number of log
// streams the transport has to carry, and the host-side tailers — all three
// have to agree, so one constant owns the decision. Slot 0 behaves exactly
// like the old single-flight group.
const groupSlots = 10

// slotKey is the map key for per-(group, slot) state.
func slotKey(g string, slot int) string { return fmt.Sprintf("%s\x00%d", g, slot) }

// sessKey is the map key for per-(group, session) state. Session names are
// validated (no NUL), so the join is unambiguous.
func sessKey(g, session string) string { return g + "\x00" + session }

type sendJob struct {
	session string // "" = the group's default session
	msg     string
	// mode, when set, overrides the session's registry mode for THIS turn
	// only, and can only restrict it (effectiveTurnMode): the goal driver
	// runs a confirm goal's plan turn read-only (plan) so it never asks.
	mode string
	// compact, when non-nil, makes this job a compaction (compact.go): the
	// worker runs runCompactJob instead of a prompt turn. msg is then empty.
	compact *compactReq
	// steer marks a job that entered through steerSession (steer.go): it
	// lives in the session's steer lane, not the FIFO channel, and is never
	// itself displaced by another steer once it has started.
	steer bool
	// steerBy is the steer's author for its frame (steer.go frameSteerBy):
	// "" = the operator, "<group>/<session>" = a ctl coordinator.
	steerBy string
	// steerCut is set (under queuesMu, by steerSession's cancel) when this
	// steer actually cancelled the session's in-flight turn. Only then is the
	// steer framed as a resumption and the resume state probed first
	// (steer.go checkSteerResume). A turn that was in flight at the insert but
	// retired on its own before the cancel landed finished its answer: it was
	// not interrupted, and neither the agent nor the caller is told it was.
	// A pointer because the lane holds the job by value.
	steerCut *atomic.Bool
	done     chan error // buffered(1); worker delivers the turn result, never blocks
	// What clients see of a waiting job (queue_view.go): its id, when it was
	// queued, by whom ("" = not known), and whether an image came with it.
	id    string
	at    time.Time
	by    string
	image bool
}

// ---- slot pool --------------------------------------------------------------

var (
	slotMu    sync.Mutex
	slotCond  = sync.NewCond(&slotMu)
	slotBusy  = map[string]bool{} // slotKey → in use
	slotOwner = map[string]string{}
	// slotQuarantined marks slots whose turn STALLED: the daemon stopped
	// waiting, but the guest side may still be alive and writing into that
	// slot's log FIFO. Releasing such a slot back into the pool would hand a
	// new turn a stream that still has a writer — two turns interleaving on
	// one stream is the exact corruption the slots exist to prevent. A
	// quarantined slot stays busy until the VM process is known dead
	// (releaseGroupQuarantine, called from the VM-exit reaper and after a
	// successful self-heal restart).
	slotQuarantined = map[string]bool{}
	// sessionWedged marks a CONVERSATION whose guest worker a stalled turn may
	// have left running, and which self-heal could not clear (audit M145).
	//
	// The queue's single-flight guarantee for a session rests on sendNow not
	// returning until the previous guest worker has stopped. The stall path
	// says as much in its own comment — "the guest side of this turn may still
	// be alive and writing" — quarantines the slot, and then calls selfHeal
	// WITHOUT looking at whether it worked. When the breaker is open or the
	// restart fails, the turn retires anyway and the session's next prompt
	// takes a different slot: two claude processes on one conversation id,
	// sharing a workspace, interleaving tool calls and file writes.
	//
	// So a failed heal fences the conversation instead. It lifts the moment
	// something proves no writer survives — the VM exited or was replaced
	// (releaseGroupQuarantine), or the wedged worker finally wrote its
	// [[turn_end]] (notifyTurnDone), which is the group recovering on its own.
	sessionWedged = map[string]bool{}
	// slotGen counts ACQUISITIONS of each slot. Every hold carries the
	// generation it was granted, and release/quarantine act only when the
	// generation still matches — so an operation from a hold that has already
	// ended is a no-op instead of reaching into its successor's.
	//
	// Without it two windows were open (audit M40). A stalled turn quarantines
	// its slot and still runs its deferred release; if the quarantine was
	// lifted in between — by the VM-exit reaper, or by a successful self-heal
	// restart — the release saw a slot that was no longer quarantined, freed
	// it, and deleted the busy flag of whichever waiter had since ACQUIRED it,
	// putting two live turns on one stream. And in the other order, the reaper
	// cleared the quarantine before the stall path set it, after which a
	// failed self-heal left the slot quarantined-and-busy with no owner to
	// free it: one of ten slots gone until the daemon restarted.
	slotGen = map[string]uint64{}
)

// slotHold is what acquireSlot hands back: which slot, and which acquisition
// of it. Release and quarantine take the whole thing.
type slotHold struct {
	group string
	slot  int
	gen   uint64
}

// current reports whether this hold still owns the slot. Caller holds slotMu.
func (h slotHold) currentLocked() bool { return slotGen[slotKey(h.group, h.slot)] == h.gen }

// acquireSlot blocks until one of g's slots is free and returns its index. The
// LOWEST free index is chosen so a group that never runs concurrent turns only
// ever touches slot 0 — its log stream, tailer and guest FIFO are the only ones
// that ever come alive, and the other nine cost nothing.
//
// `cancel` is the waiting turn's cancellation channel; nil means "this
// acquisition cannot be cancelled", which is what every non-turn caller wants.
// ok=false means the wait was cancelled and NO slot was taken.
//
// The cancellation is not a nicety (audit M140): every one of a
// group's ten slots can be busy for a long time, and a turn cancelled while
// waiting here used to keep waiting — sendNow checks its channel only AFTER
// this returns, so the interrupt took effect one slot-release later, having
// first acquired a slot it was about to give straight back. Every waiting
// worker is a resident goroutine, one per session, and nothing bounds how many
// sessions a caller authorized to Send may open — so "cancel the turns and they
// go away" had to actually be true.
func acquireSlot(g, session string, cancel <-chan struct{}) (slotHold, bool) {
	slotMu.Lock()
	defer slotMu.Unlock()
	for {
		// Checked under slotMu and before each wait, so a cancel that lands
		// while this goroutine is between wakeups cannot be missed: the waker
		// takes slotMu too (slotWakeAll).
		if turnCanceled(cancel) {
			return slotHold{}, false
		}
		for i := 0; i < groupSlots; i++ {
			k := slotKey(g, i)
			if !slotBusy[k] {
				slotBusy[k] = true
				slotOwner[k] = session
				slotGen[k]++
				return slotHold{group: g, slot: i, gen: slotGen[k]}, true
			}
		}
		slotCond.Wait()
	}
}

// slotWakeAll wakes every acquireSlot waiter so each can re-examine its own
// cancellation. Takes slotMu rather than broadcasting bare: Cond.Wait registers
// the waiter and only then releases the lock, so a bare Broadcast can land in
// the gap between a waiter's last check and its Wait and be missed entirely.
func slotWakeAll() {
	slotMu.Lock()
	slotCond.Broadcast()
	slotMu.Unlock()
}

func releaseSlot(h slotHold) {
	slotMu.Lock()
	k := slotKey(h.group, h.slot)
	// Only this acquisition's own hold may free it. sendNow's release is
	// deferred and runs on every exit path, including the stall one that
	// quarantined the slot — by which time the quarantine may already have
	// been lifted and the slot handed to a waiter.
	//
	// A quarantined slot does not free on release either: its guest writer may
	// still be alive (see slotQuarantined). Enforced here, in the pool, so the
	// invariant holds regardless of caller discipline.
	if h.currentLocked() && !slotQuarantined[k] {
		delete(slotBusy, k)
		delete(slotOwner, k)
		slotCond.Broadcast()
	}
	slotMu.Unlock()
}

// markSessionWedged fences a conversation whose guest worker may still be
// running after a self-heal that did not take. See sessionWedged.
func markSessionWedged(g, session string) {
	slotMu.Lock()
	sessionWedged[sessKey(g, session)] = true
	slotMu.Unlock()
}

// clearSessionWedged lifts the fence — the caller knows no writer survives.
func clearSessionWedged(g, session string) {
	slotMu.Lock()
	delete(sessionWedged, sessKey(g, session))
	slotMu.Unlock()
}

func sessionIsWedged(g, session string) bool {
	slotMu.Lock()
	defer slotMu.Unlock()
	return sessionWedged[sessKey(g, session)]
}

var errSessionWedged = errors.New("this conversation's previous turn is wedged and the group could not self-heal — " +
	"/restart the group (a second turn would run alongside the first, on the same conversation and workspace)")

// quarantineSlot takes a stalled turn's slot out of circulation WITHOUT
// freeing it — see slotQuarantined. Called instead of releaseSlot on the
// stall path. A hold that no longer owns the slot quarantines nothing: the
// VM-exit reaper may have freed and re-handed it already, and re-marking it
// would strand a slot that has a live owner.
func quarantineSlot(h slotHold) {
	slotMu.Lock()
	if h.currentLocked() {
		slotQuarantined[slotKey(h.group, h.slot)] = true
	}
	slotMu.Unlock()
}

// releaseGroupQuarantine frees every quarantined slot of g. Callers must know
// the guest has no surviving writers — the VM process exited, or a restart
// replaced it.
func releaseGroupQuarantine(g string) {
	slotMu.Lock()
	for k := range sessionWedged {
		if grp, _, ok := splitSessKey(k); ok && grp == g {
			delete(sessionWedged, k)
		}
	}
	freed := false
	for i := 0; i < groupSlots; i++ {
		k := slotKey(g, i)
		if slotQuarantined[k] {
			delete(slotQuarantined, k)
			delete(slotBusy, k)
			delete(slotOwner, k)
			freed = true
		}
	}
	if freed {
		slotCond.Broadcast()
	}
	slotMu.Unlock()
}

// ---- per-session queues ------------------------------------------------------

var (
	queuesMu sync.Mutex
	// Keyed by sessKey(group, session) — one worker per conversation.
	queues = map[string]chan sendJob{}
	// inFlightSess marks the sessions whose turn is currently running, keyed
	// by sessKey. Consumers: goalInterrupt, which must know whether the goal's
	// own turn is actually running before signaling its worker — the goal
	// mailbox windows open before enqueue, so they also span time the goal
	// turn sits queued.
	inFlightSess = map[string]bool{}
	// turnCancels holds one cancel channel per in-flight turn, keyed by
	// sessKey and armed/disarmed by sendWorker around runTurn. Closing it
	// (requestTurnCancel) tells that turn's sendNow to DISCARD the prompt:
	// pre-delivery the turn aborts before it ever reaches the guest,
	// post-delivery sendNow keeps signaling the guest worker (SIGINT, then
	// SIGKILL) until [[turn_end]] arrives — see the abort loop in send.go.
	// Lives here rather than in send.go because arming must be atomic with
	// inFlightSess: the Interrupt RPC checks sessionBusy and then cancels,
	// and a gap between the two would drop the cancel on the floor.
	turnCancels = map[string]chan struct{}{}
	// turnRetireHolds pins a cut turn in flight while the steer that cut it
	// is still signaling its guest worker (steer.go). Keyed by the turn
	// identity (its cancel channel); guarded by queuesMu. See retireTurn.
	turnRetireHolds = map[chan struct{}]*sync.WaitGroup{}
)

// sessionBusy reports whether g's given session has a turn in flight.
func sessionBusy(g, session string) bool {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	return inFlightSess[sessKey(g, session)]
}

// sessionTurn returns the IDENTITY of g/session's in-flight turn — its cancel
// channel, which sendWorkerTurn makes fresh per turn — or nil when none is
// running.
//
// The identity exists so an interrupt can name the turn it observed. Without
// it, Interrupt asked sessionBusy under one lock acquisition and cancelled
// under another, and the turn state is keyed by (group, session) and REUSED:
// if the observed turn retired in the gap and the worker started the next
// queued prompt, the cancel closed the NEW turn's channel and aborted a prompt
// nobody asked to interrupt (audit M85).
func sessionTurn(g, session string) chan struct{} {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	if !inFlightSess[sessKey(g, session)] {
		return nil
	}
	return turnCancels[sessKey(g, session)]
}

// cancelTurn closes exactly the turn `want` identifies, and reports whether it
// did. A different turn now holding the key is not cancelled.
func cancelTurn(g, session string, want chan struct{}) bool {
	return cancelTurnThen(g, session, want, nil)
}

// cancelTurnThen is cancelTurn that also runs onCancel, still under queuesMu,
// when (and only when) it cancelled `want`. A steer uses it to record "I cut
// this turn" atomically with the cut: the turn cannot retire, and the steer
// cannot be dequeued, between the two.
func cancelTurnThen(g, session string, want chan struct{}, onCancel func()) bool {
	if want == nil {
		return false
	}
	queuesMu.Lock()
	defer queuesMu.Unlock()
	if turnCancels[sessKey(g, session)] != want {
		return false // retired, and its key reused by a later turn
	}
	select {
	case <-want: // already cancelled
	default:
		close(want)
	}
	if onCancel != nil {
		onCancel()
	}
	// A cancel that lands on a turn a mode change already cut must also stop
	// its re-run (mode_live.go runJobTurn).
	noteModeRestartCancelLocked(g, session)
	// The cancelled turn may be parked in acquireSlot, which waits on a
	// condition variable and cannot select on this channel (audit M140).
	defer slotWakeAll()
	return true
}

// turnCancelCh returns the cancel channel of g/session's in-flight turn, or
// nil when no turn is running. A nil channel blocks forever in select, which
// is exactly the "no cancel can come" behavior sendNow wants.
func turnCancelCh(g, session string) <-chan struct{} {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	return turnCancels[sessKey(g, session)]
}

// requestTurnCancel marks g/session's in-flight turn for discard (see
// turnCancels). Idempotent; returns false when no turn is in flight.
func requestTurnCancel(g, session string) bool {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	c, ok := turnCancels[sessKey(g, session)]
	if !ok {
		return false
	}
	select {
	case <-c: // already canceled
	default:
		close(c)
	}
	noteModeRestartCancelLocked(g, session)
	defer slotWakeAll() // it may be parked in acquireSlot (audit M140)
	return true
}

// inFlightSessions lists the sessions of g's currently running turns. Used by
// the interrupt paths, which signal a named conversation's worker rather than
// every agent process in the VM.
func inFlightSessions(g string) []string {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	var out []string
	for k, busy := range inFlightSess {
		if !busy {
			continue
		}
		gg, sess, ok := splitSessKey(k)
		if ok && gg == g {
			out = append(out, sess)
		}
	}
	sort.Strings(out)
	return out
}

func splitSessKey(k string) (g, session string, ok bool) {
	i := strings.IndexByte(k, 0)
	if i < 0 {
		return "", "", false
	}
	return k[:i], k[i+1:], true
}

// enqueueSend appends msg to g's queue for the given session ("" = default),
// starting the worker on first use. Returns a buffered channel that receives
// the turn's result (nil on success) once processed, or an error immediately
// if the queue is full. Fire-and-forget callers (ctl, scheduler) ignore the
// returned channel; send() waits on it.
//
// Each session gets its own queue and worker, so conversations proceed
// independently; the per-group slot pool is what bounds how many of them run
// at once.
//
// The non-blocking channel send happens under queuesMu so it can never race a
// future teardown; it never blocks because the channel is buffered and we fall
// through to the overflow error when full.
func enqueueSend(g, session, msg string) (<-chan error, error) {
	return enqueueSendFrom(g, session, msg, "", false)
}

// enqueueSendFrom is enqueueSend that also says who queued it and whether an
// image came with it, for the clients that show the queue (queue_view.go).
func enqueueSendFrom(g, session, msg, by string, image bool) (<-chan error, error) {
	// Every user-facing producer (Send, ctl send, scheduler) lands here; only
	// requestCompact may author a compaction message (compact.go).
	if isReservedCompactMsg(msg) {
		return nil, fmt.Errorf("message uses the reserved koto-compact prefix")
	}
	return enqueue(g, sendJob{session: session, msg: msg, by: by, image: image})
}

// ---- the stop/destroy barrier -----------------------------------------------
//
// A stop drains the queues and cancels in-flight turns (stopGroup), but there
// was nothing to stop work being ADMITTED across that window (audit M63):
// a producer enqueuing after the drain gets a worker whose first act is
// ensure(), which boots the VM the operator just powered off — and a job
// already pulled off the channel but not yet recorded in inFlightSess is
// invisible to BOTH dropQueued and inFlightSessions, so it escapes the drain
// and the cancel alike.
//
// A counter, not a flag, because destroy() wraps stopGroup: the barrier has to
// survive the inner call and cover the workspace removal and the groups.json
// delete that follow it, which is the window where an escaped turn would
// re-register the name it is being removed under.
var groupBarrier = map[string]int{} // guarded by queuesMu

func groupBarrierBegin(g string) {
	queuesMu.Lock()
	groupBarrier[g]++
	queuesMu.Unlock()
}

func groupBarrierEnd(g string) {
	queuesMu.Lock()
	if n := groupBarrier[g] - 1; n > 0 {
		groupBarrier[g] = n
	} else {
		delete(groupBarrier, g)
	}
	queuesMu.Unlock()
}

// groupBarred reports whether g is mid stop/destroy. Caller holds queuesMu.
func groupBarred(g string) bool { return groupBarrier[g] > 0 }

// clearFence closes admission for g, discards what is queued in scope, asks
// every in-flight turn in scope to stop, and waits for them to retire. Returns
// the function that reopens admission.
//
// /clear used to delete the guest's conversation state and truncate the host
// transcript with all of that still live (audit M60), so it could report
// success while the reset did not hold: a queued message ran against the
// conversation that was just forgotten, an in-flight turn still held the old
// claude session id and wrote it back into sessions/<name>.id AFTER the rm,
// and a background tailer kept appending to the log that had just been
// truncated. A clear that the next turn undoes is not a clear.
//
// Cancelling an in-flight turn is a deliberate part of this, not a side
// effect: "forget this conversation" while a turn OF that conversation is
// running and will re-create its id is incoherent. The barrier is the group's
// (admission is per group), while the drain and the cancel honour the scope.
func clearFence(g, session string, onlySession bool) func() {
	groupBarrierBegin(g)
	if n := dropQueuedScope(g, session, onlySession); n > 0 {
		emitLogfG("group", g, "info", "clear group=%s: discarded %d queued message(s)", g, n)
	}
	for _, sess := range inFlightSessions(g) {
		if onlySession && sess != session {
			continue
		}
		if requestTurnCancel(g, sess) {
			emitLogfG("group", g, "info", "clear group=%s session=%s: canceling in-flight turn", g, sessionMarkerName(sess))
		}
	}
	// Wait for the cancelled turns to actually retire — their writers are what
	// the clear is racing. Bounded: a turn that will not die within the window
	// is already the stall path's problem, and blocking /clear forever is
	// worse than a clear that logs it could not fence one writer.
	deadline := time.Now().Add(clearFenceWait)
	for time.Now().Before(deadline) {
		busy := false
		for _, sess := range inFlightSessions(g) {
			if !onlySession || sess == session {
				busy = true
				break
			}
		}
		if !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, sess := range inFlightSessions(g) {
		if !onlySession || sess == session {
			emitLogfG("group", g, "warn", "clear group=%s session=%s: turn still running after %s; clearing anyway", g, sessionMarkerName(sess), clearFenceWait)
		}
	}
	return func() { groupBarrierEnd(g) }
}

// clearFenceWait bounds how long a clear waits for cancelled turns to retire.
const clearFenceWait = 10 * time.Second

const (
	// sendMsgMax bounds ONE queued message. A prompt is prose plus whatever
	// the caller pasted; a megabyte is far beyond any real turn and well under
	// the proxy's own 64 MiB request cap, which this sits upstream of.
	sendMsgMax = 1 << 20
	// sendQueuedBytesMax bounds what ONE group may hold queued across all its
	// sessions. Depth alone did not: sendQueueDepth is per session, and the
	// number of sessions is bounded by idle reclamation rather than a cap
	// (M54), so a sender with Send permission could multiply retained payload
	// across session names while turns were slow (audit M70).
	sendQueuedBytesMax = 16 << 20
)

var groupQueuedBytes = map[string]int64{} // guarded by queuesMu

// releaseQueuedBytes gives back what a job held. Every path that removes a job
// from a queue calls it — the worker's receive and the drain alike — so the
// accounting cannot drift from the channels.
func releaseQueuedBytes(g string, n int) {
	queuesMu.Lock()
	releaseQueuedBytesLocked(g, n)
	queuesMu.Unlock()
}

func releaseQueuedBytesLocked(g string, n int) {
	if v := groupQueuedBytes[g] - int64(n); v > 0 {
		groupQueuedBytes[g] = v
	} else {
		delete(groupQueuedBytes, g)
	}
}

// ensureQueueLocked returns g/session's FIFO, creating it — together with its
// steer wake channel and its worker — on first use. Caller holds queuesMu.
func ensureQueueLocked(g, session string) chan sendJob {
	k := sessKey(g, session)
	q, ok := queues[k]
	if !ok {
		q = make(chan sendJob, sendQueueDepth)
		wake := make(chan struct{}, 1)
		queues[k] = q
		steerWake[k] = wake
		go sendWorker(g, session, q, wake)
	}
	return q
}

func enqueue(g string, job sendJob) (<-chan error, error) {
	job.done = make(chan error, 1)
	job.id, job.at = newJobID(), time.Now()
	if len(job.msg) > sendMsgMax {
		return nil, fmt.Errorf("message is %d bytes; the limit is %d", len(job.msg), sendMsgMax)
	}
	if err := enqueueLocked(g, job); err != nil {
		return nil, err
	}
	if job.compact == nil {
		queueChanged(g, job.session)
	}
	return job.done, nil
}

// enqueueLocked is the part of enqueue under queuesMu, which it takes.
func enqueueLocked(g string, job sendJob) error {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	if groupBarred(g) {
		return fmt.Errorf("group %q is stopping; retry once it is down", g)
	}
	if sessionIsWedged(g, job.session) {
		return errSessionWedged
	}
	if groupQueuedBytes[g]+int64(len(job.msg)) > sendQueuedBytesMax {
		return fmt.Errorf("group %q already has %d bytes queued (max %d); retry later",
			g, groupQueuedBytes[g], sendQueuedBytesMax)
	}
	q := ensureQueueLocked(g, job.session)
	select {
	case q <- job:
		groupQueuedBytes[g] += int64(len(job.msg))
		if job.compact == nil {
			// The worker may have the job already. It cannot start or discard
			// it before it gets the lock, so the mirror has it first.
			k := sessKey(g, job.session)
			fifoWait[k] = append(fifoWait[k], job)
		}
		return nil
	default:
		return fmt.Errorf("group %q send queue full (%d pending); retry later", g, sendQueueDepth)
	}
}

// turnFn, when non-nil, replaces sendNow as the per-turn function. Solely a
// test seam (sendNow boots microVMs); nil in production. Not initialized to
// sendNow directly because that would form a static initialization cycle
// (sendNow → … → sendWorker → turnFn).
//
// Guarded, because the seam is read from every send worker and written by every
// test that installs a stub. The old comment argued it was safe on the grounds
// that tests use unique group names, so a group's dedicated worker only reads
// turnFn after the enqueue that follows the swap. That is true of the worker a
// test creates and false of the ones it INHERITS: a worker outlives the test
// that made it (sessionIdleMax, retireQueue), so a previous test's worker
// draining its last job reads this variable while the next test writes it —
// which -race reports, and which then masks every real race behind it (found
// while pinning M144, fixed here because a suite that cannot be run under
// -race is not much of an audit instrument).
var (
	turnFnMu sync.RWMutex
	turnFn   func(g, session, msg string) error
)

func setTurnFn(fn func(g, session, msg string) error) func(g, session, msg string) error {
	turnFnMu.Lock()
	defer turnFnMu.Unlock()
	prev := turnFn
	turnFn = fn
	return prev
}

func runTurn(g, session, msg string) error {
	turnFnMu.RLock()
	fn := turnFn
	turnFnMu.RUnlock()
	if fn != nil {
		return fn(g, session, msg)
	}
	return sendNow(g, session, msg)
}

// queueDepth reports how many messages are buffered (enqueued, not yet
// started) for g across all of its sessions. In-flight turns are not in the
// channels, so they aren't counted — this is the waiting backlog. Returns 0
// for a group that has never been enqueued (no queue yet).
func queueDepth(g string) int {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	n := 0
	for k, q := range queues {
		if gg, _, ok := splitSessKey(k); ok && gg == g {
			n += len(q) + len(steerLanes[k])
		}
	}
	return n
}

// dropQueued discards every message still WAITING in g's queues (all of its
// sessions) and reports how many it dropped. It is the backlog half of
// stopGroup's "a stop must stay stopped" rule: each queued message is a
// pending ensure() call, so a worker holding one boots the VM straight back up
// the moment the current turn retires and the operator's stop silently undoes
// itself. In-flight turns are the other half and are canceled separately —
// this touches only the not-yet-started backlog that queueDepth reports.
//
// The channels themselves are drained, never closed: sendWorker ranges over
// its channel and would exit on a close, leaving a live entry in `queues` with
// no worker behind it, and the next send to that session would then hang
// forever. Draining parks the worker on an empty channel instead, exactly as
// if the backlog had been consumed normally.
//
// Each dropped job's result channel is buffered(1) and written by nobody else,
// so reporting the discard under queuesMu cannot block (same discipline as
// enqueue's non-blocking send).
func dropQueued(g string) int { return dropQueuedScope(g, "", false) }

// dropQueuedScope drains g's queues, optionally only the one belonging to
// `session`. Split out for the clear barrier, which fences one conversation
// rather than the whole group.
func dropQueuedScope(g, session string, onlySession bool) int {
	return dropQueuedWhere(g, "stopped", func(sess string) bool {
		return !onlySession || sess == session
	})
}

// dropQueuedDrain is the Drain verb's backlog discard: the same drain, scoped
// the same way, minus the goal sessions. Every other caller of this machinery
// is a lifecycle edge that has already dealt with the goal loop — stopGroup
// pauses it first, clearFence is refused on a reserved session — whereas a
// drain does nothing to the driver, which would simply enqueue the next
// iteration into the queue just emptied. So the group-wide form means "every
// conversation a human types into"; a goal is addressed with /goals interrupt.
func dropQueuedDrain(g, session string, onlySession bool) int {
	return dropQueuedWhere(g, "drained", func(sess string) bool {
		if isReservedSession(sess) {
			return false
		}
		return !onlySession || sess == session
	})
}

// dropQueuedWhere is the shared drain: it empties the queue of every session
// of g that `match` accepts and reports how many jobs it discarded. `verb`
// names the cause in the error each producer waiting on its job receives.
func dropQueuedWhere(g, verb string, match func(session string) bool) int {
	var changed []string
	defer func() { // runs after the unlock
		for _, sess := range changed {
			queueChanged(g, sess)
		}
	}()
	queuesMu.Lock()
	defer queuesMu.Unlock()
	n := 0
	for k, q := range queues {
		gg, sess, ok := splitSessKey(k)
		if !ok || gg != g || !match(sess) {
			continue
		}
		before := n
	drain:
		for {
			select {
			case job := <-q:
				releaseQueuedBytesLocked(g, len(job.msg))
				dropFifoWaitLocked(k, job.id)
				if job.compact != nil {
					delete(compactPending, k)
				}
				job.done <- fmt.Errorf("group %q %s; queued message discarded", g, verb)
				n++
			default:
				break drain
			}
		}
		for _, job := range steerLanes[k] {
			releaseQueuedBytesLocked(g, len(job.msg))
			job.done <- fmt.Errorf("group %q %s; queued steer discarded", g, verb)
			n++
		}
		delete(steerLanes, k)
		if n > before {
			changed = append(changed, sess)
		}
	}
	return n
}

// sendWorker drains one SESSION's queue, running each of its turns to
// completion before starting the next. One instance per (group, session) →
// order and single-flight within a conversation. How many workers may be
// mid-turn at once is the slot pool's business, not this loop's: sendNow
// blocks on acquireSlot.
// sessionIdleMax is how long a session's queue and worker survive with nothing
// to do. See retireQueue.
const sessionIdleMax = 30 * time.Minute

// retireQueue drops an idle session's queue, and reports whether the worker
// should exit. Takes queuesMu, which enqueue holds across BOTH the map lookup
// and the channel send — so a job cannot slip into a queue that is being
// retired, and a queue with anything buffered is never retired.
func retireQueue(g, session string, q chan sendJob) bool {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	k := sessKey(g, session)
	if len(q) > 0 || (queues[k] == q && len(steerLanes[k]) > 0) {
		return false // work arrived while the timer was firing
	}
	if queues[k] != q {
		return true // already replaced; this worker is the old one
	}
	delete(queues, k)
	delete(steerWake, k)
	return true
}

func sendWorker(g, session string, q chan sendJob, wake <-chan struct{}) {
	// An idle session gives its queue and worker back (audit M54). The session
	// name is caller-chosen and the map had no teardown, so every distinct one
	// ever sent to cost a channel and a goroutine for the daemon's lifetime —
	// and nothing bounded how many a Send-authorized caller could mint. A cap
	// alone would have been the wrong fix: a group that legitimately uses many
	// session names over weeks would wedge on it, whereas reclaiming what is
	// idle bounds the steady state without bounding the vocabulary.
	idle := time.NewTimer(sessionIdleMax)
	defer idle.Stop()
	for {
		// A steer outranks the FIFO. The wake channel holds one token, so two
		// steers that landed during one turn leave a single wake — draining the
		// lane here, not only on wake, is what keeps the second from waiting
		// for an unrelated message.
		if s, ok := popSteer(g, session); ok {
			sendWorkerTurn(g, s)
			continue
		}
		var job sendJob
		select {
		case job = <-q:
			releaseQueuedBytes(g, len(job.msg))
			if job.compact != nil {
				queuesMu.Lock()
				delete(compactPending, sessKey(g, session))
				queuesMu.Unlock()
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(sessionIdleMax)
		case <-wake:
			// A steer landed in this session's lane while the worker was idle
			// (steer.go). An empty lane is a stale wake whose steer the
			// in-flight swap in sendWorkerTurnOnce already took.
			s, ok := popSteer(g, session)
			if !ok {
				continue
			}
			job = s
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(sessionIdleMax)
		case <-idle.C:
			if retireQueue(g, session, q) {
				return
			}
			idle.Reset(sessionIdleMax)
			continue
		}
		sendWorkerTurn(g, job)
	}
}

func sendWorkerTurn(g string, job sendJob) {
	for {
		held, again := sendWorkerTurnOnce(g, job)
		if !again {
			return
		}
		job = held
	}
}

// sendWorkerTurnOnce runs one turn. When a steer is waiting in the session's
// lane at the instant `job` would go in flight, the steer runs INSTEAD and
// `job` comes back as held (again=true) for the caller to run next — that swap
// shares its critical section with the in-flight mark, which is what makes a
// steer atomic against queued messages and cron (steer.go).
func sendWorkerTurnOnce(g string, job sendJob) (held sendJob, again bool) {
	// Re-checked here, not only at enqueue: a job is pulled off the channel
	// before it is recorded in inFlightSess, so one taken in that gap is
	// invisible to dropQueued AND to inFlightSessions and escapes both halves
	// of a stop. Its first act would be sendNow's ensure(), booting the VM the
	// operator just powered off (audit M63).
	queuesMu.Lock()
	barred := groupBarred(g)
	queuesMu.Unlock()
	if barred {
		dropListedJob(g, job)
		job.done <- fmt.Errorf("group %q is stopping; turn discarded", g)
		return
	}
	// Same for a conversation fenced by a stall self-heal could not clear: the
	// fence may have gone up while this job sat in the queue, and starting it
	// would put a second turn alongside a guest worker that never stopped
	// (audit M145).
	if sessionIsWedged(g, job.session) {
		dropListedJob(g, job)
		job.done <- errSessionWedged
		return
	}
	// Reserved-session (goal) turns are re-checked at delivery: the goal
	// may have been paused/interrupted/cancelled while this turn sat
	// queued behind operator chat. See goalTurnShouldRun.
	if isReservedSession(job.session) && !goalTurnShouldRun(g, job.session) {
		dropListedJob(g, job)
		job.done <- fmt.Errorf("goal turn skipped (goal no longer active)")
		return
	}
	k := sessKey(g, job.session)
	if h := preInFlightHook.Load(); h != nil {
		(*h)(g, job)
	}
	queuesMu.Lock()
	// The steer swap (steer.go): checked under the same lock acquisition that
	// marks the turn in flight. steerSession inserts its job and samples
	// inFlightSess under queuesMu too, so every steer either sees THIS turn in
	// flight (and interrupts it) or is seen here (and runs first). There is no
	// third interleaving in which `job` starts ahead of an earlier steer.
	if !job.steer {
		if s, ok := popSteerLocked(g, job.session); ok {
			held, again = job, true
			job = s
		}
	}
	if groupBarred(g) {
		queuesMu.Unlock()
		dropListedJob(g, job)
		job.done <- fmt.Errorf("group %q is stopping; turn discarded", g)
		if again {
			dropListedJob(g, held)
			held.done <- fmt.Errorf("group %q is stopping; turn discarded", g)
		}
		return sendJob{}, false
	}
	inFlightSess[k] = true
	tc := make(chan struct{})
	turnCancels[k] = tc
	jobStartsLocked(k, job)
	queuesMu.Unlock()
	if job.compact == nil {
		queueChanged(g, job.session)
	}
	var err error
	requeued := false
	if job.compact != nil {
		err = runCompactJob(g, job.session, job.compact)
		clearTurnStamp(g, job.session)
		// A mode change cut the compaction (mode_live.go): it is not re-run —
		// the half-done compaction is reported and the operator re-issues it.
		if mr := takeModeRestart(g, job.session); mr != nil {
			mr.markRan() // waits out a cut kill in flight (killCut)
			err = fmt.Errorf("compaction interrupted: mode changed to %s", mr.to)
		}
	} else if job.steer {
		cut := job.steerCut != nil && job.steerCut.Load()
		if cut {
			checkSteerResume(g, job.session)
		}
		// A steer turn is a turn like any other for a live mode change: it
		// re-runs (steer framing kept) under the new mode via runJobTurn.
		sj := job
		sj.msg = frameSteerBy(job.msg, cut, job.steerBy)
		err = runJobTurn(g, sj)
		var rc *steerRefusalCut
		if errors.As(err, &rc) {
			err = rc.mr.refuse
			if requeueRefusedSteer(g, job, rc.mr) {
				emitLogfG("session", g, "info", "[%s] session=%s steer requeued: a refused mode change (%v) cut its turn",
					g, sessionMarkerName(job.session), rc.mr.refuse)
				requeued = true
				queueChanged(g, job.session)
			}
		}
	} else {
		// Re-run under the new mode each time a mode change cuts the turn
		// (mode_live.go); the job — and a goal iteration riding it —
		// completes exactly once (reported below, after the turn retires).
		err = runJobTurn(g, job)
	}
	// Retire the turn BEFORE reporting its result. The other order left a
	// window in which the caller already held the result while the session
	// still looked busy: a steer sent on completion sampled the finished turn
	// as in flight, "interrupted" it (cancel + SIGINT to the guest), and was
	// framed and resume-probed as a resumption of a turn that had in fact
	// completed. The same window let an Interrupt RPC hit a finished turn.
	// A mode re-run (beginModeRerun) installs a fresh cancel channel, so a
	// steer that cut the re-run pinned THAT channel, not tc: retire the
	// session's current turn.
	cur := sessionTurn(g, job.session)
	if cur == nil {
		cur = tc
	}
	dropListedJob(g, job) // its prompt never made it to the log
	retireTurn(g, job.session, cur)
	// Decision requests the turn left waiting stay open in the inbox; their
	// answer comes back as a new turn / goal steer (goal_ask.go).
	detachAsks(g, job.session)
	if requeued {
		// The requeued steer reports its own result on the same done
		// channel when it runs (next, from the head of the lane).
		return held, again
	}
	job.done <- err
	return held, again
}

// retireTurnHeldHook, when set, runs when retireTurn finds the turn pinned by
// a steer that is still signaling it. Test sync point only.
var retireTurnHeldHook atomic.Pointer[func(g, session string)]

// retireTurn clears g/session's in-flight mark for turn tc — but not while a
// steer that cut tc is still delivering its SIGINT. That signal is aimed at
// the SESSION (signalAgent has no notion of turn identity), so a turn that
// ended on its own just as the cut landed must not retire first: the worker
// would start the steer's own turn and the late SIGINT would kill the very
// steer it was sent for. The hold is taken under queuesMu in the same
// critical section as the cut (cancelTurnThen) and re-checked here under the
// same lock as the retire, so no hold slips in between check and retire.
func retireTurn(g, session string, tc chan struct{}) {
	k := sessKey(g, session)
	for {
		queuesMu.Lock()
		if w := turnRetireHolds[tc]; w != nil {
			delete(turnRetireHolds, tc)
			queuesMu.Unlock()
			if h := retireTurnHeldHook.Load(); h != nil {
				(*h)(g, session)
			}
			w.Wait()
			continue
		}
		delete(inFlightSess, k)
		delete(turnCancels, k)
		queuesMu.Unlock()
		return
	}
}

// holdTurnRetireLocked pins turn tc in flight until the returned WaitGroup's
// Done. The caller holds queuesMu and has just cut tc (cancelTurnThen).
func holdTurnRetireLocked(tc chan struct{}) *sync.WaitGroup {
	w := turnRetireHolds[tc]
	if w == nil {
		w = new(sync.WaitGroup)
		turnRetireHolds[tc] = w
	}
	w.Add(1)
	return w
}

// All producers — the gRPC Send handler, the ctl plane, and the scheduler —
// call enqueueSend directly and do not wait on the returned channel: turn
// completion is observed over the Subscribe stream, not the enqueue path. The
// buffered(1) done channel means an unread result never blocks the worker.
