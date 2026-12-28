package main

// F6: the export-error rate limiter is per signal. A burst of metrics/logs
// export failures must not hide the first trace export failure (and vice
// versa), repeats within a signal are still suppressed, and no header/token
// value reaches the output on any of these paths.

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const errLimitSecret = "errlimit-PLANTED-F6-feedbeef"

// errLimitSetup plants header/userinfo secrets, loads them into the redactor,
// and returns a private limiter with a one-hour window on a fake clock. Using
// a private instance matters: the process-global handler (otelErrLim) also
// receives late export errors from other tests' still-retrying pipelines
// (see the blackhole test), which used to change the counts asserted here.
func errLimitSetup(t *testing.T) (*otelErrLimiter, *fakeClock) {
	t.Helper()
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "authorization=Bearer%20"+errLimitSecret)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://koto:"+errLimitSecret+"@127.0.0.1:1")
	sec := otelSecretsFrom(os.Getenv)
	otelSecrets.Store(&sec)
	t.Cleanup(func() { otelSecrets.Store(nil) })
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	return newOtelErrLimiter(time.Hour, clk.Now), clk
}

// fakeClock is a manually advanced clock for otelErrLimiter.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// Shaped like the real SDK errors (see otelErrSignal), each quoting the
// secret the way a collector's 401 body or the exporter's URL would.
func errTrace(id string) error {
	return fmt.Errorf("traces export: failed to send to http://koto:%s@127.0.0.1:1/v1/traces: 401 Unauthorized (body: bad token Bearer %s) [%s]",
		errLimitSecret, errLimitSecret, id)
}

func errMetrics(id string) error {
	return fmt.Errorf("failed to upload metrics: failed to send metrics to http://koto:%s@127.0.0.1:1/v1/metrics: 401 Unauthorized (body: Bearer %s) [%s]",
		errLimitSecret, errLimitSecret, id)
}

func errLogs(id string) error {
	return fmt.Errorf("failed to send logs to http://koto:%s@127.0.0.1:1/v1/logs: 401 Unauthorized (body: Bearer %s) [%s]",
		errLimitSecret, errLimitSecret, id)
}

func errLimitCheck(t *testing.T, out string, want, notWant []string) {
	t.Helper()
	if strings.Contains(out, errLimitSecret) {
		t.Fatalf("header/token secret leaked into daemon output:\n%s", out)
	}
	if !strings.Contains(out, otelRedacted) {
		t.Fatalf("expected %q in output (redaction path not exercised?):\n%s", otelRedacted, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("expected %q in daemon output (suppressed by another signal's limiter?):\n%s", w, out)
		}
	}
	for _, n := range notWant {
		if strings.Contains(out, n) {
			t.Errorf("%q should have been rate-limited:\n%s", n, out)
		}
	}
}

func TestOtelErrLimitTraceNotHiddenByMetricsLogs(t *testing.T) {
	lim, _ := errLimitSetup(t)
	stop := captureDaemonOutput(t)
	for i := 0; i < 20; i++ {
		lim.handle(errMetrics(fmt.Sprintf("m%d", i)))
		lim.handle(errLogs(fmt.Sprintf("l%d", i)))
	}
	lim.handle(errTrace("t0"))
	lim.handle(errTrace("t1"))
	out := stop()
	errLimitCheck(t, out,
		[]string{"[m0]", "[l0]", "traces export: failed to send to", "[t0]"},
		[]string{"[m1]", "[l1]", "[m19]", "[l19]", "[t1]"})
}

func TestOtelErrLimitMetricsLogsNotHiddenByTraces(t *testing.T) {
	lim, _ := errLimitSetup(t)
	stop := captureDaemonOutput(t)
	for i := 0; i < 20; i++ {
		lim.handle(errTrace(fmt.Sprintf("t%d", i)))
	}
	lim.handle(errMetrics("m0"))
	lim.handle(errLogs("l0"))
	lim.handle(errors.New("rpc error: code = Unauthenticated desc = Bearer " + errLimitSecret + " [o0]"))
	out := stop()
	errLimitCheck(t, out,
		[]string{"[t0]", "failed to upload metrics", "[m0]", "failed to send logs", "[l0]", "[o0]"},
		[]string{"[t1]", "[t19]"})
}
