package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

var (
	vidA = strings.Repeat("a1", 16)
	vidB = strings.Repeat("b2", 16)
)

// fakeVideo is an honest daemon with one file. on (optional) runs before
// each answer and may change the file or the answer.
type fakeVideo struct {
	mu    sync.Mutex
	data  []byte
	id    string
	calls []*pb.ReadFileChunkReq
	on    func(f *fakeVideo, ctx context.Context, n int) error     // n = number of this call, from 1
	lie   func(in *pb.ReadFileChunkReq, out *pb.ReadFileChunkResp) // edits an answer
}

func (f *fakeVideo) ReadFileChunk(ctx context.Context, in *pb.ReadFileChunkReq, _ ...grpc.CallOption) (*pb.ReadFileChunkResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	if f.on != nil {
		if err := f.on(f, ctx, len(f.calls)); err != nil {
			return nil, err
		}
	}
	if in.Identity != "" && in.Identity != f.id {
		return nil, status.Error(codes.Aborted, "file changed while it was being read")
	}
	total := int64(len(f.data))
	out := &pb.ReadFileChunkResp{Mime: "video/mp4", Offset: in.Offset, Total: total, Mtime: 1, Identity: f.id}
	if n := min(in.Length, maxVideoChunk, total-in.Offset); n > 0 {
		out.Data = bytes.Clone(f.data[in.Offset : in.Offset+n])
	}
	if f.lie != nil {
		f.lie(in, out)
	}
	return out, nil
}

func (f *fakeVideo) seen() []*pb.ReadFileChunkReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*pb.ReadFileChunkReq(nil), f.calls...)
}

// videoServer serves the whole bridge handler on a real socket, logged in.
func videoServer(t *testing.T, rpc videoReader) (get func(method, path string, hdr ...string) *http.Request, c *http.Client) {
	t.Helper()
	s, _, code := testServer(t)
	s.videos = rpc
	cookie := login(t, s.handler(), code)
	ts := httptest.NewUnstartedServer(nil)
	var err error
	if s.hosts, err = newHostAllow(ts.Listener.Addr().String(), nil); err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = s.handler()
	ts.Start()
	t.Cleanup(ts.Close)
	return func(method, path string, hdr ...string) *http.Request {
		q := url.Values{"group": {"main"}, "session": {"s1"}, "path": {path},
			"ticket": {freshTicket(s, cookie.Value, videoRef{"main", "s1", path})}}
		r, _ := http.NewRequest(method, ts.URL+"/video?"+q.Encode(), nil)
		cookie.on(r)
		for i := 0; i < len(hdr); i += 2 {
			r.Header.Add(hdr[i], hdr[i+1])
		}
		return r
	}, ts.Client()
}

func videoBytes(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(7)).Read(b)
	return b
}

