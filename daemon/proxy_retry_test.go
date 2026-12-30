package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Tests for the 2026-12-03 transient-proxy-error fix: pre-send transport
// errors (DNS / dial) are retried with a bounded backoff, post-write errors
// never are, and a 401 on the OAuth leg gets at most one refresh-retry.

func fastTransportRetry(t *testing.T) {
	t.Helper()
	p := transportRetryUnit
	transportRetryUnit = 10 * time.Millisecond
	t.Cleanup(func() { transportRetryUnit = p })
}

// flakyDialClient fails the first n dials with mkErr, then dials for real.
func flakyDialClient(n int64, dials *atomic.Int64, mkErr func(addr string) error) *http.Client {
	var d net.Dialer
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if dials.Add(1) <= n {
				return nil, mkErr(addr)
			}
			return d.DialContext(ctx, network, addr)
		},
	}
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func misbehavingDNS(string) error {
	// Exactly the 2026-12-03 failure: the host's stub resolver hiccups.
	return &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{
		Err: "server misbehaving", Name: "api.anthropic.com", Server: "127.0.0.53:53", IsTemporary: true,
	}}
}

func okUpstream(t *testing.T, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTransportRetryDNSTwiceThen200(t *testing.T) {
	fastTransportRetry(t)
	var hits, dials atomic.Int64
	up := okUpstream(t, &hits)
	client := flakyDialClient(2, &dials, misbehavingDNS)
	mk := func() (*http.Request, error) {
		return http.NewRequestWithContext(context.Background(), http.MethodPost, up.URL+"/v1/messages", strings.NewReader(`{}`))
	}
	resp, err := doWithRetry(context.Background(), client, "tg", mk)
	if err != nil {
		t.Fatalf("DNS hiccup x2 not ridden out: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	if dials.Load() != 3 || hits.Load() != 1 {
		t.Fatalf("dials=%d hits=%d, want 3 dials / 1 upstream hit", dials.Load(), hits.Load())
	}
}

// A real ECONNREFUSED from a closed port, twice, then the live upstream.
func TestTransportRetryConnRefusedThen200(t *testing.T) {
	fastTransportRetry(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := l.Addr().String()
	l.Close()
	var hits, dials atomic.Int64
	up := okUpstream(t, &hits)
	var d net.Dialer
	client := flakyDialClient(2, &dials, func(string) error {
		_, err := d.Dial("tcp", dead)
		if err == nil {
			return errors.New("closed port accepted a connection")
		}
		return err
	})
	mk := func() (*http.Request, error) { return http.NewRequest(http.MethodGet, up.URL, nil) }
	resp, err := doWithRetry(context.Background(), client, "tg", mk)
	if err != nil {
		t.Fatalf("connection refused x2 not ridden out: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("status %d hits %d", resp.StatusCode, hits.Load())
	}
}

// The budget is bounded: a resolver that never recovers fails the request
// after maxTransportRetries retries, with the original error.
// It runs on synctest's clock with the real unit: the budget is wall time, so on a
// loaded machine a 10 ms unit ran out (15 of 20 units are sleeps) one retry early.
func TestTransportRetryBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int64
		client := flakyDialClient(1<<30, &dials, misbehavingDNS)
		mk := func() (*http.Request, error) { return http.NewRequest(http.MethodGet, "http://upstream.test/", nil) }
		_, err := doWithRetry(context.Background(), client, "tg", mk)
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) {
			t.Fatalf("err = %v, want the DNS error", err)
		}
		if got := dials.Load(); got != maxTransportRetries+1 {
			t.Fatalf("dials = %d, want %d", got, maxTransportRetries+1)
		}
	})
}

// Once a request byte may have left the host, nothing is retried even if the
// error LOOKS pre-send: the httptrace write signal wins over the error class.
type writeThenFailRT struct{ calls atomic.Int64 }

func (rt *writeThenFailRT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.calls.Add(1)
	if tr := httptrace.ContextClientTrace(req.Context()); tr != nil && tr.WroteHeaders != nil {
		tr.WroteHeaders()
	}
	return nil, misbehavingDNS("")
}

func TestTransportNoRetryAfterWriteSignal(t *testing.T) {
	fastTransportRetry(t)
	rt := &writeThenFailRT{}
	mk := func() (*http.Request, error) {
		return http.NewRequest(http.MethodPost, "http://upstream.test/", strings.NewReader("x"))
	}
	if _, err := doWithRetry(context.Background(), &http.Client{Transport: rt}, "tg", mk); err == nil {
		t.Fatal("want the error surfaced")
	}
	if rt.calls.Load() != 1 {
		t.Fatalf("retried %d times after request bytes were written", rt.calls.Load()-1)
	}
}

