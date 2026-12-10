package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Upstream 429 handling on the claudesdk leg. Anthropic answers a subscription
// (OAuth) request that is not Claude Code's with a 429 carrying NO
// anthropic-ratelimit-* headers — a shape gate, not load. It used to be
// retried 6× with exponential backoff (live sh-live A2: one shell `pi -p`
// kept hitting the shared subscription for 506s). It is final now; a real
// 429 (ratelimit headers present) keeps the retry and its Retry-After.

// upstream429 answers the first n requests with 429 (hdr set on each), then
// 200; it counts every request.
func upstream429(t *testing.T, n int64, hdr map[string]string) *atomic.Int64 {
	t.Helper()
	claudeCapsEnv(t, providerClaude)
	capsTestEnv(t)
	t.Setenv("KOTO_UPSTREAM", "")
	writeOAuthCred(t, "tok-live")
	hits := new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if hits.Add(1) <= n {
			for k, v := range hdr {
				w.Header().Set(k, v)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"Error"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	upstream = srv.URL
	return hits
}

func TestProxy429WithoutRatelimitHeadersNotRetried(t *testing.T) {
	hits := upstream429(t, 1<<30, nil)
	t0 := time.Now()
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want the upstream 429 relayed; body %s", rec.Code, rec.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream saw %d requests — the header-less 429 (shape gate) was retried", hits.Load())
	}
	if el := time.Since(t0); el > 900*time.Millisecond {
		t.Fatalf("returned after %s: it backed off", el)
	}
}

func TestProxy429WithRatelimitHeadersRetried(t *testing.T) {
	hits := upstream429(t, 1, map[string]string{
		"anthropic-ratelimit-unified-status": "rejected",
		"Retry-After":                        "0",
	})
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("status %d after %d upstream requests, want 200 after 2 (one retry of a real 429)", rec.Code, hits.Load())
	}
}

// Retry-After is honoured: waited out when within the proxy's budget, and
// when beyond it the 429 goes to the client at once instead of an early
// re-send.
func TestProxy429RetryAfterHonoured(t *testing.T) {
	hits := upstream429(t, 1, map[string]string{
		"anthropic-ratelimit-requests-remaining": "0",
		"Retry-After":                            "1",
	})
	t0 := time.Now()
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("status %d hits %d", rec.Code, hits.Load())
	}
	if el := time.Since(t0); el < time.Second {
		t.Fatalf("retried after %s, Retry-After said 1s", el)
	}

	hits = upstream429(t, 1<<30, map[string]string{
		"anthropic-ratelimit-requests-remaining": "0",
		"Retry-After":                            "120",
	})
	rec = httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusTooManyRequests || hits.Load() != 1 {
		t.Fatalf("Retry-After 120: status %d hits %d, want the 429 once", rec.Code, hits.Load())
	}
}

func TestRetryDelay(t *testing.T) {
	h := func(v string) http.Header {
		x := http.Header{}
		if v != "" {
			x.Set("Retry-After", v)
		}
		return x
	}
	for _, c := range []struct {
		ra      string
		attempt int
		want    time.Duration
		ok      bool
	}{
		{"", 0, time.Second, true},
		{"", 3, 8 * time.Second, true},
		{"", 9, 30 * time.Second, true},
		{"0", 2, 0, true},
		{"7", 0, 7 * time.Second, true},
		{"30", 0, 30 * time.Second, true},
		{"31", 0, 0, false},
		{"99999999999999999", 0, 0, false},
		{"soon", 1, 2 * time.Second, true},
		{time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat), 0, 0, true},
		{time.Now().Add(10 * time.Minute).UTC().Format(http.TimeFormat), 0, 0, false},
	} {
		got, ok := retryDelay(h(c.ra), c.attempt)
		if got != c.want || ok != c.ok {
			t.Errorf("Retry-After %q attempt %d: (%s,%v), want (%s,%v)", c.ra, c.attempt, got, ok, c.want, c.ok)
		}
	}
}

// Other legs keep their 429 behaviour: the gate is Anthropic's, and only the
// claudesdk leg applies it.
func TestShapeGateOnlyOnAnthropicLeg(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	mk := func() (*http.Request, error) { return http.NewRequest(http.MethodPost, srv.URL, nil) }
	resp, err := doWithRetry(t.Context(), srv.Client(), "tg", mk)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || hits.Load() != 2 {
		t.Fatalf("generic leg: status %d hits %d, want a retried 429", resp.StatusCode, hits.Load())
	}
	for hdr, gate := range map[string]bool{"": true, "anthropic-ratelimit-unified-status": false, "Anthropic-Ratelimit-Tokens-Remaining": false} {
		r := &http.Response{StatusCode: 429, Header: http.Header{}}
		if hdr != "" {
			r.Header.Set(hdr, "x")
		}
		if anthropicShapeGate(r) != gate {
			t.Errorf("header %q: gate %v", hdr, !gate)
		}
	}
	if anthropicShapeGate(&http.Response{StatusCode: 529, Header: http.Header{}}) {
		t.Error("529 is not the shape gate")
	}
}