func TestVideoRanges(t *testing.T) {
	data := videoBytes(5<<20 + 321)
	size := len(data)
	f := &fakeVideo{data: data, id: vidA}
	req, c := videoServer(t, f)
	etag := `"` + vidA + `"`
	for _, tc := range []struct {
		name     string
		method   string
		hdr      []string
		code     int
		from, to int // body = data[from:to]
	}{
		{"whole", "GET", nil, 200, 0, size},
		{"safari probe", "GET", []string{"Range", "bytes=0-1"}, 206, 0, 2},
		{"open end from 0", "GET", []string{"Range", "bytes=0-"}, 206, 0, size},
		{"middle over chunks", "GET", []string{"Range", "bytes=1000000-4000000"}, 206, 1000000, 4000001},
		{"last byte", "GET", []string{"Range", fmt.Sprintf("bytes=%d-", size-1)}, 206, size - 1, size},
		{"suffix", "GET", []string{"Range", "bytes=-500"}, 206, size - 500, size},
		{"suffix over size", "GET", []string{"Range", "bytes=-99999999"}, 206, 0, size},
		{"end over size", "GET", []string{"Range", "bytes=5242880-99999999999"}, 206, 5242880, size},
		{"start at size", "GET", []string{"Range", fmt.Sprintf("bytes=%d-", size)}, 416, 0, 0},
		{"start far over", "GET", []string{"Range", "bytes=99999999999-"}, 416, 0, 0},
		{"backwards", "GET", []string{"Range", "bytes=9-3"}, 416, 0, 0},
		{"garbage", "GET", []string{"Range", "bytes=x-y"}, 416, 0, 0},
		{"several ranges", "GET", []string{"Range", "bytes=0-1,4000000-4000001"}, 200, 0, size},
		{"several headers", "GET", []string{"Range", "bytes=0-1", "Range", "bytes=5-6"}, 200, 0, size},
		{"other unit", "GET", []string{"Range", "seconds=1-2"}, 200, 0, size},
		{"if-range same", "GET", []string{"Range", "bytes=5-9", "If-Range", etag}, 206, 5, 10},
		{"if-range other", "GET", []string{"Range", "bytes=5-9", "If-Range", `"` + vidB + `"`}, 200, 0, size},
		{"if-range weak", "GET", []string{"Range", "bytes=5-9", "If-Range", "W/" + etag}, 200, 0, size},
		{"if-range date", "GET", []string{"Range", "bytes=5-9", "If-Range", time.Unix(1, 0).UTC().Format(http.TimeFormat)}, 200, 0, size},
		{"if-match other", "GET", []string{"If-Match", `"` + vidB + `"`}, 412, 0, 0},
		{"if-none-match", "GET", []string{"If-None-Match", etag}, 304, 0, 0},
		{"head", "HEAD", nil, 200, 0, size},
		{"head range", "HEAD", []string{"Range", "bytes=5-9"}, 206, 5, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(f.seen())
			resp, err := c.Do(req(tc.method, "out/clip.mp4", tc.hdr...))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != tc.code {
				t.Fatalf("%d, %v; want %d", resp.StatusCode, err, tc.code)
			}
			h := resp.Header
			if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
				t.Errorf("headers %v", h)
			}
			calls := f.seen()[before:]
			switch tc.code {
			case 200, 206:
				if h.Get("Accept-Ranges") != "bytes" || h.Get("Etag") != etag || h.Get("Content-Type") != "video/mp4" ||
					h.Get("Cache-Control") != "no-store" || h.Get("Last-Modified") != "" || resp.ContentLength != int64(tc.to-tc.from) {
					t.Errorf("headers %v, length %d", h, resp.ContentLength)
				}
				want := ""
				if tc.code == 206 {
					want = fmt.Sprintf("bytes %d-%d/%d", tc.from, tc.to-1, size)
				}
				if h.Get("Content-Range") != want {
					t.Errorf("Content-Range %q, want %q", h.Get("Content-Range"), want)
				}
				if tc.method == "HEAD" {
					if len(calls) != 1 || calls[0].Length != 0 {
						t.Errorf("HEAD read file data: %v", calls)
					}
				} else if !bytes.Equal(body, data[tc.from:tc.to]) {
					t.Errorf("wrong body, %d bytes", len(body))
				}
			case 416:
				if start := strings.HasPrefix(tc.name, "start"); start && h.Get("Content-Range") != fmt.Sprintf("bytes */%d", size) {
					t.Errorf("416 with Content-Range %q", h.Get("Content-Range"))
				}
				if len(calls) != 1 {
					t.Errorf("%d calls for a 416", len(calls))
				}
			}
			for i, q := range calls {
				if q.Group != "main" || q.Session != "s1" || q.Path != "out/clip.mp4" || q.Length > maxVideoChunk || (i > 0) != (q.Identity == vidA) {
					t.Errorf("call %d: %v", i, q)
				}
			}
			if strings.HasPrefix(tc.name, "safari") && (len(calls) != 2 || calls[1].Length > firstVideoChunk) {
				t.Errorf("two bytes cost %v", calls)
			}
		})
	}
}

