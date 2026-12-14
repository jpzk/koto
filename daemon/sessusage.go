package main

// sessusage.go: the last provider call's token usage PER CHAT SESSION, which
// is what the TUI's ctx (context fill) and cache chips show.
//
// Source: the guest's turn stream. The harness reports each call's usage on
// its own stdout (claude: stream_event message_start), fc-agent forwards it as
// TurnFrame.usage on the stream of the turn it belongs to, and readTurnStream
// knows that stream's group and session from the slot it was handed out on
// (fcConsumeExpectedTurnBound). So the attribution is exact even with several
// sessions of one group running turns at once.
//
// Not the proxy: metrics.jsonl records every call too, but only per group (it
// cannot tell which session made a call), so "the group's newest record" is
// whichever session, goal worker or job called last. That remains the answer
// for a MetricsReq without a session (old clients).
//
// In memory only: after a daemon restart a session shows no usage until its
// next call, which is honest (blank) rather than stale.

import (
	"sync"
	"time"

	"koto-protocol/pb"
)

// sessUsageMaxTokens clamps each guest-reported count (untrusted input): far
// above any real context window, low enough that sums cannot overflow.
const sessUsageMaxTokens = 100_000_000

// sessUsageMax bounds the table. Sessions are bounded per group by the
// registry, but goal sessions come and go; past the cap the oldest entry goes.
const sessUsageMax = 4096

type sessUsageKey struct{ g, s string }

type sessUsageRec struct {
	usage map[string]any
	ts    time.Time
}

var (
	sessUsageMu sync.Mutex
	sessUsageM  = map[sessUsageKey]sessUsageRec{}
)

func clampTok(v int64) int64 {
	if v < 0 {
		return 0
	}
	if v > sessUsageMaxTokens {
		return sessUsageMaxTokens
	}
	return v
}

// recordSessionUsage stores one call's usage as session s of group g's latest.
// s is the canonical session name ("" = default).
func recordSessionUsage(g, s string, u *pb.TurnUsage) {
	if u == nil {
		return
	}
	rec := sessUsageRec{ts: time.Now(), usage: map[string]any{
		// float64, like a usage map decoded from metrics.jsonl, so clients
		// read both the same way.
		"input_tokens":                float64(clampTok(u.InputTokens)),
		"output_tokens":               float64(clampTok(u.OutputTokens)),
		"cache_read_input_tokens":     float64(clampTok(u.CacheReadInputTokens)),
		"cache_creation_input_tokens": float64(clampTok(u.CacheCreationInputTokens)),
	}}
	sessUsageMu.Lock()
	defer sessUsageMu.Unlock()
	k := sessUsageKey{g, s}
	if _, ok := sessUsageM[k]; !ok && len(sessUsageM) >= sessUsageMax {
		var oldK sessUsageKey
		var oldT time.Time
		first := true
		for kk, r := range sessUsageM {
			if first || r.ts.Before(oldT) {
				oldK, oldT, first = kk, r.ts, false
			}
		}
		delete(sessUsageM, oldK)
	}
	sessUsageM[k] = rec
}

// sessionUsage returns a copy of the session's last-call usage and when it
// was recorded.
func sessionUsage(g, s string) (map[string]any, time.Time, bool) {
	sessUsageMu.Lock()
	defer sessUsageMu.Unlock()
	r, ok := sessUsageM[sessUsageKey{g, s}]
	if !ok {
		return nil, time.Time{}, false
	}
	out := make(map[string]any, len(r.usage))
	for k, v := range r.usage {
		out[k] = v
	}
	return out, r.ts, true
}

// forgetSessionUsage drops a session's usage: its context was cleared, so the
// last call no longer describes it.
func forgetSessionUsage(g, s string) {
	sessUsageMu.Lock()
	defer sessUsageMu.Unlock()
	delete(sessUsageM, sessUsageKey{g, s})
}

// sessionMetric is the Metrics answer for one session: the group's newest
// proxy record (rate-limit headers, request id, path: account- or group-wide
// facts) with "usage" replaced by the session's own last call, or removed
// when the session has none, never another session's.
func sessionMetric(g, s string) map[string]any {
	base := latestMetric(g)
	out := make(map[string]any, len(base)+3)
	for k, v := range base {
		out[k] = v
	}
	out["group"] = g
	out["session"] = s
	delete(out, "usage")
	if u, ts, ok := sessionUsage(g, s); ok {
		out["usage"] = u
		out["usage_ts"] = float64(ts.UnixNano()) / 1e9
	}
	return out
}
