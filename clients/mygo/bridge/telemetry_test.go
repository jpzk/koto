package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

type fakeTelemetry struct {
	got  []*pb.ClientTelemetryReq
	resp *pb.ClientTelemetryResp
	err  error
}

func (f *fakeTelemetry) ClientTelemetry(_ context.Context, in *pb.ClientTelemetryReq, _ ...grpc.CallOption) (*pb.ClientTelemetryResp, error) {
	f.got = append(f.got, in)
	return f.resp, f.err
}

const telemetryBatch = `{"client":{"kind":"APP","platform":"ANDROID","layout":"PHONE","refresh":"HZ_120","version":"1.19.1"},
"frames":[{"doing":"SCROLLING","chat":"UNDER_100","count":[0,0,3,2,0,0,1,0,0,0],"sumMs":[0,0,9.3,12,0,0,40,0,0,0],"worstMs":40}],
"timings":[{"what":"SESSION_SWITCH","value":120}],
"events":[{"kind":"SEND_FAILED","count":2},{"kind":"PANIC_NIL","count":1,"stack":["koto/clients/mygo/shell.(*App).View shell.go:12","other"]}]}`

// telemetrySite is a bridge with a login, what it logs, and a POST of one batch.
func telemetrySite(t *testing.T) (f *fakeTelemetry, clk *fakeClock, logged *bytes.Buffer, post func(body string, edit ...func(*http.Request)) *httptest.ResponseRecorder) {
	t.Helper()
	s, clk, code := testServer(t)
	f = &fakeTelemetry{resp: &pb.ClientTelemetryResp{Metrics: true}}
	s.telemetry = f
	h := s.handler()
	c := login(t, h, code)
	logged = &bytes.Buffer{}
	log.SetOutput(logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return f, clk, logged, func(body string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7414/telemetry", strings.NewReader(body))
		r.Header.Set("Origin", "http://127.0.0.1:7414")
		c.on(r)
		for _, e := range edit {
			e(r)
		}
		return do(h, r)
	}
}

func TestTelemetryForwarded(t *testing.T) {
	f, _, logged, post := telemetrySite(t)
	w := post(telemetryBatch)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"metrics":true}` {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if len(f.got) != 1 || f.got[0].GetFrames()[0].GetCount()[2] != 3 || f.got[0].GetEvents()[1].GetStack()[1] != "other" {
		t.Fatalf("the daemon got %v", f.got)
	}
	for _, want := range []string{"client error: send_failed x2 (app android phone 1.19.1)\n",
		"client crash: panic_nil (app android phone 1.19.1) at koto/clients/mygo/shell.(*App).View shell.go:12 < other\n"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("no %q in the log:\n%s", want, logged)
		}
	}
}

// What is refused does not get to the daemon, and is neither answered with nor
// logged.
func TestTelemetryRefused(t *testing.T) {
	const secret = "sekrit"
	for name, c := range map[string]struct {
		body string
		edit func(*http.Request)
		want int
	}{
		"no login":      {telemetryBatch, func(r *http.Request) { r.Header.Del("Cookie") }, 401},
		"cookie alone":  {telemetryBatch, func(r *http.Request) { r.Header.Del(secretHeader) }, 401},
		"other origin":  {telemetryBatch, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		"GET":           {"", func(r *http.Request) { r.Method = http.MethodGet }, 405},
		"no JSON":       {secret, nil, 400},
		"unknown field": {`{"` + secret + `":1,` + telemetryBatch[1:], nil, 400},
		"unknown name":  {strings.Replace(telemetryBatch, "SCROLLING", secret, 1), nil, 400},
		"unknown value": {strings.Replace(telemetryBatch, `"SCROLLING"`, "99", 1), nil, 400},
		"free text":     {strings.Replace(telemetryBatch, `"other"`, `"`+secret+`"`, 1), nil, 400},
		"version":       {strings.Replace(telemetryBatch, "1.19.1", secret, 1), nil, 400},
		"too many": {strings.Replace(telemetryBatch, `"events":[`, `"events":[`+
			strings.Repeat(`{"kind":"SEND_FAILED","count":1},`, 32), 1), nil, 400},
		"too large": {telemetryBatch + strings.Repeat(" ", maxTelemetryBody), nil, 413},
	} {
		f, _, logged, post := telemetrySite(t)
		edit := c.edit
		if edit == nil {
			edit = func(*http.Request) {}
		}
		w := post(c.body, edit)
		if w.Code != c.want || len(f.got) != 0 {
			t.Errorf("%s: %d, want %d; the daemon got %d", name, w.Code, c.want, len(f.got))
		}
		if strings.Contains(w.Body.String()+logged.String(), secret) || strings.Contains(logged.String(), "koto-web: client ") {
			t.Errorf("%s: answer %q, log %q", name, w.Body, logged)
		}
	}
}

func TestTelemetryTooOften(t *testing.T) {
	f, clk, logged, post := telemetrySite(t)
	for i := range telemetryBurst {
		if w := post(telemetryBatch); w.Code != 200 {
			t.Fatalf("batch %d: %d", i, w.Code)
		}
	}
	if w := post(telemetryBatch); w.Code != 429 || len(f.got) != telemetryBurst {
		t.Fatalf("over the burst: %d, the daemon got %d", w.Code, len(f.got))
	}
	clk.t = clk.t.Add(telemetryEvery)
	if w := post(telemetryBatch); w.Code != 200 {
		t.Fatalf("after a wait: %d", w.Code)
	}
	// Errors in a loop do not flood the log.
	logged.Reset()
	loop := strings.Replace(telemetryBatch, `"events":[`, `"events":[`+strings.Repeat(`{"kind":"IMAGE_FAILED","count":1},`, 30), 1)
	for range 4 {
		clk.t = clk.t.Add(telemetryEvery)
		post(loop)
	}
	if n := strings.Count(logged.String(), "\n"); n > telemetryLogBurst+4*int(telemetryEvery/telemetryLogEvery) || n < 30 {
		t.Errorf("%d lines", n)
	}
}

// Without a daemon that collects, the errors are still in koto-web's log and
// the client is told, never with an error.
func TestTelemetryOff(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want int
	}{
		"switched off":   {nil, 200},
		"old daemon":     {status.Error(codes.Unimplemented, "unknown method ClientTelemetry"), 200},
		"not granted":    {status.Error(codes.PermissionDenied, "denied"), 200},
		"daemon refuses": {status.Error(codes.InvalidArgument, "bad telemetry: name"), 400},
		"daemon is full": {status.Error(codes.ResourceExhausted, "too many batches"), 429},
		"daemon away":    {status.Error(codes.Unavailable, "connection refused 10.1.2.3"), 503},
	} {
		f, _, logged, post := telemetrySite(t)
		f.resp, f.err = &pb.ClientTelemetryResp{}, c.err
		w := post(telemetryBatch)
		if w.Code != c.want || c.want == 200 && strings.TrimSpace(w.Body.String()) != `{"metrics":false}` {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "10.1.2.3") {
			t.Errorf("%s: the answer has the daemon's words", name)
		}
		if n := strings.Count(logged.String(), "koto-web: client "); n != 2 {
			t.Errorf("%s: %d of 2 errors logged:\n%s", name, n, logged)
		}
	}
}

// The limits of logins that are gone are dropped.
func TestTelemetryLimitsBounded(t *testing.T) {
	var l telemetryLimits
	now := time.Unix(1e9, 0)
	for i := range 1000 {
		now = now.Add(time.Second)
		l.batch(fmt.Sprint(i), now)
	}
	if len(l.login) > 1+int(telemetryBurst*telemetryEvery/time.Second) {
		t.Errorf("%d logins kept", len(l.login))
	}
}

// Batches come by themselves, so they do not keep an unused login alive.
func TestTelemetryIsNoUseOfTheLogin(t *testing.T) {
	_, clk, _, post := telemetrySite(t)
	clk.t = clk.t.Add(4 * day)
	if w := post(telemetryBatch); w.Code != 200 {
		t.Fatalf("a live login: %d", w.Code)
	}
	clk.t = clk.t.Add(4 * day)
	if w := post(telemetryBatch); w.Code != 401 {
		t.Errorf("eight days without use: %d, want 401", w.Code)
	}
}
