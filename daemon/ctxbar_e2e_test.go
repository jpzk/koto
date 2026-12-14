package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/encoding/protowire"

	"koto-protocol/pb"
)

// TestCtxBarE2E is the DAEMON half of scripts/e2e-ctx-bar.sh. It runs an
// ISOLATED daemon (fresh HERE/creds under t.TempDir, production mTLS gRPC
// stack on 127.0.0.1:<ephemeral>; never :8443 or /var/lib/koto) for the real
// koto-tui binary the script starts with daemon.env in a detached tmux.
//
// Group "peer" gets two chat sessions with different context fill:
//
//   - default: one provider call of 20k context tokens (10% of 200k)
//   - lab:     one provider call of 120k context tokens (60% of 200k)
//
// Each call is reported the way a real guest reports it: a turn stream for
// a slot the daemon handed out to that session (fcExpectTurn), fed through
// the daemon's real turn sink (fcTurnSink) as TurnOpen, a usage frame
// (TurnFrame field 15, hand-encoded so this file also compiles against a tree
// whose pb predates it; such a daemon skips the unknown field) and TurnEnd.
// The proxy's metrics.jsonl also gets both calls, lab's last, as the proxy
// records them (per group only). So a per-group answer shows 60% for both
// sessions, and only per-session usage shows 10% on default.
//
// Skipped unless KOTO_CTXBAR_E2E=1. Files in $KOTO_CTXBAR_DIR: writes
// daemon.env and daemon.ready, waits for tui.done.
func TestCtxBarE2E(t *testing.T) {
	if os.Getenv("KOTO_CTXBAR_E2E") != "1" {
		t.Skip("KOTO_CTXBAR_E2E=1 not set (scripts/e2e-ctx-bar.sh)")
	}
	dir := os.Getenv("KOTO_CTXBAR_DIR")
	if dir == "" {
		t.Fatal("KOTO_CTXBAR_DIR not set")
	}
	const g = "peer"
	logf := func(f string, a ...any) { t.Logf("E2E "+f, a...) }

	// ---- isolated daemon state -------------------------------------------
	inboxRig(t)
	prevMetrics := METRICS
	METRICS = filepath.Join(HERE, "metrics.jsonl")
	t.Cleanup(func() { METRICS = prevMetrics })
	registerSession(g, "lab")
	logf("sessions of %s: %v", g, listSessions(g))

	calls := []struct {
		sess string
		slot int
		tok  int64
	}{{"", 1, 20_000}, {"lab", 2, 120_000}}
	for _, c := range calls {
		// The proxy's record: per group, no session.
		line, _ := json.Marshal(map[string]any{"group": g, "ts": float64(time.Now().Unix()),
			"usage": map[string]any{"input_tokens": c.tok, "output_tokens": 10}})
		f, err := os.OpenFile(METRICS, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(append(line, '\n'))
		f.Close()
		// The guest's report on the session's own turn stream.
		ctxBarTurn(t, g, c.sess, c.slot, c.tok)
		logf("session %q: one call of %d context tokens (turn stream slot %d + proxy record)", c.sess, c.tok, c.slot)
	}

	// ---- production gRPC stack, mTLS, ephemeral port ------------------------
	creds := filepath.Join(HERE, "creds")
	if err := pkiInit(creds, []string{"DNS:koto-daemon"}); err != nil {
		t.Fatal(err)
	}
	opTok, err := pkiClient(creds, "e2e-tui", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := serverTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)),
		grpc.ChainUnaryInterceptor(authUnary), grpc.ChainStreamInterceptor(authStream))
	pb.RegisterKotoServer(srv, &kotoServer{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	go stateWatchLoop()
	if err := ctxBarDialCheck(l.Addr().String(), creds); err != nil {
		t.Fatal(err)
	}
	if r, err := (&kotoServer{}).Metrics(withIdentity(t.Context(), clientIdentity{Name: "e2e", Roles: []string{"admin"}}),
		&pb.MetricsReq{Group: g}); err == nil && r.Metric != nil {
		logf("per-group Metrics answer (what an old client asks): usage=%v", r.Metric.AsMap()["usage"])
	}

	env := fmt.Sprintf("export KOTO_ENDPOINT='%s'\nexport KOTO_SERVER_NAME='koto-daemon'\n"+
		"export KOTO_CA='%s'\nexport KOTO_CERT='%s'\nexport KOTO_KEY='%s'\nexport KOTO_TOKEN='%s'\n",
		l.Addr(), filepath.Join(creds, "ca.crt"), filepath.Join(creds, "client-e2e-tui.crt"),
		filepath.Join(creds, "client-e2e-tui.key"), opTok)
	if err := os.WriteFile(filepath.Join(dir, "daemon.env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "daemon.ready"), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	logf("daemon: HERE=%s listen=%s (isolated, mTLS)", HERE, l.Addr())

	// Serve the TUI until the script is done with it.
	dl := time.Now().Add(8 * time.Minute)
	for time.Now().Before(dl) {
		if _, err := os.Stat(filepath.Join(dir, "tui.done")); err == nil {
			logf("tui.done seen, shutting down")
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the script never wrote tui.done")
}

// ctxBarTurn plays one guest turn for session sess on slot: TurnOpen, one
// provider call's usage, TurnEnd, through the daemon's real turn sink.
func ctxBarTurn(t *testing.T, g, sess string, slot int, tok int64) {
	t.Helper()
	fcExpectTurn(g, slot, sess)
	host, guest := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fcTurnSink(g, host)
	}()
	if err := fcWriteFrame(guest, &pb.TurnFrame{Kind: &pb.TurnFrame_Open{Open: &pb.TurnOpen{Slot: int32(slot)}}}); err != nil {
		t.Fatal(err)
	}
	// TurnFrame{usage (15): TurnUsage{input_tokens (1): tok, output_tokens (2): 10}}
	var u []byte
	u = protowire.AppendTag(u, 1, protowire.VarintType)
	u = protowire.AppendVarint(u, uint64(tok))
	u = protowire.AppendTag(u, 2, protowire.VarintType)
	u = protowire.AppendVarint(u, 10)
	var f []byte
	f = protowire.AppendTag(f, 15, protowire.BytesType)
	f = protowire.AppendBytes(f, u)
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(f)))
	if _, err := guest.Write(append(hdr[:], f...)); err != nil {
		t.Fatal(err)
	}
	if err := fcWriteFrame(guest, &pb.TurnFrame{Kind: &pb.TurnFrame_TurnEnd{TurnEnd: true}}); err != nil {
		t.Fatal(err)
	}
	guest.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("turn sink did not finish")
	}
}

func ctxBarDialCheck(addr, creds string) error {
	cert, err := tls.LoadX509KeyPair(filepath.Join(creds, "client-e2e-tui.crt"), filepath.Join(creds, "client-e2e-tui.key"))
	if err != nil {
		return err
	}
	caPEM, err := os.ReadFile(filepath.Join(creds, "ca.crt"))
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	c, err := tls.Dial("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool,
		ServerName: "koto-daemon", MinVersion: tls.VersionTLS13, NextProtos: []string{"h2"}})
	if err != nil {
		return err
	}
	return c.Close()
}
