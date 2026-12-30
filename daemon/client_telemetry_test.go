package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"koto/otlprecv"

	"koto-protocol/clientcheck"
	"koto-protocol/pb"
)

// clientOtel points the daemon's exporters at a receiver of the test, and
// gives the RPC fresh limits. flush sends what was recorded.
func clientOtel(t *testing.T) (r *otlprecv.Receiver, flush func()) {
	t.Helper()
	r, err := otlprecv.StartWith(otlprecv.Options{HTTPAddr: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Stop)
	cfg, err := otelConfigFrom(envMap(map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": r.HTTPEndpoint()}))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MetricInterval = time.Hour
	s, err := otelStart(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.shutdown(context.Background()) })
	t.Setenv(clientTelemetryEnv, "")
	clientFresh(t, time.Now)
	return r, func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := s.flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func clientFresh(t *testing.T, now func() time.Time) {
	old := clientTel
	clientTel = newClientTelemetry(now)
	t.Cleanup(func() { clientTel = old })
}

func clientBatch() *pb.ClientTelemetryReq {
	return &pb.ClientTelemetryReq{
		Client: &pb.ClientInfo{Kind: pb.ClientInfo_APP, Platform: pb.ClientInfo_ANDROID, Layout: pb.ClientInfo_PHONE, Refresh: pb.ClientInfo_HZ_120, Version: "1.19.1"},
		Frames: []*pb.ClientFrames{{Doing: pb.ClientFrames_SCROLLING, Chat: pb.ClientFrames_FROM_5000,
			Count: []uint32{0, 0, 3, 2, 0, 0, 1, 0, 0, 0}, SumMs: []float64{0, 0, 9.3, 12, 0, 0, 40, 0, 0, 0}, WorstMs: 40}},
		Timings: []*pb.ClientTiming{{What: pb.ClientTiming_START, Value: 800}, {What: pb.ClientTiming_SESSION_SWITCH, Value: 120},
			{What: pb.ClientTiming_HEAP, Value: 50 << 20}, {What: pb.ClientTiming_GC_RUNS, Value: 4}},
		Events: []*pb.ClientEvent{{Kind: pb.ClientEvent_SEND_FAILED, Count: 2},
			{Kind: pb.ClientEvent_PANIC_NIL, Count: 1, Stack: []string{"koto/clients/mygo/shell.(*App).View shell.go:12", "other", "main.(*root).View main.go:36"}}},
	}
}

func clientSend(r *pb.ClientTelemetryReq) (*pb.ClientTelemetryResp, error) {
	return (&kotoServer{}).ClientTelemetry(context.Background(), r)
}

func TestClientTelemetryExported(t *testing.T) {
	r, flush := clientOtel(t)
	if resp, err := clientSend(clientBatch()); err != nil || !resp.GetMetrics() {
		t.Fatalf("answer = %v, %v", resp, err)
	}
	flush()
	pts := map[string]otlprecv.Point{}
	for _, p := range r.Points() {
		pts[p.Metric] = p
	}
	f := pts["koto.client.frame.duration"]
	if f.Count != 6 || math.Abs(f.Sum-61.3) > 1e-3 || fmt.Sprint(f.Bounds) != fmt.Sprint(clientcheck.FrameBounds) ||
		fmt.Sprint(f.Buckets) != "[0 0 3 2 0 0 1 0 0 0]" || f.Unit != "ms" {
		t.Errorf("frame histogram = %+v", f)
	}
	if fmt.Sprint(f.Attrs) != "map[chat:from_5000 client:app doing:scrolling layout:phone]" {
		t.Errorf("its labels = %v", f.Attrs)
	}
	if p := pts["koto.client.session.duration"]; p.Count != 1 || p.Sum != 120 || p.Attrs["what"] != "switch" {
		t.Errorf("switch = %+v", p)
	}
	if p := pts["koto.client.starts"]; p.Value != 1 || p.Attrs["platform"] != "android" || p.Attrs["refresh"] != "hz_120" || p.Attrs["version"] != "1.19.1" {
		t.Errorf("start = %+v", p)
	}
	for name, want := range map[string]float64{"koto.client.frame.slow": 1, "koto.client.gc.runs": 4} {
		if pts[name].Value != want {
			t.Errorf("%s = %+v, want %v", name, pts[name], want)
		}
	}
	if len(clientLogs(r)) != 2 {
		t.Fatalf("logs = %+v", clientLogs(r))
	}
	for _, l := range clientLogs(r) {
		switch l.Attrs["event"] {
		case "send_failed":
			if l.Attrs["count"] != "2" || l.Attrs["level"] != "error" {
				t.Errorf("error = %+v", l)
			}
		case "panic_nil":
			if !strings.Contains(l.Attrs["exception.stacktrace"], "shell.(*App).View shell.go:12\nother\nmain.") || l.Attrs["level"] != "crash" {
				t.Errorf("crash = %+v", l)
			}
		default:
			t.Errorf("unexpected log %+v", l)
		}
	}
}

// Whatever does not fit the fixed lists and limits is refused, in words that
// do not repeat it, and nothing of it is exported.
func TestClientTelemetryRefused(t *testing.T) {
	const secret = "sekrit-prompt /workspace/plan.md 10.1.2.3"
	r, flush := clientOtel(t)
	nan := math.NaN()
	for name, edit := range map[string]func(*pb.ClientTelemetryReq){
		"no client":       func(b *pb.ClientTelemetryReq) { b.Client = nil },
		"unknown client":  func(b *pb.ClientTelemetryReq) { b.Client.Kind = 99 },
		"unknown refresh": func(b *pb.ClientTelemetryReq) { b.Client.Refresh = 99 },
		"no layout":       func(b *pb.ClientTelemetryReq) { b.Client.Layout = 0 },
		"unknown doing":   func(b *pb.ClientTelemetryReq) { b.Frames[0].Doing = 99 },
		"unknown timing":  func(b *pb.ClientTelemetryReq) { b.Timings[0].What = 99 },
		"unknown event":   func(b *pb.ClientTelemetryReq) { b.Events[0].Kind = 30 },
		"version text":    func(b *pb.ClientTelemetryReq) { b.Client.Version = secret },
		"stack text":      func(b *pb.ClientTelemetryReq) { b.Events[1].Stack[0] = secret },
		"stack tail":      func(b *pb.ClientTelemetryReq) { b.Events[1].Stack[0] += " " + secret },
		"stack line feed": func(b *pb.ClientTelemetryReq) { b.Events[1].Stack[0] += "\n" },
		"stack package":   func(b *pb.ClientTelemetryReq) { b.Events[1].Stack[0] = "sekrit.name a.go:1" },
		"stack of an error": func(b *pb.ClientTelemetryReq) {
			b.Events[0].Stack = []string{"other"}
		},
		"deep stack":  func(b *pb.ClientTelemetryReq) { b.Events[1].Stack = make([]string, clientcheck.MaxStack+1) },
		"many events": func(b *pb.ClientTelemetryReq) { b.Events = make([]*pb.ClientEvent, clientcheck.MaxEvents+1) },
		"many rows":   func(b *pb.ClientTelemetryReq) { b.Frames = make([]*pb.ClientFrames, clientcheck.MaxRows+1) },
		"many times":  func(b *pb.ClientTelemetryReq) { b.Timings = make([]*pb.ClientTiming, clientcheck.MaxRows+1) },
		"many frames": func(b *pb.ClientTelemetryReq) {
			b.Frames[0].Count[2], b.Frames[0].SumMs[2] = clientcheck.MaxFrames, 3*clientcheck.MaxFrames
		},
		"huge count":    func(b *pb.ClientTelemetryReq) { b.Frames[0].Count[2] = math.MaxUint32 },
		"wrong bucket":  func(b *pb.ClientTelemetryReq) { b.Frames[0].SumMs[2] = 100 },
		"negative sum":  func(b *pb.ClientTelemetryReq) { b.Frames[0].Count[0], b.Frames[0].SumMs[0] = 1, -5e-7 },
		"sum of none":   func(b *pb.ClientTelemetryReq) { b.Frames[0].SumMs[0] = 1 },
		"few buckets":   func(b *pb.ClientTelemetryReq) { b.Frames[0].Count = b.Frames[0].Count[:9] },
		"NaN sum":       func(b *pb.ClientTelemetryReq) { b.Frames[0].SumMs[2] = nan },
		"NaN time":      func(b *pb.ClientTelemetryReq) { b.Timings[0].Value = nan },
		"negative time": func(b *pb.ClientTelemetryReq) { b.Timings[0].Value = -1 },
		"endless time":  func(b *pb.ClientTelemetryReq) { b.Timings[0].Value = math.Inf(1) },
	} {
		clientFresh(t, time.Now)
		b := clientBatch()
		edit(b)
		resp, err := clientSend(b)
		if status.Code(err) != codes.InvalidArgument || resp != nil {
			t.Errorf("%s: %v, %v", name, resp, err)
		}
		if strings.Contains(fmt.Sprint(err), "sekrit") {
			t.Errorf("%s: the refusal repeats the input: %v", name, err)
		}
	}
	flush()
	for _, p := range r.Points() {
		if strings.HasPrefix(p.Metric, "koto.client.") && p.Metric != "koto.client.refused" {
			t.Errorf("a refused batch left %s", p.Metric)
		}
	}
	if len(clientLogs(r)) != 0 {
		t.Errorf("a refused batch left logs: %+v", clientLogs(r))
	}
	if all, _ := json.Marshal(r.Points()); strings.Contains(string(all), "sekrit") {
		t.Error("the input is in the metrics")
	}
}

func TestClientTelemetryRate(t *testing.T) {
	r, flush := clientOtel(t)
	now := time.Unix(1e9, 0)
	clientFresh(t, func() time.Time { return now })
	b := clientBatch()
	b.Events = nil
	for i := range clientBatchBurst {
		if _, err := clientSend(b); err != nil {
			t.Fatalf("batch %d: %v", i, err)
		}
	}
	if _, err := clientSend(b); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("batch over the burst: %v", err)
	}
	now = now.Add(clientBatchEvery)
	if _, err := clientSend(b); err != nil {
		t.Fatalf("after a wait: %v", err)
	}
	// A loop of errors: the log is bounded, the counter knows them all.
	now = now.Add(time.Hour)
	b = clientBatch()
	b.Events = nil
	for range clientcheck.MaxEvents {
		b.Events = append(b.Events, &pb.ClientEvent{Kind: pb.ClientEvent_IMAGE_FAILED, Count: 1})
	}
	for range 4 {
		if _, err := clientSend(b); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	if len(clientLogs(r)) != clientLogBurst {
		t.Errorf("%d logs, want %d", len(clientLogs(r)), clientLogBurst)
	}
	for _, p := range r.Points() {
		if p.Metric == "koto.client.events" && p.Value != 4*clientcheck.MaxEvents ||
			p.Metric == "koto.client.dropped" && p.Value != 4*clientcheck.MaxEvents-clientLogBurst ||
			p.Metric == "koto.client.refused" && (p.Value != 1 || p.Attrs["reason"] != "rate") {
			t.Errorf("%s = %v %v", p.Metric, p.Value, p.Attrs)
		}
	}
}

// The version is the one label a client can make up.
func TestClientTelemetryVersionsBounded(t *testing.T) {
	r, flush := clientOtel(t)
	for i := range clientBatchBurst {
		b := clientBatch()
		b.Client.Version = fmt.Sprintf("1.%d.0", i)
		if _, err := clientSend(b); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	seen := map[string]bool{}
	for _, p := range r.Points() {
		if v := p.Attrs["version"]; v != "" {
			seen[v] = true
		}
	}
	for _, l := range clientLogs(r) {
		seen[l.Attrs["version"]] = true
	}
	if len(seen) != clientMaxVersions+1 || !seen["other"] {
		t.Errorf("versions = %v", seen)
	}
}

func TestClientTelemetryOff(t *testing.T) {
	r, flush := clientOtel(t)
	t.Setenv(clientTelemetryEnv, "0")
	if resp, err := clientSend(clientBatch()); err != nil || resp.GetMetrics() {
		t.Fatalf("switched off: %v, %v", resp, err)
	}
	flush()
	for _, p := range r.Points() {
		if strings.HasPrefix(p.Metric, "koto.client.") {
			t.Errorf("switched off, but %s was exported", p.Metric)
		}
	}
	if len(clientLogs(r)) != 0 {
		t.Errorf("switched off, but logs: %+v", clientLogs(r))
	}
	t.Setenv(clientTelemetryEnv, "")
	s := otelCur.Swap(nil) // no OTLP endpoint
	defer otelCur.Store(s)
	if resp, err := clientSend(clientBatch()); err != nil || resp.GetMetrics() {
		t.Fatalf("OTel off: %v, %v", resp, err)
	}
}

// Denied by default: only admin, or a role that was granted the verb.
func TestClientTelemetryACL(t *testing.T) {
	verb := verbFromMethod(pb.Koto_ClientTelemetry_FullMethodName)
	target, targeted := targetOf(proto.Message(&pb.ClientTelemetryReq{}))
	if verb != "client_telemetry" || targeted {
		t.Fatalf("verb %q, targeted %v", verb, targeted)
	}
	acl := parseACL([]byte(`{"web": {"client_telemetry": "*"}, "agent": {"list": "*", "metrics": "*"}}`))
	for role, want := range map[string]bool{"admin": true, "web": true, "agent": false, "nobody": false} {
		if got := roleAllowed(acl, role, verb, target, targeted); got != want {
			t.Errorf("%s allowed = %v, want %v", role, got, want)
		}
	}
}

// docs/client-telemetry.md lists every metric, label value and event.
func TestClientTelemetryDocumented(t *testing.T) {
	b, err := os.ReadFile("../docs/client-telemetry.md")
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("client_telemetry.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range regexp.MustCompile(`"(koto\.client\.[a-z._]+)"`).FindAllStringSubmatch(string(src), -1) {
		names = append(names, m[1])
	}
	if len(names) != 14 {
		t.Fatalf("metrics in the source: %q", names)
	}
	for _, e := range []protoreflect.EnumDescriptor{
		pb.ClientInfo_Kind(0).Descriptor(), pb.ClientInfo_Platform(0).Descriptor(), pb.ClientInfo_Layout(0).Descriptor(), pb.ClientInfo_Refresh(0).Descriptor(),
		pb.ClientFrames_Doing(0).Descriptor(), pb.ClientFrames_Chat(0).Descriptor(), pb.ClientEvent_Kind(0).Descriptor(),
	} {
		for i := 1; i < e.Values().Len(); i++ { // 0 is unspecified
			names = append(names, strings.ToLower(string(e.Values().Get(i).Name())))
		}
	}
	for _, n := range names {
		if !strings.Contains(string(b), "`"+n+"`") {
			t.Errorf("%s is not in docs/client-telemetry.md", n)
		}
	}
}

// clientLogs are the records of the clients. The daemon's own log goes to the
// same receiver, also what a test before this one still has running.
func clientLogs(r *otlprecv.Receiver) (out []otlprecv.Log) {
	for _, l := range r.Logs() {
		if l.Attrs["subsystem"] == "client" {
			out = append(out, l)
		}
	}
	return out
}
