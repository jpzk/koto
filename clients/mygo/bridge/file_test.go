package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

type fakeFiles struct {
	last *pb.ReadFileReq
	resp map[string]*pb.ReadFileResp
	errs map[string]error
}

func (f *fakeFiles) ReadFile(_ context.Context, in *pb.ReadFileReq, _ ...grpc.CallOption) (*pb.ReadFileResp, error) {
	f.last = in
	if err := f.errs[in.Path]; err != nil {
		return nil, err
	}
	if r := f.resp[in.Path]; r != nil {
		return r, nil
	}
	return nil, status.Error(codes.NotFound, "no such file")
}

func TestFileReadFile(t *testing.T) {
	s, _, code := testServer(t)
	png := []byte("\x89PNG\r\n\x1a\nfake")
	ff := &fakeFiles{
		resp: map[string]*pb.ReadFileResp{
			"goal/y/shot.png": {Mime: "image/png", Data: png, Size: int64(len(png))},
			"notes/x.md":      {Mime: "text/markdown", Data: []byte("# hi")},
			"evil.html":       {Mime: "text/html", Data: []byte("<script>")},
			"big.txt":         {Mime: "text/plain", Data: make([]byte, maxFile+1)},
		},
		errs: map[string]error{
			"secret/.env": status.Error(codes.PermissionDenied, "denied"),
			"../x":        status.Error(codes.InvalidArgument, "escape"),
			"down.png":    status.Error(codes.Unavailable, "vm stopped"),
			"boom.png":    status.Error(codes.Internal, "boom"),
		},
	}
	s.files = ff
	h := s.handler()
	c := login(t, h, code)
	get := func(path, method string) *httptest.ResponseRecorder {
		q := url.Values{"group": {"main"}, "session": {"default"}, "path": {path}}
		r := httptest.NewRequest(method, "http://127.0.0.1:7414/file?"+q.Encode(), nil)
		c.on(r)
		return do(h, r)
	}
	w := get("goal/y/shot.png", http.MethodGet)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), png) {
		t.Fatalf("png: %d %q", w.Code, w.Body.String())
	}
	hd := w.Header()
	if hd.Get("Content-Type") != "image/png" || hd.Get("X-Content-Type-Options") != "nosniff" ||
		hd.Get("Cache-Control") != "no-store" || hd.Get("Content-Security-Policy") == "" {
		t.Fatalf("png headers: %v", hd)
	}
	if ff.last.Group != "main" || ff.last.Session != "default" || ff.last.Path != "goal/y/shot.png" {
		t.Fatalf("req %+v", ff.last)
	}
	if ff.last.Preview {
		t.Error("a preview nobody asked for")
	}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414/file?group=main&path=goal/y/shot.png&preview=1", nil)
	c.on(r)
	if w := do(h, r); w.Code != 200 || !ff.last.Preview || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("preview: %d, asked %v, %v", w.Code, ff.last.Preview, w.Header())
	}
	if w := get("notes/x.md", http.MethodGet); w.Code != 200 || w.Header().Get("Content-Type") != "text/markdown; charset=utf-8" || w.Body.String() != "# hi" {
		t.Fatalf("md: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if w := get("notes/x.md", http.MethodHead); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "4" {
		t.Fatalf("head: %d %v", w.Code, w.Header())
	}
	for path, want := range map[string]int{
		"missing.txt": 404, "secret/.env": 403, "../x": 400, "down.png": 503,
		"boom.png": 502, "evil.html": 502, "big.txt": 502,
	} {
		if w := get(path, http.MethodGet); w.Code != want {
			t.Errorf("%s: %d want %d", path, w.Code, want)
		} else if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: error without nosniff", path)
		}
	}
	if w := get("", http.MethodGet); w.Code != 400 {
		t.Errorf("no path: %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7414/file?group=main&path=a.png", nil)
	r.Header.Set("Origin", "http://127.0.0.1:7414")
	c.on(r)
	if w := do(h, r); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("post: %d", w.Code)
	}
}
