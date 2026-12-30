package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

// uploadDaemon is a daemon that only has SendVideo. It keeps a sum of the
// bytes, so that a test of the memory sees koto-web's.
type uploadDaemon struct {
	pb.UnimplementedKotoServer
	refuse string
	begun  chan struct{}
	ended  chan uploadSeen
}

type uploadSeen struct {
	head   *pb.VideoHead
	group  string
	size   int64
	sum    string
	queued bool // the stream came to its proper end
}

func (d *uploadDaemon) SendVideo(st grpc.ClientStreamingServer[pb.VideoPiece, pb.BaseResp]) error {
	var seen uploadSeen
	defer func() { d.ended <- seen }()
	p, err := st.Recv()
	if err != nil {
		return err
	}
	seen.head, seen.group = p.Head, p.Group
	if d.refuse != "" {
		return st.SendAndClose(&pb.BaseResp{Error: d.refuse})
	}
	h := sha256.New()
	for {
		p, err := st.Recv()
		if err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if p.Group != seen.group || p.Head != nil || len(p.Data) > 1<<20 {
			return status.Error(codes.InvalidArgument, "a broken piece")
		}
		if seen.size == 0 {
			d.begun <- struct{}{}
		}
		seen.size += int64(len(p.Data))
		h.Write(p.Data)
	}
	seen.sum, seen.queued = hex.EncodeToString(h.Sum(nil)), !seen.head.Check
	return st.SendAndClose(&pb.BaseResp{Ok: true})
}

func (d *uploadDaemon) end(t *testing.T) uploadSeen {
	t.Helper()
	select {
	case s := <-d.ended:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon's stream did not end")
		return uploadSeen{}
	}
}

// uploadSite is the whole bridge on a real socket, logged in, with a daemon
// behind the bridge's own dial.
type uploadSite struct {
	t     *testing.T
	s     *server
	d     *uploadDaemon
	url   string
	login loggedIn
	c     *http.Client
}

