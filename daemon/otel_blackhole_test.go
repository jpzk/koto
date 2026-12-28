package main

// S4: a slow, blackholed or refused OTLP receiver never blocks koto. The
// hooks only touch in-memory SDK state: spans and log records go into the
// batch processors' bounded queues (2048 each by default; full means DROP,
// sdktrace BlockOnQueueFull stays false and sdklog never blocks OnEmit),
// metrics into the in-memory aggregator. Exports run on the processors' own
// goroutines. Shutdown is bounded by otelShutdownTimeout.

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"
)

// blackholeEndpoint accepts TCP connections and never reads or writes: the
// gRPC handshake and every export hang until their own deadlines.
func blackholeEndpoint(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
	})
	return ln.Addr().String()
}

// stalledHTTPEndpoint is a live HTTP server that reads each OTLP/HTTP POST
// in full and then never answers: the slow-collector case for the http
// exporters (TCP and HTTP both healthy, the response just never comes).
func stalledHTTPEndpoint(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		close(release)
		_ = srv.Close()
	})
	return ln.Addr().String()
}

func p99(d []time.Duration) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[(len(s)*99)/100]
}

func sum(d []time.Duration) (s time.Duration) {
	for _, v := range d {
		s += v
	}
	return
}

func heapNow() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// hookLoop runs n iterations of the per-request / per-turn hooks and returns
// per-call durations: logMetric, logAppend (group line + slot lines, both
// disk-backed), the turn span alone (begin, bindSlot, end: memory only) and
// the OTel hooks those disk-backed calls make, called directly (metric
// record + log bridge for both streams: memory only, the pure export cost).
func hookLoop(g string, n int) (dMetric, dAppend, dSpan, dHook []time.Duration) {
	hdr := http.Header{"Request-Id": {"req_1"}}
	usage := map[string]any{"input_tokens": 3, "output_tokens": 5}
	line := []byte("agent output line for the slow receiver test\n")
	for i := 0; i < n; i++ {
		t0 := time.Now()
		logMetric(g, "/v1/messages", 200, hdr, usage, 7*time.Millisecond)
		t1 := time.Now()
		ot := otelTurnBegin(g, fmt.Sprintf("s%d", i%4))
		ot.bindSlot(i % 2)
		t2 := time.Now()
		logAppend(g, line)
		streamLogAppend(slotLogPath(g, i%2), []byte("tool out\nmore\n"))
		t3 := time.Now()
		otelRecordLLM(g, "/v1/messages", 200, "req_1", usage, 7*time.Millisecond)
		otelLogStream(groupLogPath(g), line)
		otelLogStream(slotLogPath(g, i%2), []byte("tool out\nmore\n"))
		t4 := time.Now()
		ot.end(nil)
		t5 := time.Now()
		dMetric = append(dMetric, t1.Sub(t0))
		dAppend = append(dAppend, t3.Sub(t2))
		dSpan = append(dSpan, t2.Sub(t1)+t5.Sub(t4))
		dHook = append(dHook, t4.Sub(t3))
	}
	return
}

// within runs f on its own goroutine and fails the test as soon as f has
// not returned within d. A blocking exporter holds a single call for a
// whole export timeout (with retries: up to a minute; otelInit's own
// startup log line already blocks), so without this watchdog the test
// only fails at go test -timeout. On failure the blocked goroutine is
// leaked; the test is failing anyway.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %v: the exporter blocks the caller", what, d)
	}
}

// hookLoopWithin is hookLoop under the within watchdog.
func hookLoopWithin(t *testing.T, g string, n int, d time.Duration, what string) (dMetric, dAppend, dSpan, dHook []time.Duration) {
	t.Helper()
	within(t, d, fmt.Sprintf("%s: %d hook iterations", what, n), func() {
		dMetric, dAppend, dSpan, dHook = hookLoop(g, n)
	})
	return
}

