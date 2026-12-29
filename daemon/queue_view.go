package main

// queue_view.go: what waits in a session's queue, for clients to show.
//
// The FIFO is a Go channel, which cannot be looked into. Draining and
// refilling it for a read would work (steer_queued.go does it to promote),
// but a read would then move the jobs it only wants to show. So the FIFO has
// a mirror, fifoWait, and reads touch nothing else.
//
// The worker's receive from the channel is not under queuesMu. A job
// therefore leaves the mirror not when it leaves the channel but when the
// worker, under queuesMu, marks it in flight or discards it. In between the
// job is off the channel and still listed, which is right: it waits. That
// includes a job the worker holds back while a steer runs first
// (sendWorkerTurnOnce). The steer lane is a slice and is read as it is.
//
// A job in flight is not in the chat yet: the VM may boot first, or every
// slot is taken. startingJob holds it until its prompt line shows up in the
// session's log, or its turn retires, so that no client has to show a gap.
//
// Every change ends with a "queue" event on the group's stream. It carries
// no content, only the session: the reader calls the Queue RPC. The event
// follows the "prompt" event of a started job, so a client that reads the
// stream in order has the prompt before the list without it.
//
// Compactions are not prompts: they are never in the mirror, and never listed.

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

const (
	// queueListMax bounds the prompts of one answer. The FIFO holds 64 and
	// the lane 8, so what is cut is counted (QueueResp.more), not hidden.
	queueListMax = 50
	// queueTextMax bounds one prompt's text, queueTextTotal all of them;
	// past that a prompt still gets queueTextMin.
	queueTextMax   = 16 << 10
	queueTextTotal = 128 << 10
	queueTextMin   = 256
)

var (
	// fifoWait mirrors each session's FIFO, oldest first, without
	// compactions. Guarded by queuesMu.
	fifoWait = map[string][]sendJob{}
	// startingJob is each session's job in flight whose prompt is not in the
	// log yet. Guarded by queuesMu.
	startingJob = map[string]sendJob{}

	jobSeq atomic.Uint64
	// jobBoot keeps ids of another daemon run from naming a job of this one.
	jobBoot = time.Now().UnixNano()
)

func newJobID() string { return fmt.Sprintf("%x-%d", jobBoot, jobSeq.Add(1)) }

// dropFifoWaitLocked takes the job out of the mirror. Caller holds queuesMu.
func dropFifoWaitLocked(k, id string) bool {
	for i, j := range fifoWait[k] {
		if j.id != id {
			continue
		}
		if len(fifoWait[k]) == 1 {
			delete(fifoWait, k)
			return true
		}
		// A new slice: a reader's copy shares nothing with it.
		fifoWait[k] = append(append([]sendJob{}, fifoWait[k][:i]...), fifoWait[k][i+1:]...)
		return true
	}
	return false
}

// jobStartsLocked moves the job from waiting to starting. Caller holds queuesMu.
func jobStartsLocked(k string, job sendJob) {
	dropFifoWaitLocked(k, job.id)
	if job.compact == nil {
		startingJob[k] = job
	}
}

// dropListedJob takes a job that will not run, or has run, off the list.
func dropListedJob(g string, job sendJob) {
	k := sessKey(g, job.session)
	queuesMu.Lock()
	gone := dropFifoWaitLocked(k, job.id)
	if j, ok := startingJob[k]; ok && j.id == job.id {
		delete(startingJob, k)
		gone = true
	}
	queuesMu.Unlock()
	if gone {
		queueChanged(g, job.session)
	}
}

// promptLogged: a prompt of the session is in the log, which can only be the
// starting job's, as a session runs one turn at a time.
func promptLogged(g, session string) {
	k := sessKey(g, session)
	queuesMu.Lock()
	_, ok := startingJob[k]
	delete(startingJob, k)
	queuesMu.Unlock()
	if ok {
		queueChanged(g, session)
	}
}

// queueChanged tells the group's subscribers to read the session's queue
// again. The caller must not hold queuesMu.
func queueChanged(g, session string) {
	emit(g, Event{Event: "queue", Session: session})
}

// queuedPrompts counts g's waiting prompts by session, for GroupInfo.
func queuedPrompts(g string) map[string]int32 {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	var out map[string]int32
	add := func(k string, n int) {
		gg, sess, ok := splitSessKey(k)
		if !ok || gg != g || n == 0 {
			return
		}
		if out == nil {
			out = map[string]int32{}
		}
		out[sess] += int32(n) // bounded by the queue depth
	}
	for k, w := range fifoWait {
		add(k, len(w))
	}
	for k, w := range steerLanes {
		add(k, len(w))
	}
	return out
}

// listQueue is the session's prompts in the order they run: the one that
// starts, the steers, the FIFO.
func listQueue(g, session string) (prompts []*pb.QueuedPrompt, more int) {
	k := sessKey(g, session)
	queuesMu.Lock()
	var jobs []sendJob
	first, starting := startingJob[k]
	if starting {
		jobs = append(jobs, first)
	}
	jobs = append(append(jobs, steerLanes[k]...), fifoWait[k]...)
	queuesMu.Unlock()
	if n := len(jobs); n > queueListMax {
		jobs, more = jobs[:queueListMax], n-queueListMax
	}
	left := queueTextTotal
	for i, j := range jobs {
		by := j.by
		if by == "" && j.steer {
			by = "operator" // a coordinator's steer names itself (steerBy)
		}
		// Cut before sanitize, which reads all it is given.
		text := truncateRunes(j.msg, max(queueTextMin, min(queueTextMax, left)))
		left -= len(text)
		prompts = append(prompts, &pb.QueuedPrompt{
			Id: j.id, Text: sanitize(text), Truncated: len(text) < len(j.msg), Bytes: int64(len(j.msg)),
			Ts: float64(j.at.UnixMilli()) / 1000, Steer: j.steer, Image: j.image, By: sanitize(by),
			Starting: starting && i == 0,
		})
	}
	return prompts, more
}

// Queue lists the prompts that wait in one session. Reading them is reading
// the conversation: the verb is `history` (auth.go fileVerb).
func (s *kotoServer) Queue(ctx context.Context, r *pb.QueueReq) (*pb.QueueResp, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if !validGroupName(r.Group) {
		return &pb.QueueResp{Error: "invalid group name"}, nil
	}
	session, err := normalizeSession(r.Session)
	if err != nil {
		return &pb.QueueResp{Error: err.Error()}, nil
	}
	prompts, more := listQueue(r.Group, session)
	return &pb.QueueResp{Ok: true, Prompts: prompts, More: int32(more)}, nil
}
