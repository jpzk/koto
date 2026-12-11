package main

// Regression tests for the guest-hang-up spend gap (proxy_drain.go): a guest
// that closes its connection after the content but before the usage trailer
// must still be charged for the answer the provider generated.

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// drainUpstream streams pre, then waits (400ms, or until the proxy cancels;
// forever when hold) before streaming post. canceled records a cancel.
func drainUpstream(t *testing.T, pre, post []string, hold bool, canceled *atomic.Bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fl := w.(http.Flusher)
		for _, l := range pre {
			fmt.Fprintf(w, "%s\n\n", l)
			fl.Flush()
		}
		wait := time.After(400 * time.Millisecond)
		if hold {
			wait = nil
		}
		select {
		case <-r.Context().Done():
			canceled.Store(true)
			return
		case <-wait:
		}
		for _, l := range post {
			fmt.Fprintf(w, "%s\n\n", l)
			fl.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// drainGuest POSTs through a real listener (so a client close cancels the
// handler's context), reads SSE until stopAt (EOF when ""), hangs up, and
// waits for the proxy handler to return.
func drainGuest(t *testing.T, path, body, stopAt string) {
	t.Helper()
	done := make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		(&handler{group: "tg"}).ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	req, _ := http.NewRequest(http.MethodPost, front.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer proxied")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if stopAt != "" && strings.Contains(sc.Text(), stopAt) {
			break
		}
	}
	resp.Body.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("proxy handler did not return")
	}
}

type drainLeg struct {
	name, path, body, stopAt string
	pre, post                []string
	setup                    func(t *testing.T, upstreamURL string) budgetKey
}

