package main

// telemetry.go: POST /telemetry (#288), performance numbers, errors and crashes
// of the logged-in client, one batch as the JSON of pb.ClientTelemetryReq. It
// goes to the daemon, which has the OpenTelemetry export. koto-web checks it
// first (clientcheck, as the daemon does again) and writes the errors to its
// own log, whether or not the daemon collects anything.
// Names, units and limits: docs/client-telemetry.md.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"koto-protocol/clientcheck"
	pb "koto-protocol/pb"
)

const (
	maxTelemetryBody = 64 << 10
	telemetryTimeout = 10 * time.Second
	// One login may send this many batches at once, then one each
	// telemetryEvery. A client sends one a minute.
	telemetryBurst = 5
	telemetryEvery = 5 * time.Second
	// The log takes this many lines of clients at once, then one a second.
	telemetryLogBurst = 60
	telemetryLogEvery = time.Second
)

// telemetrySink is the daemon's ClientTelemetry RPC (pb.KotoClient satisfies it).
type telemetrySink interface {
	ClientTelemetry(ctx context.Context, in *pb.ClientTelemetryReq, opts ...grpc.CallOption) (*pb.ClientTelemetryResp, error)
}

// tokens is a token bucket.
type tokens struct {
	left float64
	last time.Time
}

func (b *tokens) take(now time.Time, burst int, every time.Duration) bool {
	if b.last.IsZero() {
		b.left = float64(burst)
	} else if d := now.Sub(b.last); d > 0 {
		b.left = math.Min(float64(burst), b.left+float64(d)/float64(every))
	}
	b.last = now
	if b.left < 1 {
		return false
	}
	b.left--
	return true
}

// telemetryLimits are the limits over batches.
type telemetryLimits struct {
	mu    sync.Mutex
	login map[string]*tokens // by sessKey(cookie); a full one is dropped
	log   tokens
}

func (l *telemetryLimits) batch(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, b := range l.login {
		if now.Sub(b.last) > telemetryBurst*telemetryEvery {
			delete(l.login, k)
		}
	}
	if l.login == nil {
		l.login = map[string]*tokens{}
	}
	b := l.login[key]
	if b == nil {
		b = &tokens{}
		l.login[key] = b
	}
	return b.take(now, telemetryBurst, telemetryEvery)
}

func (l *telemetryLimits) line(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.log.take(now, telemetryLogBurst, telemetryLogEvery)
}

// handleTelemetry takes one batch of a logged-in client (requireLogin). It is no
// use of the login: it comes by itself. The answer {"metrics":false} tells the
// client to send errors only. No answer repeats what was sent.
func (s *server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodPost {
		h.Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := s.auth.now()
	if !s.telLimits.batch(sessKey(credOf(r).cookie), now) {
		http.Error(w, "too many batches", http.StatusTooManyRequests)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTelemetryBody))
	if err != nil {
		code := http.StatusBadRequest
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		http.Error(w, http.StatusText(code), code)
		return
	}
	req := &pb.ClientTelemetryReq{}
	if protojson.Unmarshal(body, req) != nil { // its error has the input
		http.Error(w, "bad telemetry", http.StatusBadRequest)
		return
	}
	if bad := clientcheck.Check(req); bad != "" {
		http.Error(w, "bad telemetry: "+bad, http.StatusBadRequest)
		return
	}
	for _, e := range req.GetEvents() {
		if s.telLimits.line(now) {
			log.Print(telemetryLine(req.GetClient(), e))
		}
	}
	metrics := false
	if s.telemetry != nil {
		ctx, cancel := context.WithTimeout(r.Context(), telemetryTimeout)
		defer cancel()
		resp, err := s.telemetry.ClientTelemetry(ctx, req)
		switch status.Code(err) {
		case codes.OK:
			metrics = resp.GetMetrics()
		case codes.Unimplemented, codes.PermissionDenied:
			// A daemon before 1.20, or a role without the verb: as switched off.
		case codes.ResourceExhausted:
			http.Error(w, "too many batches", http.StatusTooManyRequests)
			return
		case codes.InvalidArgument:
			http.Error(w, "bad telemetry", http.StatusBadRequest)
			return
		default: // the daemon is away: the client drops this one and goes on
			http.Error(w, "the daemon does not answer", http.StatusServiceUnavailable)
			return
		}
	}
	h.Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"metrics": metrics})
}

// telemetryLine is the log line of an event that has passed clientcheck.
func telemetryLine(c *pb.ClientInfo, e *pb.ClientEvent) string {
	l := fmt.Sprintf("koto-web: client %s: %s", clientcheck.Level(e.GetKind()), clientcheck.Name(e.GetKind()))
	if e.GetCount() > 1 {
		l += fmt.Sprintf(" x%d", e.GetCount())
	}
	l += fmt.Sprintf(" (%s %s %s %s)", clientcheck.Name(c.GetKind()), clientcheck.Name(c.GetPlatform()), clientcheck.Name(c.GetLayout()), c.GetVersion())
	if st := e.GetStack(); len(st) > 0 {
		l += " at " + strings.Join(st, " < ")
	}
	return l
}