// End to end through the proxy handler: the upstream reads the whole request
// and then drops the connection. The request reached the upstream, so the
// proxy must NOT re-send it (duplicate generation) — the guest gets a 502.
func TestProxyPostWriteErrorNoRetry502(t *testing.T) {
	fastTransportRetry(t)
	claudeCapsEnv(t, providerClaude)
	capsTestEnv(t)
	t.Setenv("KOTO_UPSTREAM", "")
	writeOAuthCred(t, "tok-live")
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hits.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	upstream = srv.URL
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502; body %s", rec.Code, rec.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream saw %d requests — a post-write error was retried", hits.Load())
	}
}

// The guest disconnecting during a transport backoff ends the wait at once.
func TestTransportRetryCtxCancelDuringBackoff(t *testing.T) {
	p := transportRetryUnit
	transportRetryUnit = 2 * time.Second // a backoff the test must not sit through
	t.Cleanup(func() { transportRetryUnit = p })
	var dials atomic.Int64
	client := flakyDialClient(1<<30, &dials, misbehavingDNS)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mk := func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, "http://upstream.test/", nil)
	}
	done := make(chan error, 1)
	go func() {
		_, err := doWithRetry(ctx, client, "tg", mk)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for dials.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if dials.Load() == 0 {
		t.Fatal("never dialed")
	}
	time.Sleep(20 * time.Millisecond) // now inside the 2s backoff
	t0 := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if el := time.Since(t0); el > 500*time.Millisecond {
			t.Fatalf("returned %s after cancel", el)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("doWithRetry slept through the transport backoff after cancel")
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1 (no attempt after cancel)", dials.Load())
	}
}

func TestPreSendTransportClass(t *testing.T) {
	cases := []struct {
		err  error
		want string
		ok   bool
	}{
		{&net.DNSError{Err: "no such host", Name: "x"}, "dns", true},
		{&net.OpError{Op: "dial", Err: errors.New("i/o timeout")}, "dial", true},
		{errors.New("net/http: TLS handshake timeout"), "tls-handshake-timeout", true},
		{&net.OpError{Op: "read", Err: errors.New("connection reset by peer")}, "", false},
		{io.ErrUnexpectedEOF, "", false},
		{context.Canceled, "", false},
	}
	for _, c := range cases {
		got, ok := preSendTransportClass(c.err)
		if got != c.want || ok != c.ok {
			t.Errorf("%v: got (%q,%v) want (%q,%v)", c.err, got, ok, c.want, c.ok)
		}
	}
}

// ---- 401 refresh-retry (OAuth leg) ----

