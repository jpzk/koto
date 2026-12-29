package main

// steer_queued.go — promote a QUEUED prompt to a steer.
//
// The operator typed ahead while a turn ran; the prompt now waits in the
// session's FIFO. Promoting it means: take that exact job out of the FIFO,
// put it in the steer lane, and cut the in-flight turn — the same thing
// /steer <text> does, except the text is not new: it is the queued job
// itself, done channel and all, so whoever enqueued it (a TUI send, ctl send,
// the scheduler) still gets exactly one result for it.
//
// Atomicity. A client-side "drain, then steer the text" is two daemon calls:
// the finishing turn's worker can pull the message off the FIFO between them
// (it runs twice: once as a plain turn, once as the steer), or the drain can
// discard it and the steer then fail (it is lost). Here the whole promotion is
// ONE queuesMu critical section:
//
//   - enqueue holds queuesMu across its channel send, so nothing is added to
//     the FIFO while we work on it;
//   - the worker's receive from the FIFO is unlocked, so it may take the
//     HEAD while we drain. A channel hands each element to exactly one
//     receiver: a job the worker took is not in our snapshot (we report "no
//     longer queued" if it was the one asked for), and a job we took is not
//     the worker's. Neither path can see a job twice;
//   - the drained jobs other than the promoted one go straight back into the
//     FIFO in their original order before the lock is released. The worker
//     may take the new head the instant it is back — that is just the FIFO
//     running; relative order is unchanged and nothing is skipped;
//   - the promoted job enters the steer lane and the in-flight turn is
//     sampled in that same critical section, exactly as steerSessionBy does,
//     so the steer-vs-in-flight-mark guarantees of steer.go carry over.
//
// Byte accounting: the job's bytes were counted when it was enqueued and are
// released when popSteerLocked takes it from the lane, so moving it between
// the two queues changes nothing.

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
)

// errNoQueued: nothing (or nothing matching) waits in the session's FIFO.
var errNoQueued = errors.New("no queued prompt to promote in this session (it may already have started)")

// steerQueuedHook, when set, runs inside steerQueuedSession's critical
// section after the FIFO snapshot is taken and before it is refilled. Test
// seam only: lets a test widen the window a racing worker could exploit.
var steerQueuedHook atomic.Pointer[func(g, session string)]

// steerQueuedSession promotes the MOST RECENT queued prompt of g/session to a
// steer. match, when non-empty, must equal the queued text exactly (the most
// recent such job is taken): the caller names the prompt it saw, so a stale
// view can never promote a different message. by is the steer's author, as in
// steerSessionBy. The returned text is the promoted prompt.
func steerQueuedSession(g, session, match, by string) (steerResult, string, error) {
	return steerQueuedID(g, session, match, by, "")
}

// steerQueuedID is steerQueuedSession for the job id names (queue_view.go),
// when it is set. The client that shows the queue names the prompt it means:
// two prompts can have the same text. match is then not looked at.
func steerQueuedID(g, session, match, by, id string) (steerResult, string, error) {
	if isReservedSession(session) {
		return steerResult{}, "", errSteerReserved
	}
	k := sessKey(g, session)

	queuesMu.Lock()
	if groupBarred(g) {
		queuesMu.Unlock()
		return steerResult{}, "", fmt.Errorf("group %q is stopping; retry once it is down", g)
	}
	if sessionIsWedged(g, session) {
		queuesMu.Unlock()
		return steerResult{}, "", errSessionWedged
	}
	if len(steerLanes[k]) >= steerLaneMax {
		queuesMu.Unlock()
		return steerResult{}, "", fmt.Errorf("session '%s' already has %d steers pending", sessionMarkerName(session), steerLaneMax)
	}
	q := queues[k]
	if q == nil {
		queuesMu.Unlock()
		return steerResult{}, "", errNoQueued
	}
	// Snapshot the FIFO. Bounded by its capacity: enqueue cannot add while
	// we hold queuesMu, and the worker only ever removes.
	var snap []sendJob
drain:
	for {
		select {
		case j := <-q:
			snap = append(snap, j)
		default:
			break drain
		}
	}
	if h := steerQueuedHook.Load(); h != nil {
		(*h)(g, session)
	}
	pick := -1
	for i := len(snap) - 1; i >= 0; i-- {
		j := snap[i]
		if j.compact != nil || j.steer {
			continue // a compaction is not a prompt; never re-frame one
		}
		if _, _, isCompact := parseCompactCommand(j.msg); isCompact {
			continue
		}
		if id != "" && j.id != id {
			continue
		}
		if id != "" || match == "" || j.msg == match {
			pick = i
			break
		}
	}
	// Refill in order, minus the pick. Capacity is guaranteed: everything
	// here came out of q and nothing else can push while we hold the lock.
	for i, j := range snap {
		if i != pick {
			q <- j
		}
	}
	if pick < 0 {
		queuesMu.Unlock()
		return steerResult{}, "", errNoQueued
	}
	job := snap[pick]
	job.steer = true
	job.steerBy = by
	job.steerCut = new(atomic.Bool)
	// Sampled in the SAME critical section as the insert (steer.go).
	var turn chan struct{}
	if inFlightSess[k] {
		turn = turnCancels[k]
	}
	dropFifoWaitLocked(k, job.id) // from the mirror to the lane, in one step
	steerLanes[k] = append(steerLanes[k], job)
	if h := steerInsertHook.Load(); h != nil {
		(*h)(g, session, turn)
	}
	select {
	case steerWake[k] <- struct{}{}:
	default:
	}
	queuesMu.Unlock()

	queueChanged(g, session)
	emitLogfG("send", g, "info", "steer group=%s session=%s: queued prompt promoted (%d bytes)",
		g, sessionMarkerName(session), len(job.msg))
	return steerCutTurn(g, session, job, turn), job.msg, nil
}

// steerQueuedRequestBy is the validation the entry points share (gRPC Steer
// with queued=true, ctl steer with "queued":true), then steerQueuedSession.
func steerQueuedRequestBy(g, rawSession, match, by, id string) (steerResult, string, error) {
	session, err := normalizeSession(rawSession)
	if err != nil {
		return steerResult{}, "", err
	}
	if isReservedSession(session) {
		return steerResult{}, "", errSteerGoalSession
	}
	if !registeredGroup(g) {
		return steerResult{}, "", fmt.Errorf("no such group %s — spawn it first", g)
	}
	if strings.TrimSpace(match) == "" {
		match = ""
	}
	return steerQueuedID(g, session, match, by, id)
}
