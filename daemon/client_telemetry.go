package main

// client_telemetry.go: the ClientTelemetry RPC (#288): frame times, timings,
// errors and crashes of the koto web clients, forwarded by koto-web, into the
// daemon's own OTel pipeline. Every metric, log and label is listed in
// docs/client-telemetry.md.
//
// What a client sends is UNTRUSTED, also from a logged-in one. clientcheck
// holds a batch to the fixed names, the grammar of the version and the crash
// frames, and the bounds; here are the limits over batches: how many a second,
// log records a minute, distinct versions per daemon run. A log record is
// worded by the daemon, a label is the name of an enum.
//
// A batch is checked as a whole before anything of it is recorded, so a
// refused one leaves no trace but koto.client.refused{reason}.

import (
	"context"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/clientcheck"
	"koto-protocol/pb"
)

// clientTelemetryEnv set to 0 turns the client telemetry off.
const clientTelemetryEnv = "KOTO_CLIENT_TELEMETRY"

const (
	clientMaxVersions = 8 // distinct versions as a label; then "other"

	clientBatchBurst = 20
	clientBatchEvery = 500 * time.Millisecond
	clientLogBurst   = 60
	clientLogEvery   = time.Second
)

// clientSlowFrom is the first bucket of a slow frame: over 16 ms.
const clientSlowFrom = 5

// clientMetrics are the instruments, made with the others (instruments).
type clientMetrics struct {
	frame, worst, start, session, send, reconnect, heap, gcPause metric.Float64Histogram
	slow, starts, gcRuns, events, dropped, refused               metric.Int64Counter
}

func newClientMetrics(m metric.Meter) (*clientMetrics, []error) {
	var errs []error
	hist := func(name, unit, desc string, bounds ...float64) metric.Float64Histogram {
		h, err := m.Float64Histogram(name, metric.WithUnit(unit), metric.WithDescription(desc), metric.WithExplicitBucketBoundaries(bounds...))
		if err != nil {
			errs = append(errs, err)
		}
		return h
	}
	count := func(name, unit, desc string) metric.Int64Counter {
		c, err := m.Int64Counter(name, metric.WithUnit(unit), metric.WithDescription(desc))
		if err != nil {
			errs = append(errs, err)
		}
		return c
	}
	waits := []float64{50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000}
	const mib = 1 << 20
	c := &clientMetrics{
		frame:     hist("koto.client.frame.duration", "ms", "work of the client's view code per frame", clientcheck.FrameBounds...),
		worst:     hist("koto.client.frame.worst", "ms", "the slowest frame of each batch", clientcheck.FrameBounds...),
		start:     hist("koto.client.start.duration", "ms", "start of the client until it is usable", waits...),
		session:   hist("koto.client.session.duration", "ms", "showing a session until its messages are there", waits...),
		send:      hist("koto.client.send.duration", "ms", "sending a message until it shows", waits...),
		reconnect: hist("koto.client.reconnect.duration", "ms", "connection lost until it is back", waits...),
		heap:      hist("koto.client.heap", "By", "memory in use, one sample per batch", 16*mib, 32*mib, 64*mib, 128*mib, 256*mib, 512*mib, 1024*mib),
		gcPause:   hist("koto.client.gc.pause", "ms", "the longest garbage collection pause of each batch", clientcheck.FrameBounds...),
		slow:      count("koto.client.frame.slow", "{frame}", "frames over 16 ms"),
		starts:    count("koto.client.starts", "{start}", "clients started, by kind"),
		gcRuns:    count("koto.client.gc.runs", "{collection}", "garbage collections"),
		events:    count("koto.client.events", "{event}", "errors, warnings and crashes"),
		dropped:   count("koto.client.dropped", "{event}", "events thrown away by a limit"),
		refused:   count("koto.client.refused", "{batch}", "batches refused"),
	}
	return c, errs
}

// clientBucket is a token bucket.
type clientBucket struct {
	mu    sync.Mutex
	burst float64
	every time.Duration
	left  float64
	last  time.Time
}

func newClientBucket(burst int, every time.Duration) *clientBucket {
	return &clientBucket{burst: float64(burst), left: float64(burst), every: every}
}

func (b *clientBucket) take(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if d := now.Sub(b.last); d > 0 && !b.last.IsZero() {
		b.left = math.Min(b.burst, b.left+float64(d)/float64(b.every))
	}
	b.last = now
	if b.left < 1 {
		return false
	}
	b.left--
	return true
}

// clientTelemetry is the state of the RPC, one per daemon.
type clientTelemetry struct {
	now     func() time.Time
	batches *clientBucket
	logs    *clientBucket

	mu       sync.Mutex
	versions map[string]bool
}

func newClientTelemetry(now func() time.Time) *clientTelemetry {
	return &clientTelemetry{now: now, batches: newClientBucket(clientBatchBurst, clientBatchEvery),
		logs: newClientBucket(clientLogBurst, clientLogEvery), versions: map[string]bool{}}
}

var clientTel = newClientTelemetry(time.Now)