func writeOAuthCred(t *testing.T, tok string) {
	t.Helper()
	b, _ := json.Marshal(credsFile{ClaudeAiOauth: oauthCreds{
		AccessToken: tok, ExpiresAt: float64(time.Now().Add(time.Hour).UnixMilli()),
	}})
	if err := os.WriteFile(credPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// oauth401Env wires the handler to an upstream that answers 200 only to
// "Bearer <good>" (401 otherwise) and stubs the refresh subprocess.
func oauth401Env(t *testing.T, good string, rotateTo string) (hits, refreshes *atomic.Int64) {
	t.Helper()
	claudeCapsEnv(t, providerClaude)
	capsTestEnv(t)
	t.Setenv("KOTO_UPSTREAM", "")
	hits, refreshes = new(atomic.Int64), new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+good {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"Invalid authentication credentials"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	upstream = srv.URL
	pr, pt, pa := tokenRefresh, oauth401Tried, oauth401TriedAt
	t.Cleanup(func() { tokenRefresh, oauth401Tried, oauth401TriedAt = pr, pt, pa })
	oauth401Tried = ""
	tokenRefresh = func() error {
		refreshes.Add(1)
		if rotateTo != "" {
			writeOAuthCred(t, rotateTo)
		}
		return nil
	}
	return hits, refreshes
}

func TestOAuth401RefreshThen200(t *testing.T) {
	hits, refreshes := oauth401Env(t, "tok-new", "tok-new")
	writeOAuthCred(t, "tok-old")
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 after refresh; body %s", rec.Code, rec.Body.String())
	}
	if refreshes.Load() != 1 || hits.Load() != 2 {
		t.Fatalf("refreshes=%d hits=%d, want 1/2", refreshes.Load(), hits.Load())
	}
}

// The refresh subprocess rotates the token on disk but exits non-zero (e.g.
// killed by the timeout after the write): the rotated token is still used.
func TestOAuth401RefreshErrorButRotatedRetries(t *testing.T) {
	hits, refreshes := oauth401Env(t, "tok-new", "")
	writeOAuthCred(t, "tok-old")
	tokenRefresh = func() error {
		refreshes.Add(1)
		writeOAuthCred(t, "tok-new")
		return errors.New("refresh: signal: killed")
	}
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 with the rotated token; body %s", rec.Code, rec.Body.String())
	}
	if refreshes.Load() != 1 || hits.Load() != 2 {
		t.Fatalf("refreshes=%d hits=%d, want 1/2", refreshes.Load(), hits.Load())
	}
}

// Token on disk already rotated (by someone else) since the request was
// built: retry with it, no refresh subprocess.
func TestOAuth401DiskChangedRetriesWithoutRefresh(t *testing.T) {
	hits, refreshes := oauth401Env(t, "tok-new", "")
	writeOAuthCred(t, "tok-old")
	rec := httptest.NewRecorder()
	h := &handler{group: "tg"}
	// Rotate between authHeaders and the upstream answer: first hit rotates.
	var once atomic.Bool
	prev := upstream
	mid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if once.CompareAndSwap(false, true) {
			writeOAuthCred(t, "tok-new")
		}
		resp, err := http.DefaultTransport.RoundTrip(func() *http.Request {
			out, _ := http.NewRequest(r.Method, prev+r.URL.RequestURI(), r.Body)
			out.Header = r.Header.Clone()
			return out
		}())
		if err != nil {
			w.WriteHeader(599)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(mid.Close)
	upstream = mid.URL
	h.ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if refreshes.Load() != 0 || hits.Load() != 2 {
		t.Fatalf("refreshes=%d hits=%d, want 0/2", refreshes.Load(), hits.Load())
	}
}

func TestOAuth401TwiceSurfaced(t *testing.T) {
	hits, refreshes := oauth401Env(t, "never-valid", "tok-new")
	writeOAuthCred(t, "tok-old")
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want the 401 surfaced", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "authentication_error") {
		t.Fatalf("upstream 401 body not relayed: %s", rec.Body.String())
	}
	if refreshes.Load() != 1 || hits.Load() != 2 {
		t.Fatalf("refreshes=%d hits=%d, want exactly 1 refresh and 1 retry", refreshes.Load(), hits.Load())
	}
}

// Refresh ran but did not rotate: no retry; and the next turn on the same dead
// token does not spawn another refresh inside the cooldown.
func TestOAuth401NoRotationTerminalAndCooldown(t *testing.T) {
	hits, refreshes := oauth401Env(t, "never-valid", "")
	writeOAuthCred(t, "tok-old")
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("turn %d: status %d, want 401", i, rec.Code)
		}
	}
	if refreshes.Load() != 1 || hits.Load() != 2 {
		t.Fatalf("refreshes=%d hits=%d, want 1 refresh / 2 hits (no re-sends)", refreshes.Load(), hits.Load())
	}
}

// API-key legs never refresh or re-send on 401.
func TestAPIKey401NeverRetried(t *testing.T) {
	hits, refreshes := oauth401Env(t, "never-valid", "tok-new")
	writeOAuthCred(t, "tok-old")
	envAPIKey = "sk-ant-api03-RETRYTEST"
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, claudeGuestReq("/v1/messages"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
	if refreshes.Load() != 0 || hits.Load() != 1 {
		t.Fatalf("refreshes=%d hits=%d, want 0/1", refreshes.Load(), hits.Load())
	}
}

// A guest disconnect while the 401-forced refresh is still running must stop
// that request waiting (its proxy slot is released), without a second
// refresh and without a re-send; the refresh itself finishes on its own.
func TestOAuth401CtxCancelDuringRefresh(t *testing.T) {
	hits, refreshes := oauth401Env(t, "tok-new", "")
	writeOAuthCred(t, "tok-old")
	release := make(chan struct{})
	finished := make(chan struct{})
	tokenRefresh = func() error {
		refreshes.Add(1)
		<-release
		close(finished)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	req := claudeGuestReq("/v1/messages").WithContext(ctx)
	go func() {
		for refreshes.Load() == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		(&handler{group: "tg"}).ServeHTTP(rec, req)
		done <- rec.Code
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("request kept waiting on the refresh after the guest cancelled")
	}
	close(release)
	<-finished
	refreshMu.Lock() // the abandoned refresh goroutine has fully finished
	refreshMu.Unlock()
	if refreshes.Load() != 1 || hits.Load() != 1 {
		t.Fatalf("refreshes=%d hits=%d, want 1 refresh and no re-send", refreshes.Load(), hits.Load())
	}
}