// A file that changes, or a daemon answer that does not fit, after the
// headers are out: the client must see a broken body, never a complete one,
// and never a byte of the second version.
func TestVideoStopsMidway(t *testing.T) {
	defer func(w time.Duration) { videoRetryWait = w }(videoRetryWait)
	videoRetryWait = time.Millisecond
	old := videoBytes(6 << 20)
	for name, f := range map[string]*fakeVideo{
		"replaced": {on: func(f *fakeVideo, _ context.Context, n int) error {
			if n == 3 {
				f.data, f.id = bytes.Repeat([]byte("N"), len(old)), vidB
			}
			return nil
		}},
		"truncated": {on: func(f *fakeVideo, _ context.Context, n int) error {
			if n == 3 {
				f.data, f.id = f.data[:3<<20], vidB
			}
			return nil
		}},
		"vm stopped": {on: func(_ *fakeVideo, _ context.Context, n int) error {
			if n >= 3 {
				return status.Error(codes.Unavailable, "group not running")
			}
			return nil
		}},
		"other identity": {lie: func(in *pb.ReadFileChunkReq, out *pb.ReadFileChunkResp) {
			if in.Offset > 0 {
				out.Identity = vidB
			}
		}},
		"other total": {lie: func(in *pb.ReadFileChunkReq, out *pb.ReadFileChunkResp) {
			if in.Offset > 0 {
				out.Total++
			}
		}},
		"other type": {lie: func(in *pb.ReadFileChunkReq, out *pb.ReadFileChunkResp) {
			if in.Offset > 0 {
				out.Mime = "video/webm"
			}
		}},
		"other offset": {lie: func(in *pb.ReadFileChunkReq, out *pb.ReadFileChunkResp) {
			if in.Offset > 0 {
				out.Offset = 0
			}
		}},
		"short data": {lie: func(in *pb.ReadFileChunkReq, out *pb.ReadFileChunkResp) {
			if in.Offset > 0 {
				out.Data = out.Data[1:]
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f.data, f.id = old, vidA
			req, c := videoServer(t, f)
			resp, err := c.Do(req("GET", "a.mp4"))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if resp.StatusCode != 200 || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%d, %v; want a cut body", resp.StatusCode, err)
			}
			if len(body) != firstVideoChunk || !bytes.Equal(body, old[:len(body)]) {
				t.Fatalf("%d bytes reached the client", len(body))
			}
			want := 3
			if name == "vm stopped" {
				want += videoRetries
			}
			if n := len(f.seen()); n != want {
				t.Fatalf("%d calls, want no more after the failure", n)
			}
		})
	}
}

