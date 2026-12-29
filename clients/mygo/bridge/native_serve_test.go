package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"koto-protocol/pb"
)

// TestServeNative is koto-web for the tests of the native client
// (../native_test.go), which is another module: the real handler over https,
// with a made-up daemon behind it. It serves until stdin ends. Skipped
// without KOTO_SERVE, the address to listen on.
//
// A line "code" on stdin makes a new code. Every code goes to stdout.
func TestServeNative(t *testing.T) {
	addr := os.Getenv("KOTO_SERVE")
	if addr == "" {
		t.Skip("KOTO_SERVE not set")
	}
	plan, err := planBind(addr, false, os.Getenv("KOTO_SERVE_CERT"), os.Getenv("KOTO_SERVE_KEY"), nil)
	if err != nil {
		t.Fatal(err)
	}
	auth := newAuthStore(nil)
	if err := auth.loadSessions(os.Getenv("KOTO_SERVE_SESSIONS")); err != nil {
		t.Fatal(err)
	}
	srv := newServer(auth, t.TempDir(), newWSHandlerOpts(chatAPI{&fakeAPI{events: make(chan *pb.Event)}}, nil, false, true))
	if srv.hosts, err = newHostAllow(plan.Addr, nil); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", plan.Addr)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.handler(), TLSConfig: plan.TLS}
	defer hs.Close()
	go func() { _ = hs.ServeTLS(ln, "", "") }()
	fmt.Printf("serving %s\ncode %s\n", ln.Addr(), auth.rotate())
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		if strings.TrimSpace(in.Text()) == "code" {
			fmt.Printf("code %s\n", auth.rotate())
		}
	}
}

// chatAPI is the made-up daemon with a chat of the last minutes.
type chatAPI struct{ *fakeAPI }

func (chatAPI) History(context.Context, *pb.HistoryReq, ...grpc.CallOption) (*pb.HistoryResp, error) {
	now := float64(time.Now().Unix())
	return &pb.HistoryResp{Ok: true, Events: []*pb.Event{
		{Event: "prompt", Ts: now - 300, Msg: "Did the checks pass?"},
		{Event: "done", Ts: now - 240, Text: "Both checks passed. The report is ready."},
	}}, nil
}
