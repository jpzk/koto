package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

// grpcFiles is a daemon that only has ReadFile.
type grpcFiles struct {
	pb.UnimplementedKotoServer
	files map[string][]byte
	errs  map[string]error
}

func (g *grpcFiles) ReadFile(_ context.Context, in *pb.ReadFileReq) (*pb.ReadFileResp, error) {
	if err := g.errs[in.Path]; err != nil {
		return nil, err
	}
	d, ok := g.files[in.Path]
	if !ok {
		return nil, status.Error(codes.NotFound, "no such file")
	}
	return &pb.ReadFileResp{Mime: "image/png", Data: d, Size: int64(len(d))}, nil
}

// TestFileOverRealGRPC reads files through the bridge's own dial() and a
// TLS gRPC server on loopback: message size limits exist only on a real
// connection, a fake client never hits them.
func TestFileOverRealGRPC(t *testing.T) {
	png := func(n int) []byte {
		b := bytes.Repeat([]byte("koto"), n/4)
		copy(b, "\x89PNG\r\n\x1a\n")
		return b
	}
	gf := &grpcFiles{
		files: map[string][]byte{"e/small.png": png(1 << 10), "e/9mb.png": png(9 << 20), "e/max.png": png(maxFile), "e/20mb.png": png(20 << 20)},
		errs: map[string]error{
			"e/large.png":  status.Error(codes.FailedPrecondition, "file is larger than 10485760 bytes"),
			"e/text.png":   status.Error(codes.FailedPrecondition, "file type not allowed (png, jpeg, gif, webp, utf-8 text only)"),
			"e/broken.png": status.Error(codes.FailedPrecondition, "image/png header: unexpected EOF"),
			"e/empty.png":  status.Error(codes.FailedPrecondition, "image/png has empty dimensions"),
			"e/dir.png":    status.Error(codes.FailedPrecondition, "not a regular file"),
			"e/wide.png":   status.Error(codes.FailedPrecondition, "image is 90000x10, larger than 8192x8192"),
			"e/odd.png":    status.Error(codes.FailedPrecondition, "open: input/output error"),
			"e/busy.png":   status.Error(codes.ResourceExhausted, "too many concurrent file reads; retry shortly"),
			"e/off.png":    status.Error(codes.Unavailable, "group not running"),
		},
	}
	cf, kf, _ := selfSigned(t)
	cert, err := tls.LoadX509KeyPair(cf, kf)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13})))
	pb.RegisterKotoServer(gs, gf)
	go gs.Serve(l)
	t.Cleanup(gs.Stop)
	cli, cc, err := dial(dialConfig{Endpoint: l.Addr().String(), CA: cf, Cert: cf, Key: kf, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })

	s, _, code := testServer(t)
	s.files = cli
	h := s.handler()
	c := login(t, h, code)
	get := func(path string) *httptest.ResponseRecorder {
		q := url.Values{"group": {"main"}, "path": {path}}
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414/file?"+q.Encode(), nil)
		r.AddCookie(c)
		return do(h, r)
	}
	for _, p := range []string{"e/small.png", "e/9mb.png", "e/max.png"} {
		w := get(p)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || !bytes.Equal(w.Body.Bytes(), gf.files[p]) {
			t.Errorf("%s: %d %.200q, %d bytes of %d", p, w.Code, w.Header(), w.Body.Len(), len(gf.files[p]))
		}
	}
	for p, want := range map[string]int{
		"e/gone.png": 404, "e/20mb.png": 413, "e/large.png": 413, "e/text.png": 415, "e/broken.png": 415, "e/empty.png": 415,
		"e/dir.png": 415, "e/wide.png": 422, "e/odd.png": 502, "e/busy.png": 429, "e/off.png": 503,
	} {
		if w := get(p); w.Code != want {
			t.Errorf("%s: %d want %d (%q)", p, w.Code, want, w.Body.String())
		}
	}
	// The higher limit is this call's alone.
	_, err = cli.ReadFile(context.Background(), &pb.ReadFileReq{Group: "main", Path: "e/9mb.png"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Errorf("9 MiB without the option: %v, want ResourceExhausted", err)
	}
}