// Errors before the first byte become a status with a readable reason.
func TestVideoErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
		text string
	}{
		{status.Error(codes.NotFound, "no such file"), 404, "no such file"},
		{status.Error(codes.PermissionDenied, "symlinks are not followed"), 403, "symlinks"},
		{status.Error(codes.InvalidArgument, "hidden"), 400, "hidden"},
		{status.Error(codes.Unavailable, "group not running"), 503, "not running"},
		{status.Error(codes.ResourceExhausted, "too many"), 503, "too many"},
		{status.Error(codes.FailedPrecondition, "video reads need a newer guest image"), 409, "newer guest image"},
		{status.Error(codes.Aborted, "file changed"), 409, "changed"},
		{status.Error(codes.Internal, "guest answer refused"), 502, "refused"},
		{status.Error(codes.Unimplemented, "unknown method ReadFileChunk"), 501, "update it"},
	} {
		req, c := videoServer(t, &fakeVideo{on: func(*fakeVideo, context.Context, int) error { return tc.err }})
		resp, err := c.Do(req("GET", "a.mp4", "Range", "bytes=0-1"))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.code || !strings.Contains(string(body), tc.text) || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			(tc.code == 503) != (resp.Header.Get("Retry-After") != "") {
			t.Errorf("%v: %d %q %v", tc.err, resp.StatusCode, body, resp.Header)
		}
	}
	for name, lie := range map[string]func(*pb.ReadFileChunkReq, *pb.ReadFileChunkResp){
		"html":      func(_ *pb.ReadFileChunkReq, o *pb.ReadFileChunkResp) { o.Mime = "text/html" },
		"identity":  func(_ *pb.ReadFileChunkReq, o *pb.ReadFileChunkResp) { o.Identity = vidA[:30] + "\r\n" },
		"empty":     func(_ *pb.ReadFileChunkReq, o *pb.ReadFileChunkResp) { o.Total = 0 },
		"too large": func(_ *pb.ReadFileChunkReq, o *pb.ReadFileChunkResp) { o.Total = maxVideo + 1 },
	} {
		req, c := videoServer(t, &fakeVideo{data: videoBytes(100), id: vidA, lie: lie})
		resp, err := c.Do(req("GET", "a.mp4"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 502 || resp.Header.Get("Etag") != "" {
			t.Errorf("%s: %d %v", name, resp.StatusCode, resp.Header)
		}
	}
}

func TestVideoRequestChecks(t *testing.T) {
	f := &fakeVideo{data: videoBytes(10), id: vidA}
	req, c := videoServer(t, f)
	status := func(r *http.Request) int {
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	r := req("GET", "a.mp4")
	r.Header.Del("Cookie")
	if n := status(r); n != 401 {
		t.Errorf("no cookie: %d", n)
	}
	r = req("GET", "a.mp4")
	r.Host = "evil.example"
	if n := status(r); n != 421 {
		t.Errorf("foreign host: %d", n)
	}
	r = req("POST", "a.mp4")
	r.Header.Set("Origin", "http://"+r.URL.Host)
	if n := status(r); n != 405 {
		t.Errorf("post: %d", n)
	}
	if n := status(req("GET", "")); n != 400 {
		t.Errorf("no path: %d", n)
	}
	if n := len(f.seen()); n != 0 {
		t.Errorf("%d calls for refused requests", n)
	}
	req, c = videoServer(t, nil)
	if n := status(req("GET", "a.mp4")); n != 501 {
		t.Errorf("no rpc: %d", n)
	}
}

// A browser that goes away cancels the RPC in flight, and no other follows.
func TestVideoCancel(t *testing.T) {
	inRPC, gone := make(chan struct{}), make(chan struct{})
	f := &fakeVideo{data: videoBytes(6 << 20), id: vidA, on: func(_ *fakeVideo, ctx context.Context, n int) error {
		if n < 3 {
			return nil
		}
		close(inRPC)
		<-ctx.Done()
		close(gone)
		return status.FromContextError(ctx.Err()).Err()
	}}
	req, c := videoServer(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	resp, err := c.Do(req("GET", "a.mp4").WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-inRPC
	cancel()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the RPC outlives the browser")
	}
	if n := len(f.seen()); n != 3 {
		t.Fatalf("%d calls", n)
	}
}

// A browser that stops reading stops the chunk reads, and is dropped after
// videoStall.
func TestVideoSlowBrowser(t *testing.T) {
	old := videoStall
	videoStall = 700 * time.Millisecond
	t.Cleanup(func() { videoStall = old })
	f := &fakeVideo{data: videoBytes(200 << 20), id: vidA}
	req, c := videoServer(t, f)
	resp, err := c.Do(req("GET", "a.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	time.Sleep(400 * time.Millisecond)
	n := len(f.seen())
	if n > 20 {
		t.Fatalf("%d chunks read for a browser that reads nothing", n)
	}
	time.Sleep(time.Second)
	if m := len(f.seen()); m != n {
		t.Fatalf("still reading: %d then %d chunks", n, m)
	}
	if got, err := io.Copy(io.Discard, resp.Body); err == nil {
		t.Fatalf("stalled connection was kept, %d bytes", got)
	}
}

// An old daemon: a real gRPC server whose service lacks ReadFileChunk.
func TestVideoOldDaemon(t *testing.T) {
	desc := pb.Koto_ServiceDesc
	desc.Methods = nil
	for _, m := range pb.Koto_ServiceDesc.Methods {
		if m.MethodName != "ReadFileChunk" {
			desc.Methods = append(desc.Methods, m)
		}
	}
	if len(desc.Methods) != len(pb.Koto_ServiceDesc.Methods)-1 {
		t.Fatal("ReadFileChunk not found in the service")
	}
	gs := grpc.NewServer()
	gs.RegisterService(&desc, pb.UnimplementedKotoServer{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go gs.Serve(ln)
	defer gs.Stop()
	cc, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	req, c := videoServer(t, pb.NewKotoClient(cc))
	resp, err := c.Do(req("GET", "a.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 501 || !strings.Contains(string(body), "this koto daemon cannot stream video") {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
}

// A guest that misses an answer or two does not end the video.
func TestVideoLateAnswer(t *testing.T) {
	defer func(w time.Duration) { videoRetryWait = w }(videoRetryWait)
	videoRetryWait = time.Millisecond
	f := &fakeVideo{data: videoBytes(6 << 20), id: vidA, on: func(_ *fakeVideo, _ context.Context, n int) error {
		switch n {
		case 3, 4:
			return status.Error(codes.Unavailable, "agent response: i/o timeout")
		case 6:
			return status.Error(codes.ResourceExhausted, "too many concurrent video reads; retry shortly")
		}
		return nil
	}}
	req, c := videoServer(t, f)
	resp, err := c.Do(req("GET", "a.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || !bytes.Equal(body, f.data) {
		t.Fatalf("%d of %d bytes, %v", len(body), len(f.data), err)
	}
}