func drainLegs() []drainLeg {
	return []drainLeg{
		{
			name: "venice", path: "/v1/chat/completions", body: `{"model":"m","stream":true}`, stopAt: `"finish_reason":"stop"`,
			pre: []string{
				`data: {"choices":[{"delta":{"content":"aaaa"}}]}`,
				`data: {"choices":[{"delta":{"content":"bbbb"}}]}`,
				`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			},
			post: []string{
				`data: {"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":50000}}`,
				`data: [DONE]`,
			},
			setup: func(t *testing.T, u string) budgetKey {
				_ = claudeCapsEnv(t, providerVenice)
				capsTestEnv(t)
				if err := os.WriteFile(veniceKeyPath(), []byte("venice-test-key\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				veniceUpstream = u
				return budgetKey{providerVenice, budgetAuthAPIKey}
			},
		},
		{
			name: "anthropic", path: "/v1/messages", body: `{"model":"claude-x","stream":true,"max_tokens":64000,"messages":[]}`, stopAt: "content_block_stop",
			pre: []string{
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"aaaa\"}}",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}",
			},
			post: []string{
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":50000}}",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}",
			},
			setup: func(t *testing.T, u string) budgetKey {
				_ = claudeCapsEnv(t, providerClaude)
				capsTestEnv(t)
				envAPIKey = "test-api-key-not-real"
				upstream = u
				return budgetKeyFor(providerClaude)
			},
		},
		{
			name: "openai", path: "/v1/responses", body: `{"model":"gpt-x","stream":true}`, stopAt: "response.output_text.done",
			pre: []string{
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"aaaa\"}",
				"event: response.output_text.done\ndata: {\"type\":\"response.output_text.done\",\"text\":\"aaaa\"}",
			},
			post: []string{
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":50000}}}",
			},
			setup: func(t *testing.T, u string) budgetKey {
				_ = claudeCapsEnv(t, providerOpenAI)
				capsTestEnv(t)
				pa := openaiAPIUpstream
				t.Cleanup(func() { openaiAPIUpstream = pa })
				if err := os.MkdirAll(openaiCredsDir(), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(openaiAPIKeyPath(), []byte("oai-test-key-not-real\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				openaiAPIUpstream = u + "/v1"
				return budgetKey{providerOpenAI, budgetAuthAPIKey}
			},
		},
	}
}

// A guest that hangs up after the content is charged the full usage the
// trailer reports: the proxy keeps reading upstream after the disconnect.
func TestProxyGuestHangupStillChargesUsage(t *testing.T) {
	for _, leg := range drainLegs() {
		t.Run(leg.name, func(t *testing.T) {
			var canceled atomic.Bool
			srv := drainUpstream(t, leg.pre, leg.post, false, &canceled)
			k := leg.setup(t, srv.URL)
			drainGuest(t, leg.path, leg.body, "")
			honest := budgetSpendTotalsFor(k).DayTok
			if honest != 51000 {
				t.Fatalf("read-to-EOF recorded %d tokens, want 51000", honest)
			}
			drainGuest(t, leg.path, leg.body, leg.stopAt)
			hangup := budgetSpendTotalsFor(k).DayTok - honest
			if hangup != honest {
				t.Fatalf("guest hang-up before the usage trailer recorded %d tokens, want %d (upstream canceled=%v)",
					hangup, honest, canceled.Load())
			}
		})
	}
}

// The drain is bounded (M92 stays intact): an upstream that never sends its
// trailer is cancelled proxyDrainGrace after the guest left, and the request
// is charged an estimate instead of 0.
func TestProxyGuestHangupDrainIsBounded(t *testing.T) {
	old := proxyDrainGrace
	proxyDrainGrace = 200 * time.Millisecond
	t.Cleanup(func() { proxyDrainGrace = old })
	for _, leg := range drainLegs() {
		t.Run(leg.name, func(t *testing.T) {
			var canceled atomic.Bool
			srv := drainUpstream(t, leg.pre, nil, true, &canceled)
			k := leg.setup(t, srv.URL)
			start := time.Now()
			drainGuest(t, leg.path, leg.body, leg.stopAt)
			if el := time.Since(start); el > 3*time.Second {
				t.Fatalf("handler returned %v after the hang-up; the drain is not bounded", el)
			}
			deadline := time.Now().Add(2 * time.Second)
			for !canceled.Load() && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if !canceled.Load() {
				t.Fatal("upstream request was not cancelled after the drain grace")
			}
			if got := budgetSpendTotalsFor(k).DayTok; got <= 0 {
				t.Fatalf("a stream cut before its trailer recorded %d tokens, want an estimate > 0", got)
			}
		})
	}
}

func TestProxyChargeUnfinished(t *testing.T) {
	mk := func() map[string]any { return map[string]any{"input_tokens": 1000, "output_tokens": 1} }
	cases := []struct {
		name   string
		t      relayTally
		status int
		in     int
		out    int
		est    bool
	}{
		{"final trailer seen", relayTally{streamed: true, final: true, dataBytes: 4000}, 200, 1000, 1, false},
		{"not a stream", relayTally{dataBytes: 4000}, 200, 1000, 1, false},
		{"upstream error", relayTally{streamed: true, dataBytes: 4000}, 500, 1000, 1, false},
		{"cut stream raises output", relayTally{streamed: true, dataBytes: 4000}, 200, 1000, 1000, true},
		{"never lowers", relayTally{streamed: true, dataBytes: 2}, 200, 1000, 1, true},
	}
	for _, c := range cases {
		u := mk()
		est := proxyChargeUnfinished(u, c.t, c.status, 400, 0)
		in, _ := anyAsInt(u["input_tokens"])
		out, _ := anyAsInt(u["output_tokens"])
		if est != c.est || int(in) != c.in || int(out) != c.out {
			t.Errorf("%s: est=%v in=%d out=%d, want est=%v in=%d out=%d", c.name, est, in, out, c.est, c.in, c.out)
		}
	}
	// No usage at all (venice without include_usage): both sides estimated.
	u := map[string]any{}
	if !proxyChargeUnfinished(u, relayTally{streamed: true, dataBytes: 400}, 200, 4000, 0) {
		t.Fatal("no estimate for a stream without usage")
	}
	if in, _ := anyAsInt(u["input_tokens"]); in != 1000 {
		t.Errorf("input estimate %d, want 1000", in)
	}
	if out, _ := anyAsInt(u["output_tokens"]); out != 100 {
		t.Errorf("output estimate %d, want 100", out)
	}
}

// A cut stream's output estimate covers the declared output limit: reasoning
// tokens are billed as output but never streamed as payload.
func TestProxyChargeUnfinishedUsesDeclaredLimit(t *testing.T) {
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"model":"m","max_output_tokens":32000}`, 32000},
		{`{"model":"m","max_tokens":8192}`, 8192},
		{`{"model":"m","max_completion_tokens":4096,"max_tokens":100}`, 4096},
		{`{"model":"m"}`, 0},
		{`{"model":"m","max_tokens":-5}`, 0},
		{`{"model":"m","max_tokens":1e40}`, 0},
		{`not json`, 0},
	} {
		if got := proxyRequestMaxOutput([]byte(c.body)); got != c.want {
			t.Errorf("proxyRequestMaxOutput(%s) = %d, want %d", c.body, got, c.want)
		}
	}
	if got := proxyRequestMaxOutput([]byte(`{"max_tokens":99999999999999}`)); got != 1<<30 {
		t.Errorf("huge limit not clamped: %d", got)
	}
	u := map[string]any{}
	if !proxyChargeUnfinished(u, relayTally{streamed: true, dataBytes: 400}, 200, 400, 32000) {
		t.Fatal("no estimate")
	}
	if out, _ := anyAsInt(u["output_tokens"]); out != 32000 {
		t.Errorf("output estimate %d, want the declared limit 32000", out)
	}
	// The payload estimate still wins when it is larger.
	u = map[string]any{}
	proxyChargeUnfinished(u, relayTally{streamed: true, dataBytes: 400_000}, 200, 400, 1000)
	if out, _ := anyAsInt(u["output_tokens"]); out != 100_000 {
		t.Errorf("output estimate %d, want 100000", out)
	}
	// A trailer that arrived is never replaced.
	u = map[string]any{"output_tokens": 7}
	if proxyChargeUnfinished(u, relayTally{streamed: true, final: true}, 200, 400, 32000) {
		t.Error("estimate applied although the trailer arrived")
	}
}
