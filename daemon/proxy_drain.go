package main

// proxy_drain.go: what happens to an upstream LLM stream once the guest that
// asked for it has gone.
//
// Usage arrives in a trailer (anthropic message_delta, openai
// response.completed, venice's final chunk). Tying the upstream read to the
// guest's request context meant a guest that hung up after the content but
// before the trailer was charged for (almost) nothing, although the provider
// generated and bills the whole answer. The upstream request now runs on a
// context detached from the guest; when the guest goes (its context ends, or
// a write to it fails) the relay keeps READING, without writing, for at most
// proxyDrainGrace and is then cancelled. That keeps the M92 property (a
// departed guest does not keep credentialed work running indefinitely) while
// giving the trailer a bounded chance to arrive. If the stream still ends
// without one, proxyChargeUnfinished books a conservative estimate.

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// proxyDrainGrace bounds how long an upstream stream is read after the guest
// has gone. A var only so tests can shrink the clock.
var proxyDrainGrace = 15 * time.Second

// upstreamDrain owns the detached upstream context of one proxied request.
type upstreamDrain struct {
	ctx       context.Context
	cancel    context.CancelFunc
	stopGuest func() bool
	once      sync.Once
	gone      atomic.Bool
	mu        sync.Mutex
	timer     *time.Timer
}

// newUpstreamDrain returns a context for the upstream request that carries
// guest's values (otel) but not its cancellation. Call close when the handler
// is done with the upstream response.
func newUpstreamDrain(guest context.Context) *upstreamDrain {
	ctx, cancel := context.WithCancel(context.WithoutCancel(guest))
	d := &upstreamDrain{ctx: ctx, cancel: cancel}
	d.stopGuest = context.AfterFunc(guest, d.guestGone)
	return d
}

// guestGone starts the bounded drain: the upstream context is cancelled
// proxyDrainGrace from the first call. Idempotent; nil-safe.
func (d *upstreamDrain) guestGone() {
	if d == nil {
		return
	}
	d.once.Do(func() {
		d.gone.Store(true)
		d.mu.Lock()
		d.timer = time.AfterFunc(proxyDrainGrace, d.cancel)
		d.mu.Unlock()
	})
}

// isGone reports whether the guest has gone (context ended or write failed).
func (d *upstreamDrain) isGone() bool { return d != nil && d.gone.Load() }

func (d *upstreamDrain) close() {
	if d == nil {
		return
	}
	d.stopGuest()
	d.mu.Lock()
	if d.timer != nil {
		d.timer.Stop()
	}
	d.mu.Unlock()
	d.cancel()
}

// relayTally is what a streaming relay saw, for proxyChargeUnfinished.
type relayTally struct {
	streamed  bool // the response was an event stream
	final     bool // the usage-bearing trailer was parsed
	dataBytes int  // bytes of SSE data payload read from upstream
}

// proxyChargeUnfinished books a conservative estimate for a successful stream
// that ended without its usage trailer (guest hang-up past the drain grace,
// upstream cut, provider that omits usage): about 4 bytes per token for the
// request body (input) and the streamed data payload (output; JSON framing
// makes this an over-count). Never lowers a figure the stream did report.
// Returns whether an estimate was applied.
func proxyChargeUnfinished(usage map[string]any, t relayTally, status, reqBytes int) bool {
	if !t.streamed || t.final || status < 200 || status >= 300 {
		return false
	}
	raise := func(k string, est int) {
		if v, ok := anyAsInt(usage[k]); ok && int(v) >= est {
			return
		}
		usage[k] = est
	}
	raise("input_tokens", (reqBytes+3)/4)
	raise("output_tokens", (t.dataBytes+3)/4)
	return true
}

// proxyRelayLine writes one SSE line (plus newline) to the guest and flushes.
// A failed write means the guest has gone: with a drain (d) the relay starts
// the bounded drain and reports true so the caller keeps reading upstream for
// the usage trailer; without one it reports false (stop, the old behaviour).
// Once the guest has gone nothing more is written.
func proxyRelayLine(out *proxyStallWriter, flusher http.Flusher, line []byte, d *upstreamDrain) bool {
	if d.isGone() {
		return true
	}
	if _, err := out.Write(append(line, '\n')); err != nil {
		if d == nil {
			return false
		}
		d.guestGone()
		return true
	}
	if flusher != nil {
		flusher.Flush()
	}
	return true
}

// proxyNoteUnfinished applies proxyChargeUnfinished and tells the operator's
// log when an estimate was booked.
func proxyNoteUnfinished(group string, usage map[string]any, t relayTally, status, reqBytes int, d *upstreamDrain) {
	if proxyChargeUnfinished(usage, t, status, reqBytes) {
		emitLogfG("llm", group, "warn",
			"[%s] stream ended without its usage trailer (guest gone=%v); charged an estimate of %v in / %v out tokens",
			group, d.isGone(), usage["input_tokens"], usage["output_tokens"])
	}
}
