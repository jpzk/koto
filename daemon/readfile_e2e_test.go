package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

// TestReadFileE2E is the DAEMON half of scripts/e2e-readfile.sh. It runs an
// ISOLATED daemon (fresh HERE/creds under t.TempDir, the production mTLS
// gRPC stack with the auth + ACL interceptors on 127.0.0.1:<ephemeral>;
// never :8443 or /var/lib/koto) and calls ReadFile on it as a NON-admin
// client whose role grants read_file on groups peer and tg only.
//
// Group peer's VMM socket (fcUDS) is a stand-in for Firecracker's hybrid
// vsock: it answers "CONNECT 10000" with "OK" and splices the stream to the
// guest half's /e2e/agent.sock (fcguest TestReadFileE2EGuest, the real
// agent dispatch over the real /workspace of a container). The daemon side
// is the production path: fcDialVMM's owner + SO_PEERCRED checks, the CONNECT
// handshake, framing, and the host-side re-check of the guest's bytes. The
// one seam is readFileRunning (there is no Firecracker pid to find): peer is
// up, tg is stopped.
//
// Checks: chart.png comes back as image/png with the sha256 the guest
// recorded; the symlink out of /workspace is refused; a .. path is refused
// before any dial; stopped tg answers Unavailable without a VMM dial; main
// (not granted) is PermissionDenied. Skipped unless KOTO_READFILE_E2E=1;
// exchange dir $KOTO_READFILE_E2E_DIR.
func TestReadFileE2E(t *testing.T) {
	if os.Getenv("KOTO_READFILE_E2E") != "1" {
		t.Skip("KOTO_READFILE_E2E=1 not set (scripts/e2e-readfile.sh)")
	}
	x := os.Getenv("KOTO_READFILE_E2E_DIR")
	if x == "" {
		t.Fatal("KOTO_READFILE_E2E_DIR not set")
	}
	defer os.WriteFile(filepath.Join(x, "daemon.done"), nil, 0o644)
	const g = "peer"
	logf := func(f string, a ...any) { t.Logf("E2E daemon "+f, a...) }
	fcHarness(t)
	quietLogAlerts(t)

	// ---- stand-in Firecracker hybrid vsock socket for peer ---------------
	if err := os.MkdirAll(fcSockDir(g), 0o700); err != nil {
		t.Fatal(err)
	}
	vl, err := net.Listen("unix", fcUDS(g))
	if err != nil {
		t.Fatal(err)
	}
	defer vl.Close()
	fcSetDialUID(g, os.Getuid())
	var dials atomic.Int32
	go func() {
		for {
			c, err := vl.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			go readFileE2EVMM(c, filepath.Join(x, "agent.sock"))
		}
	}()
	oldR := readFileRunning
	readFileRunning = func(name string) bool { return name == g }
	t.Cleanup(func() { readFileRunning = oldR })

	// ---- production gRPC stack, mTLS, ephemeral port, non-admin role -------
	creds := filepath.Join(HERE, "creds")
	if err := pkiInit(creds, []string{"DNS:koto-daemon"}); err != nil {
		t.Fatal(err)
	}
	tok, err := pkiClient(creds, "e2e-viewer", []string{"viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(creds, "acl.json"),
		[]byte(`{"viewer": {"read_file": ["peer", "tg"]}}`+"\n"), 0o600); err != nil {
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
	logf("isolated daemon HERE=%s listen=%s (mTLS, client e2e-viewer role viewer: read_file on peer,tg)", HERE, l.Addr())

	cert, err := tls.LoadX509KeyPair(filepath.Join(creds, "client-e2e-viewer.crt"), filepath.Join(creds, "client-e2e-viewer.key"))
	if err != nil {
		t.Fatal(err)
	}
	caPEM, err := os.ReadFile(filepath.Join(creds, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	cc, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert}, RootCAs: pool, ServerName: "koto-daemon", MinVersion: tls.VersionTLS13})))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	cl := pb.NewKotoClient(cc)
	call := func(group, path string) (*pb.ReadFileResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+tok)
		return cl.ReadFile(ctx, &pb.ReadFileReq{Group: group, Path: path},
			grpc.MaxCallRecvMsgSize(16<<20))
	}

	// ---- the happy path ------------------------------------------------
	want, err := os.ReadFile(filepath.Join(x, "chart.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := call(g, "e2e/chart.png")
	if err != nil {
		t.Fatalf("ReadFile peer e2e/chart.png: %v", err)
	}
	sum := sha256.Sum256(r.GetData())
	got := hex.EncodeToString(sum[:])
	logf("ReadFile peer e2e/chart.png -> mime=%s size=%d mtime=%d sha256=%s", r.GetMime(), r.GetSize(), r.GetMtime(), got)
	if err := os.WriteFile(filepath.Join(x, "got.png"), r.GetData(), 0o644); err != nil {
		t.Fatal(err)
	}
	if r.GetMime() != "image/png" {
		t.Errorf("mime %q, want image/png", r.GetMime())
	}
	if got != strings.TrimSpace(string(want)) {
		t.Errorf("sha256 %s, guest wrote %s", got, strings.TrimSpace(string(want)))
	}
	if r.GetSize() != int64(len(r.GetData())) || r.GetMtime() <= 0 {
		t.Errorf("size %d (data %d) mtime %d", r.GetSize(), len(r.GetData()), r.GetMtime())
	}
	if r2, err := call(g, "/workspace/e2e/chart.png"); err != nil || hex.EncodeToString(func() []byte { s := sha256.Sum256(r2.GetData()); return s[:] }()) != got {
		t.Errorf("absolute path form: err=%v", err)
	}

	// ---- refusals --------------------------------------------------------
	for _, c := range []struct {
		group, path string
		code        codes.Code
		dial        bool // reaches the guest
	}{
		{g, "e2e/escape.png", codes.PermissionDenied, true}, // symlink -> /etc/passwd
		{g, "../etc/passwd", codes.InvalidArgument, false},
		{g, "e2e/missing.png", codes.NotFound, true},
		{"tg", "e2e/chart.png", codes.Unavailable, false},        // stopped: never dialed, never booted
		{"main", "e2e/chart.png", codes.PermissionDenied, false}, // ACL: not granted
	} {
		before := dials.Load()
		_, err := call(c.group, c.path)
		dialed := dials.Load() != before
		logf("ReadFile %s %s -> %s (%s) dialed=%v", c.group, c.path, status.Code(err), status.Convert(err).Message(), dialed)
		if status.Code(err) != c.code {
			t.Errorf("%s %s: code %s, want %s", c.group, c.path, status.Code(err), c.code)
		}
		if dialed != c.dial {
			t.Errorf("%s %s: dialed=%v, want %v", c.group, c.path, dialed, c.dial)
		}
	}
	if _, err := os.Stat(fcSockDir("tg")); err == nil {
		t.Errorf("stopped group tg got a VMM socket dir: something tried to boot it")
	}
	logf("done: %d VMM dial(s) total", dials.Load())
}

// readFileE2EVMM plays Firecracker's hybrid vsock for one host connection:
// "CONNECT <port>\n" -> "OK <n>\n", then splice to the guest agent socket.
func readFileE2EVMM(c net.Conn, agent string) {
	defer c.Close()
	line, err := bufio.NewReader(io.LimitReader(c, 64)).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != fmt.Sprintf("CONNECT %d", fcPortAgent) {
		fmt.Fprintf(c, "ERR %q\n", line)
		return
	}
	a, err := net.Dial("unix", agent)
	if err != nil {
		return
	}
	defer a.Close()
	fmt.Fprintf(c, "OK 1073741824\n")
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, a); done <- struct{}{} }()
	<-done
}
