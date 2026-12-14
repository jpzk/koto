package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"koto-protocol/pb"
)

func resetSessUsage(t *testing.T) {
	t.Helper()
	sessUsageMu.Lock()
	sessUsageM = map[sessUsageKey]sessUsageRec{}
	sessUsageMu.Unlock()
	t.Cleanup(func() {
		sessUsageMu.Lock()
		sessUsageM = map[sessUsageKey]sessUsageRec{}
		sessUsageMu.Unlock()
	})
}

func usageCtx(m map[string]any) int64 {
	u, _ := m["usage"].(map[string]any)
	if u == nil {
		return -1
	}
	f := func(k string) int64 { v, _ := u[k].(float64); return int64(v) }
	return f("input_tokens") + f("cache_read_input_tokens") + f("cache_creation_input_tokens")
}

// The usage frame of a turn stream is recorded under the group+session the
// slot was handed out for, and two sessions of one group keep their own
// value: the bug was that both showed the group's newest proxy record.
func TestSessionUsageFromTurnStream(t *testing.T) {
	fcHarness(t)
	quietLogAlerts(t)
	resetApprovals(t)
	resetSessUsage(t)
	for i, c := range []struct {
		sess string
		ctx  int64
	}{{"", 20_000}, {"lab", 120_000}} {
		r := newLiveRig(t, i+1, c.sess)
		r.send(&pb.TurnFrame{Kind: &pb.TurnFrame_Usage{Usage: &pb.TurnUsage{
			InputTokens: 10, CacheReadInputTokens: c.ctx - 10, OutputTokens: 7}}})
		r.end()
	}
	for _, c := range []struct {
		sess string
		want int64
	}{{"", 20_000}, {"lab", 120_000}} {
		u, _, ok := sessionUsage("tg", c.sess)
		if !ok {
			t.Fatalf("session %q: no usage recorded", c.sess)
		}
		if got := usageCtx(map[string]any{"usage": u}); got != c.want {
			t.Errorf("session %q: ctx tokens %d, want %d", c.sess, got, c.want)
		}
	}
	if _, _, ok := sessionUsage("tg", "other"); ok {
		t.Error("a session that made no call has usage")
	}
}

// Metrics with a session answers that session's usage (or none); without a
// session it is the old per-group answer, the newest proxy record.
func TestMetricsPerSession(t *testing.T) {
	fcHarness(t)
	quietLogAlerts(t)
	resetSessUsage(t)
	prev := METRICS
	METRICS = filepath.Join(HERE, "metrics.jsonl")
	t.Cleanup(func() { METRICS = prev })
	// The proxy's newest record for the group: whoever called last (here a
	// third session's 150k call), with the account rate-limit headers.
	rec := `{"group":"tg","path":"/v1/messages","status":200,"ratelimit":{"anthropic-ratelimit-unified-5h-utilization":"0.4"},"usage":{"input_tokens":1,"cache_read_input_tokens":149999,"cache_creation_input_tokens":0}}` + "\n"
	if err := os.WriteFile(METRICS, []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	recordSessionUsage("tg", "", &pb.TurnUsage{InputTokens: 20_000})
	recordSessionUsage("tg", "lab", &pb.TurnUsage{CacheReadInputTokens: 120_000})
	s := &kotoServer{}
	get := func(sess string) map[string]any {
		t.Helper()
		r, err := s.Metrics(context.Background(), &pb.MetricsReq{Group: "tg", Session: sess})
		if err != nil || !r.Ok {
			t.Fatalf("Metrics(%q): %v %v", sess, err, r.GetError())
		}
		return r.Metric.AsMap()
	}
	for _, c := range []struct {
		sess string
		want int64
	}{{"", 150_000}, {"-", 20_000}, {"default", 20_000}, {"lab", 120_000}, {"idle", -1}} {
		m := get(c.sess)
		if got := usageCtx(m); got != c.want {
			t.Errorf("Metrics(session=%q) ctx tokens = %d, want %d", c.sess, got, c.want)
		}
		rl, _ := m["ratelimit"].(map[string]any)
		if rl["anthropic-ratelimit-unified-5h-utilization"] != "0.4" {
			t.Errorf("Metrics(session=%q) lost the group's ratelimit: %v", c.sess, m["ratelimit"])
		}
	}
	if r, _ := s.Metrics(context.Background(), &pb.MetricsReq{Group: "tg", Session: "../x"}); r.GetOk() {
		t.Error("an invalid session name was accepted")
	}
	forgetSessionUsage("tg", "lab")
	if got := usageCtx(get("lab")); got != -1 {
		t.Errorf("after the session's context was cleared, usage = %d, want none", got)
	}
}

// Guest-reported counts are clamped, and the table is bounded.
func TestSessionUsageBounds(t *testing.T) {
	resetSessUsage(t)
	recordSessionUsage("tg", "x", &pb.TurnUsage{InputTokens: -5, CacheReadInputTokens: 1 << 62})
	u, _, _ := sessionUsage("tg", "x")
	if u["input_tokens"].(float64) != 0 || u["cache_read_input_tokens"].(float64) != sessUsageMaxTokens {
		t.Fatalf("not clamped: %v", u)
	}
	for i := 0; i < sessUsageMax+10; i++ {
		recordSessionUsage("g", string(rune('a'+i%26))+time.Duration(i).String(), &pb.TurnUsage{InputTokens: 1})
	}
	sessUsageMu.Lock()
	n := len(sessUsageM)
	sessUsageMu.Unlock()
	if n > sessUsageMax {
		t.Fatalf("table holds %d entries, cap %d", n, sessUsageMax)
	}
}