func (s *kotoServer) ClientTelemetry(ctx context.Context, r *pb.ClientTelemetryReq) (*pb.ClientTelemetryResp, error) {
	return clientTel.take(ctx, r)
}

func (c *clientTelemetry) take(ctx context.Context, r *pb.ClientTelemetryReq) (*pb.ClientTelemetryResp, error) {
	s := otelCur.Load()
	if s == nil || s.client == nil || strings.TrimSpace(os.Getenv(clientTelemetryEnv)) == "0" {
		return &pb.ClientTelemetryResp{}, nil
	}
	refuse := func(code codes.Code, reason, msg string) (*pb.ClientTelemetryResp, error) {
		s.client.refused.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
		return nil, status.Error(code, msg)
	}
	if !c.batches.take(c.now()) {
		return refuse(codes.ResourceExhausted, "rate", "too many batches")
	}
	// The messages are fixed: a refusal never repeats what was sent.
	if bad := clientcheck.Check(r); bad != "" {
		return refuse(codes.InvalidArgument, bad, "bad telemetry: "+bad)
	}
	c.record(ctx, s, r)
	return &pb.ClientTelemetryResp{Metrics: true}, nil
}

// version bounds the distinct versions, which a client could make up.
func (c *clientTelemetry) version(v string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.versions[v] {
		if len(c.versions) >= clientMaxVersions {
			return "other"
		}
		c.versions[v] = true
	}
	return v
}

// record exports a checked batch.
func (c *clientTelemetry) record(ctx context.Context, s *otelState, r *pb.ClientTelemetryReq) {
	m, i := s.client, r.GetClient()
	kind := attribute.String("client", clientcheck.Name(i.GetKind()))
	layout := attribute.String("layout", clientcheck.Name(i.GetLayout()))
	base := metric.WithAttributeSet(attribute.NewSet(kind, layout))

	for _, f := range r.GetFrames() {
		at := metric.WithAttributeSet(attribute.NewSet(kind, layout,
			attribute.String("doing", clientcheck.Name(f.GetDoing())), attribute.String("chat", clientcheck.Name(f.GetChat()))))
		var all, slow int64
		for b, n := range f.GetCount() {
			mean, _ := clientcheck.Mean(b, n, f.GetSumMs()[b])
			for range n {
				m.frame.Record(ctx, mean, at)
			}
			all += int64(n)
			if b >= clientSlowFrom {
				slow += int64(n)
			}
		}
		if all > 0 {
			m.worst.Record(ctx, f.GetWorstMs(), at)
		}
		if slow > 0 {
			m.slow.Add(ctx, slow, at)
		}
	}
	platform := attribute.String("platform", clientcheck.Name(i.GetPlatform()))
	version := attribute.String("version", c.version(i.GetVersion()))
	for _, t := range r.GetTimings() {
		v := t.GetValue()
		switch t.GetWhat() {
		case pb.ClientTiming_START:
			m.start.Record(ctx, v, base)
			m.starts.Add(ctx, 1, metric.WithAttributes(kind, layout, platform, version, attribute.String("refresh", clientcheck.Name(i.GetRefresh()))))
		case pb.ClientTiming_SESSION_OPEN, pb.ClientTiming_SESSION_SWITCH:
			m.session.Record(ctx, v, metric.WithAttributes(kind, layout, attribute.String("what", strings.TrimPrefix(clientcheck.Name(t.GetWhat()), "session_"))))
		case pb.ClientTiming_SEND:
			m.send.Record(ctx, v, base)
		case pb.ClientTiming_RECONNECT:
			m.reconnect.Record(ctx, v, base)
		case pb.ClientTiming_HEAP:
			m.heap.Record(ctx, v, base)
		case pb.ClientTiming_GC_PAUSE:
			m.gcPause.Record(ctx, v, base)
		case pb.ClientTiming_GC_RUNS:
			m.gcRuns.Add(ctx, int64(v), base)
		}
	}
	if n := r.GetDropped(); n > 0 {
		m.dropped.Add(ctx, int64(n), metric.WithAttributes(attribute.String("by", "client")))
	}
	for _, e := range r.GetEvents() {
		name, level := clientcheck.Name(e.GetKind()), clientcheck.Level(e.GetKind())
		m.events.Add(ctx, int64(e.GetCount()), metric.WithAttributes(kind, attribute.String("event", name), attribute.String("level", level)))
		if !c.logs.take(c.now()) {
			m.dropped.Add(ctx, 1, metric.WithAttributes(attribute.String("by", "daemon")))
			continue
		}
		at := []attribute.KeyValue{kind, layout, platform, version, attribute.String("event", name),
			attribute.String("level", level), attribute.Int64("count", int64(e.GetCount()))}
		if st := e.GetStack(); len(st) > 0 {
			at = append(at, attribute.String("exception.type", name), attribute.String("exception.stacktrace", otelRedact(strings.Join(st, "\n"))))
		}
		sev := level
		if level == "crash" {
			sev = "error"
		}
		otelLogCtx(ctx, "client", "", sev, "client", otelRedact("koto web client: "+name), at...)
	}
}