func newUploadSite(t *testing.T, srv pb.KotoServer) *uploadSite {
	t.Helper()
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
	pb.RegisterKotoServer(gs, srv)
	go gs.Serve(l)
	t.Cleanup(gs.Stop)
	cli, cc, err := dial(dialConfig{Endpoint: l.Addr().String(), CA: cf, Cert: cf, Key: kf, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	s, _, code := testServer(t)
	s.sender = cli
	in := login(t, s.handler(), code)
	ts := httptest.NewUnstartedServer(nil)
	if s.hosts, err = newHostAllow(ts.Listener.Addr().String(), nil); err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = s.handler()
	ts.Start()
	t.Cleanup(ts.Close)
	d, _ := srv.(*uploadDaemon)
	return &uploadSite{t, s, d, ts.URL, in, ts.Client()}
}

func newUploadDaemon() *uploadDaemon {
	return &uploadDaemon{begun: make(chan struct{}, 8), ended: make(chan uploadSeen, 8)}
}

func upHead(size int64) uploadHead {
	return uploadHead{Group: "main", Session: "s1", Text: "look \"here\"\nplease", Mime: "video/mp4", Size: size}
}

// request is an upload as the page makes it: video is n bytes.
func (u *uploadSite) request(ctx context.Context, hd uploadHead, video io.Reader, n int64) *http.Request {
	u.t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	j, _ := json.Marshal(hd)
	_ = m.WriteField("head", string(j))
	_, _ = m.CreateFormFile("video", "blob")
	before := b.Len()
	_ = m.Close()
	all := b.Bytes()
	r, err := http.NewRequestWithContext(ctx, "POST", u.url+"/upload",
		io.MultiReader(bytes.NewReader(all[:before]), video, bytes.NewReader(all[before:])))
	if err != nil {
		u.t.Fatal(err)
	}
	r.ContentLength = int64(len(all)) + n
	r.Header.Set("Content-Type", m.FormDataContentType())
	u.dress(r)
	return r
}

func (u *uploadSite) dress(r *http.Request) {
	r.Header.Set("Origin", u.url)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	u.login.on(r)
}

func (u *uploadSite) do(r *http.Request) (int, string) {
	u.t.Helper()
	resp, err := u.c.Do(r)
	if err != nil {
		u.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func (u *uploadSite) check(hd uploadHead) (int, string) {
	u.t.Helper()
	j, _ := json.Marshal(hd)
	r, _ := http.NewRequest("POST", u.url+"/upload", bytes.NewReader(j))
	r.Header.Set("Content-Type", "application/json")
	u.dress(r)
	return u.do(r)
}

// idle waits until no upload counts any more.
func (u *uploadSite) idle() {
	u.t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		u.s.vmu.Lock()
		n := len(u.s.uploads)
		u.s.vmu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(end) {
			u.t.Fatal("an upload still counts")
		}
	}
}

func TestUploadReachesDaemon(t *testing.T) {
	u := newUploadSite(t, newUploadDaemon())
	v := videoBytes(3<<20 + 77)
	hd := upHead(int64(len(v)))
	if code, msg := u.check(hd); code != http.StatusNoContent {
		t.Fatalf("check: %d %q", code, msg)
	}
	if s := u.d.end(t); !s.head.Check || s.size != 0 || s.queued {
		t.Fatalf("check reached the daemon as %+v", s)
	}
	if code, msg := u.do(u.request(t.Context(), hd, bytes.NewReader(v), hd.Size)); code != http.StatusNoContent {
		t.Fatalf("%d %q", code, msg)
	}
	sum := sha256.Sum256(v)
	s := u.d.end(t)
	if !s.queued || s.sum != hex.EncodeToString(sum[:]) || s.group != "main" || s.head.Session != "s1" || s.head.Msg != hd.Text ||
		s.head.Mime != "video/mp4" || s.head.Size != hd.Size || s.head.Check {
		t.Fatalf("the daemon got %+v", s)
	}
	u.idle()
}

// Login, origin and sizes are looked at before the daemon hears anything, and
// whatever is wrong with the bytes, the prompt is not queued.
func TestUploadRefused(t *testing.T) {
	u := newUploadSite(t, newUploadDaemon())
	v := videoBytes(1 << 20)
	n := int64(len(v))
	for name, c := range map[string]struct {
		size   int64 // announced in the head
		body   []byte
		edit   func(r *http.Request)
		code   int
		daemon bool // it hears of the upload
	}{
		"no login":          {n, v, func(r *http.Request) { r.Header.Del("Cookie"); r.Header.Del(secretHeader) }, 401, false},
		"cookie only":       {n, v, func(r *http.Request) { r.Header.Del(secretHeader) }, 401, false},
		"secret only":       {n, v, func(r *http.Request) { r.Header.Del("Cookie") }, 401, false},
		"another origin":    {n, v, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403, false},
		"no origin":         {n, v, func(r *http.Request) { r.Header.Del("Origin") }, 403, false},
		"another port":      {n, v, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }, 403, false},
		"GET":               {n, v, func(r *http.Request) { r.Method = "GET" }, 405, false},
		"no length":         {n, v, func(r *http.Request) { r.ContentLength = -1 }, 411, false},
		"head too large":    {maxUpload + 1, v, nil, 413, false},
		"empty":             {0, nil, nil, 400, false},
		"more than it says": {n - 1, v, nil, 400, true},
		"less than it says": {n + 1, v, nil, 400, true},
		"not a form":        {n, v, func(r *http.Request) { r.Header.Set("Content-Type", "video/mp4") }, 415, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := u.request(t.Context(), upHead(c.size), bytes.NewReader(c.body), int64(len(c.body)))
			if c.edit != nil {
				c.edit(r)
			}
			if code, msg := u.do(r); code != c.code {
				t.Fatalf("%d %q, want %d", code, msg, c.code)
			}
			if c.daemon {
				if s := u.d.end(t); s.queued {
					t.Fatalf("queued: %+v", s)
				}
			}
			if len(u.d.ended) != 0 {
				t.Fatal("the daemon heard of it")
			}
		})
	}
	t.Run("request too large", func(t *testing.T) {
		// Refused by its length: a client that waits for the answer sends nothing.
		c, err := net.Dial("tcp", strings.TrimPrefix(u.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "POST /upload HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nCookie: %s=%s\r\n%s: %s\r\nContent-Type: multipart/form-data; boundary=x\r\nContent-Length: %d\r\n\r\n",
			c.RemoteAddr(), u.url, cookieName, u.login.Value, secretHeader, u.login.secret, int64(maxUpload+maxUploadExtra+1))
		b := make([]byte, 12)
		if _, err := io.ReadFull(c, b); err != nil || string(b) != "HTTP/1.1 413" {
			t.Fatalf("%q, %v", b, err)
		}
	})
	t.Run("the daemon says no", func(t *testing.T) {
		u.d.refuse = "the host's disk is too full for this video"
		defer func() { u.d.refuse = "" }()
		if code, msg := u.check(upHead(n)); code != http.StatusConflict || msg != u.d.refuse {
			t.Fatalf("%d %q", code, msg)
		}
		u.d.end(t)
	})
	t.Run("old daemon", func(t *testing.T) {
		old := newUploadSite(t, pb.UnimplementedKotoServer{})
		if code, msg := old.check(upHead(n)); code != http.StatusNotImplemented || !strings.Contains(msg, "update it") {
			t.Fatalf("%d %q", code, msg)
		}
	})
	u.idle()
}

// A cancel, a logout, a browser that falls silent: the daemon's stream breaks
// off, which queues nothing and leaves nothing there (daemon/video_test.go).
func TestUploadBrokenOff(t *testing.T) {
	stall := uploadStall
	t.Cleanup(func() { uploadStall = stall })
	for name, end := range map[string]func(u *uploadSite, cancel func()){
		"cancel": func(_ *uploadSite, cancel func()) { cancel() },
		"logout": func(u *uploadSite, _ func()) { u.s.auth.revoke(u.login.Value) },
		"stall":  func(*uploadSite, func()) {},
	} {
		t.Run(name, func(t *testing.T) {
			uploadStall = stall
			if name == "stall" {
				uploadStall = 200 * time.Millisecond
			}
			u := newUploadSite(t, newUploadDaemon())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pr, pw := io.Pipe()
			defer pw.Close()
			v := videoBytes(2 << 20)
			r := u.request(ctx, upHead(int64(len(v))), pr, int64(len(v)))
			go func() {
				if resp, err := u.c.Do(r); err == nil {
					if resp.StatusCode < 300 {
						t.Errorf("answered %d", resp.StatusCode)
					}
					resp.Body.Close()
				}
			}()
			go pw.Write(v[:len(v)/2])
			select {
			case <-u.d.begun:
			case <-time.After(5 * time.Second):
				t.Fatal("the upload never started")
			}
			end(u, cancel)
			if s := u.d.end(t); s.queued || s.size == 0 {
				t.Fatalf("the daemon saw %+v", s)
			}
			u.idle()
		})
	}
}

// The largest video goes through with little memory, the client and the
// daemon of the test included.
func TestUploadFlatMemory(t *testing.T) {
	u := newUploadSite(t, newUploadDaemon())
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	base, peak := m.HeapAlloc, uint64(0)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc)
			}
		}
	}()
	code, msg := u.do(u.request(t.Context(), upHead(maxUpload), io.LimitReader(uploadZeros{}, maxUpload), maxUpload))
	close(stop)
	<-done
	if s := u.d.end(t); code != http.StatusNoContent || s.size != maxUpload || !s.queued {
		t.Fatalf("%d %q, the daemon got %d bytes", code, msg, s.size)
	}
	t.Logf("heap %d MiB before, %d MiB at most", base>>20, peak>>20)
	if peak > base+30<<20 {
		t.Fatalf("the heap grew by %d MiB for a %d MiB video", (peak-base)>>20, maxUpload>>20)
	}
}