func TestOtelUnreachableReceiverNeverBlocks(t *testing.T) {
	type rcv struct {
		name string
		addr func(*testing.T) string
	}
	var cases []struct {
		name, proto string
		addr        func(*testing.T) string
	}
	for _, p := range []struct {
		proto string
		rcvs  []rcv
	}{
		{otelProtoGRPC, []rcv{{"blackhole", blackholeEndpoint}, {"refused", refusedEndpoint}}},
		{otelProtoHTTP, []rcv{{"blackhole", blackholeEndpoint}, {"refused", refusedEndpoint}, {"stalled", stalledHTTPEndpoint}}},
	} {
		for _, r := range p.rcvs {
			cases = append(cases, struct {
				name, proto string
				addr        func(*testing.T) string
			}{p.proto + "/" + r.name, p.proto, r.addr})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			prevHere, prevRoot, prevMetrics := HERE, ROOT, METRICS
			t.Cleanup(func() { HERE, ROOT, METRICS = prevHere, prevRoot, prevMetrics })
			HERE, ROOT, METRICS = home, filepath.Join(home, "groups"), filepath.Join(home, "metrics.jsonl")
			const g = "slowrcv"
			if err := os.MkdirAll(filepath.Join(ROOT, g, ".cs"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+tc.addr(t))
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", tc.proto)
			// Export as often as the SDK allows so the exporters are busy
			// failing (or hanging) WHILE the hooks run: the worst case.
			t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "20")
			t.Setenv("OTEL_BLRP_SCHEDULE_DELAY", "20")
			t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "50")
			resetOtelGlobals(t)

			// Fail fast on a gross stall instead of hanging until go test
			// -timeout; the precise bounds follow below. The guarded calls
			// also write to disk, so this sits 10x over the worst single
			// disk stall seen on CI (2.9s): a backstop, not a measurement.
			const stall = 30 * time.Second
			var shutdown func(context.Context) error
			within(t, stall, tc.name+" otelInit", func() { shutdown = otelInit(context.Background()) })
			if !otelOn() {
				t.Fatal("otel did not come up")
			}
			hookLoopWithin(t, g, 50, stall, tc.name+" warm-up")
			time.Sleep(100 * time.Millisecond)
			heap0 := heapNow()

			// 3000 turns x (1 group line + 2 slot lines + 1 span) overflow
			// both 2048-entry queues several times: drops, not blocks.
			//
			// Export-off runs of the same calls are INTERLEAVED with the
			// measured ones (hooks see otelCur == nil for an off chunk,
			// exactly the export-off path): they give the log line its
			// reference and the total its host-speed term. The exporters keep
			// running meanwhile. total and totalOff sum the memory-only calls.
			const n, chunk = 3000, 50
			s := otelCur.Load()
			var dMetric, dAppend, dSpan, dHook, bMetric, bAppend, bSpan, bHook []time.Duration
			var total, totalOff time.Duration
			for i := 0; i < n/chunk; i++ {
				m, a, sp, hk := hookLoopWithin(t, g, chunk, stall, fmt.Sprintf("%s chunk %d", tc.name, i))
				total += sum(sp) + sum(hk)
				dMetric, dAppend, dSpan, dHook = append(dMetric, m...), append(dAppend, a...), append(dSpan, sp...), append(dHook, hk...)
				otelCur.Store(nil)
				m, a, sp, hk = hookLoop(g, chunk)
				totalOff += sum(sp) + sum(hk)
				otelCur.Store(s)
				bMetric, bAppend, bSpan, bHook = append(bMetric, m...), append(bAppend, a...), append(bSpan, sp...), append(bHook, hk...)
			}
			heapGrowth := int64(heapNow()) - int64(heap0)
			t.Logf("%s: total=%v (off %v) p99 metric=%v (off %v) append=%v (off %v) span=%v otel-hooks=%v max metric=%v append=%v span=%v otel-hooks=%v heap growth=%d KiB",
				tc.name, total, totalOff, p99(dMetric), p99(bMetric), p99(dAppend), p99(bAppend), p99(dSpan), p99(dHook),
				slices.Max(dMetric), slices.Max(dAppend), slices.Max(dSpan), slices.Max(dHook), heapGrowth>>10)

			// What export ADDS to a call is the OTel hook work (span, metric
			// record, log bridge), which touches no disk. A call that waits
			// on export waits for that export to end: blackholed and stalled
			// receivers hold it for the 10s OTLP default timeout; a refused
			// receiver is retried and the first backoff is 5s x (1 +/- 0.5),
			// except by the HTTP metric exporter, which gives up in under 1ms:
			// http/refused alone cannot show a synchronous metric export.
			// Otherwise a blocked call costs >= 2.5s. A non-blocked one is in-memory
			// work whose worst seen CI time was 139ms of pure descheduling
			// (one 100ms CFS quota period plus GC assist). 1s sits 2.5x under
			// the blocking floor and 7x over the scheduler noise.
			//
			// No per-call bound is relative to the export-off run or in the
			// millisecond range: that measures the disk and the scheduler of
			// a shared runner (seen: logMetric p99 37ms vs 12ms off, with the
			// OTel hooks it calls at 25us).
			const stallLim = time.Second
			for _, c := range []struct {
				name string
				on   []time.Duration
				// memOnly: no disk write in the call, so not even ONE call
				// may stall (a blocking queue stalls one call for a whole
				// export and can leave p99 untouched). The disk-backed calls
				// get p99 only: a single write can stall for seconds with no
				// export involved (seen: 2.9s), and every export-side call
				// they make is also timed in "otel hooks".
				memOnly bool
			}{
				{"logMetric", dMetric, false},
				{"logAppend+streamLogAppend", dAppend, false},
				{"turn span", dSpan, true},
				{"otel hooks (metric+log bridge)", dHook, true},
			} {
				if p := p99(c.on); p > stallLim {
					t.Errorf("%s p99 = %v, want < %v: receiver %s blocks the caller", c.name, p, stallLim, tc.name)
				}
				if m := slices.Max(c.on); c.memOnly && m > stallLim {
					t.Errorf("%s max = %v, want < %v: receiver %s stalled a call", c.name, m, stallLim, tc.name)
				}
			}
			// Many small delays, each under stallLim: the sum over the
			// memory-only buckets (well under 1s when nothing waits; 20ms per
			// call would be 60s). Disk time is left out on purpose.
			if lim := 2*totalOff + 10*time.Second; total > lim {
				t.Errorf("OTel hooks of %d iterations took %v, want < %v (2x export-off %v + 10s)", n, total, lim, totalOff)
			}
			// Bounded queues: buffered telemetry cannot grow with the number
			// of calls. 32 MiB is far above 2x2048 small records.
			if heapGrowth > 32<<20 {
				t.Errorf("heap grew %d MiB over %d iterations: queue unbounded?", heapGrowth>>20, n)
			}

			// Daemon exit path (daemon.go): shutdown under otelShutdownTimeout.
			ctx, cancel := context.WithTimeout(context.Background(), otelShutdownTimeout)
			s0 := time.Now()
			serr := shutdown(ctx)
			cancel()
			el := time.Since(s0)
			t.Logf("%s: shutdown took %v (err=%v)", tc.name, el, serr != nil)
			if el > otelShutdownTimeout+time.Second {
				t.Errorf("shutdown took %v, want <= otelShutdownTimeout(%v)+1s", el, otelShutdownTimeout)
			}
			if otelOn() {
				t.Error("otel still on after shutdown")
			}
			// Hooks after shutdown are no-ops, still non-blocking. Only the
			// memory-only hooks are timed: logMetric also writes to disk.
			logMetric(g, "/v1/messages", 200, nil, nil, time.Millisecond)
			t0 := time.Now()
			otelRecordLLM(g, "/v1/messages", 200, "", nil, time.Millisecond)
			otelLogStream(groupLogPath(g), []byte("after shutdown\n"))
			otelTurnBegin(g, "").end(nil)
			if d := time.Since(t0); d > stallLim {
				t.Errorf("hooks after shutdown took %v, want < %v", d, stallLim)
			}
		})
	}
}
