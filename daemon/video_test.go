package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"koto-protocol/pb"
)

// vidRig serves the real handler behind the real stream interceptor. The
// caller is "phone", whose one role may send to tg and nothing else.
func vidRig(t *testing.T) pb.KotoClient {
	t.Helper()
	inboxRig(t)
	rcSet(t, &readFileRunning, func(string) bool { return false })
	rcSet(t, &videoHostFree, 0)
	inboxACL(t, `{"sender":{"send":["tg"]}}`)
	cert, _, _ := sec172Cert(t, "phone")
	th, fp := sha256.Sum256([]byte("vid-token")), sha256.Sum256(cert.Raw)
	for name, b := range map[string]string{
		"tokens.json":   `{"phone":{"hash":"` + hex.EncodeToString(th[:]) + `","roles":["sender"]}}`,
		"clients.allow": hex.EncodeToString(fp[:]) + " phone\n",
	} {
		if err := os.WriteFile(credFile(name), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := grpc.NewServer(grpc.StreamInterceptor(func(s any, ss grpc.ServerStream, i *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		ctx := peer.NewContext(ss.Context(), &peer.Peer{
			Addr:     &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1},
			AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}},
		})
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer vid-token"))
		return authStream(s, idStream{ss, ctx}, i, h)
	}))
	pb.RegisterKotoServer(srv, &kotoServer{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	cc, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close(); srv.Stop() })
	return pb.NewKotoClient(cc)
}

// vidTurns replaces the turn: it delivers as sendNow does and hands out the
// text the agent would get.
func vidTurns(t *testing.T) chan string {
	t.Helper()
	got := make(chan string, 8)
	prev := setTurnFn(func(g, session, msg string) error {
		got <- deliverVideos(g, msg, turnCancelCh(g, session))
		return nil
	})
	t.Cleanup(func() { setTurnFn(prev) })
	return got
}

// vidGuest is a guest agent that knows put_file, or an older one.
func vidGuest(t *testing.T, old bool, file func(name string, size int64, r io.Reader) error) {
	t.Helper()
	ln := fakeFC(t, "tg", func(port int, c net.Conn) {
		defer c.Close()
		req := &pb.AgentRequest{}
		if port != fcPortAgent || fcReadFrame(c, fcFrameMaxHost, req) != nil {
			return
		}
		p := req.GetPutFile()
		if old || p == nil {
			_ = fcWriteFrame(c, &pb.AgentResponse{Error: "unknown op <nil>"})
			return
		}
		_ = fcWriteFrame(c, &pb.AgentResponse{Ok: true})
		if p.Size == 0 {
			return
		}
		if err := file(p.Name, p.Size, io.LimitReader(c, p.Size)); err != nil {
			_ = fcWriteFrame(c, &pb.AgentResponse{Error: err.Error()})
			return
		}
		_ = fcWriteFrame(c, &pb.AgentResponse{Ok: true})
	})
	t.Cleanup(func() { ln.Close() })
}

// vidSend uploads what r holds, saying it is size bytes.
func vidSend(ctx context.Context, cl pb.KotoClient, h *pb.VideoHead, r io.Reader) error {
	st, err := cl.SendVideo(ctx)
	if err != nil {
		return err
	}
	err = st.Send(&pb.VideoPiece{Group: "tg", Head: h})
	for b := make([]byte, 256<<10); err == nil; {
		n, rerr := io.ReadFull(r, b)
		if n > 0 {
			err = st.Send(&pb.VideoPiece{Group: "tg", Data: b[:n]})
		}
		if rerr != nil {
			break
		}
	}
	resp, err := st.CloseAndRecv()
	if err == nil && resp.GetError() != "" {
		return errInBand(resp.GetError())
	}
	return err
}

type errInBand string

func (e errInBand) Error() string { return string(e) }

func vidHead(size int) *pb.VideoHead {
	return &pb.VideoHead{Msg: "look at this", Mime: "video/mp4", Size: int64(size)}
}

// vidGone waits until nothing of any video is left: no spool, no
// reservation, no open file, no name on the disk.
func vidGone(t *testing.T) {
	t.Helper()
	var left string
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		videoMu.Lock()
		n, total := len(videoSpools)+len(videoHeld), videoTotal
		videoMu.Unlock()
		left = ""
		if n != 0 || total != 0 {
			left = "a reservation"
		}
		if ents, _ := os.ReadDir(filepath.Join(vol("tg"), ".cs", "uploads")); len(ents) > 0 {
			left = "the file " + ents[0].Name()
		}
		fds, _ := os.ReadDir("/proc/self/fd")
		for _, fd := range fds {
			if to, _ := os.Readlink("/proc/self/fd/" + fd.Name()); strings.Contains(to, "/vid-") {
				left = "an open file " + to
			}
		}
		if left == "" {
			return
		}
	}
	t.Fatalf("%s is left", left)
}