type uploadZeros struct{}

func (uploadZeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Two uploads at once per login, the next one hears why not.
func TestUploadsPerLogin(t *testing.T) {
	u := newUploadSite(t, newUploadDaemon())
	r := httptest.NewRequest("POST", "/upload", nil)
	u.login.on(r)
	for range maxSessionUploads {
		release, ok := u.s.takeUpload(r)
		if !ok {
			t.Fatal("refused too early")
		}
		defer release()
	}
	if code, msg := u.check(upHead(1)); code != http.StatusTooManyRequests {
		t.Fatalf("%d %q", code, msg)
	}
}

// The daemon's line for a video belongs to the user's message, live and after
// a reload, and is not part of the text of a prompt that waits.
func TestVideoLine(t *testing.T) {
	const line = "[video: .cs/uploads/vid-1767081600000000000-0123456789abcdef.mp4]"
	for _, l := range []string{line, "[video not delivered: disk full]"} {
		for _, live := range []bool{true, false} {
			tr := &translator{group: "tg", live: live}
			tr.apply(&pb.Event{Event: "prompt", Msg: "look", Ts: 1})
			f := tr.apply(&pb.Event{Event: "done", Text: l, Ts: 1.1})
			if m, ok := f[0].(msgFrame); len(f) != 1 || !ok || m.Role != "user" || m.ID != "u-"+fmtTs(1) || m.Text != "look\n"+l {
				t.Fatalf("live %v: %+v", live, f)
			}
			tr.apply(&pb.Event{Event: "done", Text: line, Ts: 1.2})
			f = tr.flushSegment()
			if m, ok := f[0].(msgFrame); !ok || m.Role != "assistant" {
				t.Fatalf("an agent's own line: %+v", f)
			}
		}
	}
	for _, c := range []struct {
		text, want string
		image, vid bool
	}{
		{"look\n" + line, "look", true, true},
		{line, "", true, true},
		{"look\n" + line, "look\n" + line, false, false}, // the user typed it
		{"look\n" + line[:40], "look\n" + line[:40], true, false},
	} {
		if s, v := queuedText(&pb.QueuedPrompt{Text: c.text, Image: c.image}); s != c.want || v != c.vid {
			t.Errorf("%q: %q %v", c.text, s, v)
		}
	}
	for _, l := range []string{"[video: out/a.mp4]", "[video: .cs/uploads/vid-1-0123456789abcdef.mov]", "[video: .cs/uploads/vid-1-0123456789abcdef.mp4", "[video: .cs/uploads/vid-1/2-0123456789abcdef.mp4]", ""} {
		if sentVideoLine(l) {
			t.Errorf("%q is taken for the daemon's line", l)
		}
	}
}