func TestSendVideoReachesGuest(t *testing.T) {
	cl := vidRig(t)
	want := rcVideo(3<<20 + 77)
	var name string
	var file []byte
	vidGuest(t, false, func(n string, _ int64, r io.Reader) (err error) {
		if ents, _ := os.ReadDir(filepath.Join(vol("tg"), ".cs", "uploads")); len(ents) != 0 {
			t.Errorf("the waiting video has a name on the host: %s", ents[0].Name())
		}
		name = n
		file, err = io.ReadAll(r)
		return err
	})
	turns := vidTurns(t)
	if err := vidSend(t.Context(), cl, vidHead(len(want)), bytes.NewReader(want)); err != nil {
		t.Fatal(err)
	}
	if got := <-turns; got != "look at this\n[video: .cs/uploads/"+name+"]" || !sentVideoName(name) || !strings.HasSuffix(name, ".mp4") {
		t.Fatalf("the agent reads %q, the file is %q", got, name)
	}
	if !bytes.Equal(file, want) {
		t.Fatalf("the guest got %d bytes, not the %d sent", len(file), len(want))
	}
	if p, err := readFileCleanPath("/workspace/.cs/uploads/" + name); err != nil || p != ".cs/uploads/"+name {
		t.Fatalf("the chat cannot play it: %v", err)
	}
	vidGone(t)
}

// However an upload fails, no turn is queued and nothing is left behind.
func TestSendVideoLeavesNothing(t *testing.T) {
	cl := vidRig(t)
	turns := vidTurns(t)
	v := rcVideo(1 << 20)
	webm := vidHead(len(v))
	webm.Mime = "video/webm"
	compact := vidHead(len(v))
	compact.Msg = "/compact now"
	goal := vidHead(len(v))
	goal.Session = "goal-x"
	for name, c := range map[string]struct {
		head *pb.VideoHead
		body []byte
		want string
		prep func(t *testing.T)
	}{
		"over the limit":        {head: vidHead(sentVideoMaxSize + 1), body: v, want: "larger than 100 MiB"},
		"more than announced":   {head: vidHead(len(v) - 1), body: v, want: "larger than announced"},
		"ended early":           {head: vidHead(len(v) + 1), body: v, want: "ended early"},
		"nothing sent":          {head: vidHead(len(v)), want: "ended early"},
		"not a video":           {head: vidHead(len(v)), body: make([]byte, len(v)), want: "type not allowed"},
		"another type":          {head: webm, body: v, want: "not of the type"},
		"compact":               {head: compact, body: v, want: "no attachments"},
		"goal session":          {head: goal, body: v, want: "reserved"},
		"the queue says no":     {head: vidHead(len(v)), body: v, want: "stopping", prep: func(t *testing.T) { groupBarrierBegin("tg"); t.Cleanup(func() { groupBarrierEnd("tg") }) }},
		"the host disk is full": {head: vidHead(len(v)), body: v, want: "disk is too full", prep: func(t *testing.T) { rcSet(t, &videoHostFree, 1<<62) }},
		"the group's room is taken": {head: vidHead(len(v)), body: v, want: "too many videos", prep: func(t *testing.T) {
			for range 2 {
				s, err := openVideoSpool("tg", ".mp4", sentVideoMaxSize)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(s.close)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Run("", func(t *testing.T) {
				if c.prep != nil {
					c.prep(t)
				}
				err := vidSend(t.Context(), cl, c.head, bytes.NewReader(c.body))
				if _, ok := err.(errInBand); !ok || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("got %v, want %q", err, c.want)
				}
			})
			vidGone(t)
		})
	}

	// The client goes away, or stops sending, with half of it here.
	half := func(ctx context.Context) grpc.ClientStreamingClient[pb.VideoPiece, pb.BaseResp] {
		st, err := cl.SendVideo(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Send(&pb.VideoPiece{Group: "tg", Head: vidHead(len(v))})
		_ = st.Send(&pb.VideoPiece{Group: "tg", Data: v[:len(v)/2]})
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			videoMu.Lock()
			n := videoTotal
			videoMu.Unlock()
			if n > 0 {
				return st
			}
			if time.Now().After(end) {
				t.Fatal("the upload never started")
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	half(ctx)
	cancel()
	vidGone(t)
	rcSet(t, &videoIdle, 50*time.Millisecond)
	// Not CloseAndRecv: closing is an end, and this client only falls silent.
	if err := half(t.Context()).RecvMsg(&pb.BaseResp{}); rfCode(err) != codes.DeadlineExceeded {
		t.Fatalf("a stalled upload: %v", err)
	}
	vidGone(t)
	select {
	case m := <-turns:
		t.Fatalf("a turn ran: %q", m)
	default:
	}
}

// A video whose turn never runs goes with it.
func TestSendVideoDroppedWithItsTurn(t *testing.T) {
	cl := vidRig(t)
	busy, free := make(chan struct{}, 8), make(chan struct{})
	prev := setTurnFn(func(_, _, _ string) error { busy <- struct{}{}; <-free; return nil })
	t.Cleanup(func() { setTurnFn(prev) })
	if _, err := enqueueSend("tg", "", "first"); err != nil {
		t.Fatal(err)
	}
	<-busy
	v := rcVideo(1000)
	if err := vidSend(t.Context(), cl, vidHead(len(v)), bytes.NewReader(v)); err != nil {
		t.Fatal(err)
	}
	videoMu.Lock()
	n := len(videoSpools)
	videoMu.Unlock()
	if n != 1 {
		t.Fatalf("%d videos wait, want 1", n)
	}
	if n := dropQueued("tg"); n != 1 {
		t.Fatalf("%d dropped, want 1", n)
	}
	vidGone(t)
	close(free)
}

// An older guest image is named before the upload when the VM runs, and to
// the agent when it did not. A failed transfer does not stop the turn.
func TestSendVideoNotDelivered(t *testing.T) {
	cl := vidRig(t)
	turns := vidTurns(t)
	v := rcVideo(1000)
	check := vidHead(len(v))
	check.Check = true
	if err := vidSend(t.Context(), cl, check, strings.NewReader("")); err != nil {
		t.Fatalf("check: %v", err)
	}
	t.Run("old guest", func(t *testing.T) {
		vidGuest(t, true, nil)
		if err := vidSend(t.Context(), cl, vidHead(len(v)), bytes.NewReader(v)); err != nil {
			t.Fatal(err)
		}
		if got := <-turns; got != "look at this\n[video not delivered: "+videoOldGuest+"]" {
			t.Fatalf("the agent reads %q", got)
		}
		rcSet(t, &readFileRunning, func(string) bool { return true })
		if err := vidSend(t.Context(), cl, check, strings.NewReader("")); err == nil || err.Error() != videoOldGuest {
			t.Fatalf("check: %v", err)
		}
	})
	vidGone(t)
	t.Run("full guest", func(t *testing.T) {
		vidGuest(t, false, func(_ string, _ int64, r io.Reader) error {
			_, _ = io.Copy(io.Discard, r)
			return errInBand("disk\nfull")
		})
		if err := vidSend(t.Context(), cl, vidHead(len(v)), bytes.NewReader(v)); err != nil {
			t.Fatal(err)
		}
		if got := <-turns; !strings.HasPrefix(got, "look at this\n[video not delivered: disk") || strings.Count(got, "\n") != 1 {
			t.Fatalf("the agent reads %q", got)
		}
	})
	vidGone(t)
}

// The send grant covers videos, on every piece; no other grant does.
func TestSendVideoACL(t *testing.T) {
	cl := vidRig(t)
	v := rcVideo(1000)
	turns := vidTurns(t)
	try := func(groups ...string) error {
		st, err := cl.SendVideo(t.Context())
		if err != nil {
			return err
		}
		for i, g := range groups {
			p := &pb.VideoPiece{Group: g, Data: v}
			if i == 0 {
				p = &pb.VideoPiece{Group: g, Head: vidHead(len(v))}
			}
			_ = st.Send(p)
		}
		resp, err := st.CloseAndRecv()
		if err == nil && resp.Error != "" {
			err = errInBand(resp.Error)
		}
		return err
	}
	if err := try("peer", "peer"); rfCode(err) != codes.PermissionDenied {
		t.Fatalf("a group without the grant: %v", err)
	}
	if err := try("tg", "peer"); rfCode(err) != codes.PermissionDenied {
		t.Fatalf("the group changes to one without the grant: %v", err)
	}
	inboxACL(t, `{"sender":{"send_video":"*","history":"*"}}`)
	if err := try("tg", "tg"); rfCode(err) != codes.PermissionDenied {
		t.Fatalf("no send grant: %v", err)
	}
	vidGone(t)
	if len(turns) != 0 {
		t.Fatal("a turn was queued")
	}
}

// 100 MiB through the RPC, the spool and into the guest, with the client and
// the guest in this process too: the heap stays far below the file. The
// collector runs early, so that what counts is memory held, not garbage: that
// may otherwise grow with the heap the tests before this one left.
func TestSendVideoFlatMemory(t *testing.T) {
	cl := vidRig(t)
	sum := make(chan int64, 1)
	vidGuest(t, false, func(_ string, _ int64, r io.Reader) error {
		n, err := io.Copy(io.Discard, r)
		sum <- n
		return err
	})
	turns := vidTurns(t)
	defer debug.SetGCPercent(debug.SetGCPercent(10))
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
	head := rcVideo(4096)
	err := vidSend(t.Context(), cl, vidHead(sentVideoMaxSize),
		io.MultiReader(bytes.NewReader(head), io.LimitReader(vidZeros{}, sentVideoMaxSize-int64(len(head)))))
	if err != nil {
		t.Fatal(err)
	}
	<-turns
	close(stop)
	<-done
	if n := <-sum; n != sentVideoMaxSize {
		t.Fatalf("the guest got %d bytes", n)
	}
	t.Logf("heap %d MiB before, %d MiB at most", base>>20, peak>>20)
	if peak > base+40<<20 {
		t.Fatalf("the heap grew by %d MiB for a %d MiB video", (peak-base)>>20, sentVideoMaxSize>>20)
	}
	vidGone(t)
}

type vidZeros struct{}

func (vidZeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// One name below .cs opens, and nothing that only resembles it.
func TestSentVideoPath(t *testing.T) {
	const ok = "vid-1767081600000000000-0123456789abcdef"
	for p, want := range map[string]bool{
		".cs/uploads/" + ok + ".mp4": true, "/workspace/.cs/uploads/" + ok + ".webm": true,
		".cs/uploads/" + ok + ".mov": false, ".cs/uploads/" + ok: false, ".cs/uploads/img-1.png": false,
		".cs/uploads/vid--0123456789abcdef.mp4": false, ".cs/uploads/vid-1-0123456789ABCDEF.mp4": false,
		".cs/uploads/vid-1-0123.mp4": false, ".cs/uploads/x/" + ok + ".mp4": false, ".cs/" + ok + ".mp4": false,
		".cs/uploads/../log": false, "a/.cs/uploads/" + ok + ".mp4": false, ".cs/uploads/" + ok + ".mp4/x": false,
		".cs/config.json": false,
	} {
		if _, err := readFileCleanPath(p); (err == nil) != want {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// A login revoked while its video uploads gets no turn, although every piece
// was authorized when the upload began.
func TestSendVideoRevoked(t *testing.T) {
	cl := vidRig(t)
	turns := vidTurns(t)
	v := rcVideo(1000)
	st, err := cl.SendVideo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Send(&pb.VideoPiece{Group: "tg", Head: vidHead(len(v))})
	_ = st.Send(&pb.VideoPiece{Group: "tg", Data: v})
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		videoMu.Lock()
		n := len(videoSpools)
		videoMu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the upload never started")
		}
	}
	if err := os.WriteFile(credFile("tokens.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CloseAndRecv(); rfCode(err) != codes.Unauthenticated {
		t.Fatalf("a revoked login: %v", err)
	}
	vidGone(t)
	if len(turns) != 0 {
		t.Fatal("a turn was queued")
	}
}

// Small videos count too: each one that waits is an open file.
func TestSendVideoCount(t *testing.T) {
	cl := vidRig(t)
	v := rcVideo(1000)
	for range videoGroupFiles {
		s, err := openVideoSpool("tg", ".mp4", 1000)
		if err != nil {
			t.Fatal(err)
		}
		defer s.close()
	}
	if err := vidSend(t.Context(), cl, vidHead(len(v)), bytes.NewReader(v)); err == nil || !strings.Contains(err.Error(), "max 16") {
		t.Fatalf("one more: %v", err)
	}
}
