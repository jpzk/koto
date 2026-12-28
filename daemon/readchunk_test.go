package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"koto-protocol/pb"
)

// The content rules are one file kept identical in both modules.
func TestReadChunkCheckInSync(t *testing.T) {
	a, err := os.ReadFile("readchunk_check.go")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../fcguest/readchunk_check.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("daemon/readchunk_check.go and fcguest/readchunk_check.go differ")
	}
}

var (
	rcID    = strings.Repeat("0a", readChunkIDLen/2)
	rcOther = strings.Repeat("0b", readChunkIDLen/2)
)

// rcVideo is an MP4 header followed by seeded random bytes, n in all.
func rcVideo(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	copy(b, "\x00\x00\x00\x14ftypisom\x00\x00\x02\x00mp41")
	return b
}

// rcAnswer is what an honest guest says about file.
func rcAnswer(file []byte, id string, q *pb.GuestReadChunkReq) *pb.AgentResponse {
	total := int64(len(file))
	c := &pb.GuestChunk{
		Mime: "video/mp4", Offset: q.GetOffset(), Total: total, Mtime: 42, Identity: id,
		Head: file[:min(total, readChunkHeadSize)],
	}
	if n := readChunkSpan(q.GetOffset(), q.GetLength(), total); n > 0 {
		c.Data = file[q.GetOffset() : q.GetOffset()+n]
	}
	return &pb.AgentResponse{Ok: true, Chunk: c}
}

// rcGuest puts a fake guest agent behind the real vsock dial and framing of
// group tg and marks the group running. answer nil = never answer.
func rcGuest(t *testing.T, answer func(*pb.GuestReadChunkReq) *pb.AgentResponse) (hungUp chan struct{}) {
	t.Helper()
	fcHarness(t)
	oldR := readFileRunning
	readFileRunning = func(string) bool { return true }
	hungUp = make(chan struct{}, 64)
	ln := fakeFC(t, "tg", func(port int, c net.Conn) {
		defer c.Close()
		req := &pb.AgentRequest{}
		if port != fcPortAgent || fcReadFrame(c, fcFrameMaxHost, req) != nil || req.GetReadChunk() == nil {
			t.Errorf("port %d, op %T", port, req.Op)
			return
		}
		if resp := answer(req.GetReadChunk()); resp != nil {
			_ = fcWriteFrame(c, resp)
			return
		}
		_, _ = c.Read(make([]byte, 1)) // returns when the daemon hangs up
		hungUp <- struct{}{}
	})
	t.Cleanup(func() { ln.Close(); readFileRunning = oldR })
	return hungUp
}

func rcSet[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func rcReq(off, n int64, id string) *pb.ReadFileChunkReq {
	return &pb.ReadFileChunkReq{Group: "tg", Path: "/workspace/out//clip.mp4", Offset: off, Length: n, Identity: id}
}

func rcIdle(t *testing.T) {
	t.Helper()
	if n := len(readChunkGlobal); n != 0 {
		t.Fatalf("%d global slots still taken", n)
	}
	if v, ok := readChunkGroups.Load("tg"); ok && len(v.(chan struct{})) != 0 {
		t.Fatal("group slots still taken")
	}
}

func TestReadChunkWholeVideoInPieces(t *testing.T) {
	want := rcVideo(2*readChunkMaxBytes + 777)
	rcGuest(t, func(q *pb.GuestReadChunkReq) *pb.AgentResponse {
		if q.Path != "out/clip.mp4" || q.Length > readChunkMaxBytes {
			t.Errorf("guest was asked for %q, %d bytes", q.Path, q.Length)
		}
		return rcAnswer(want, rcID, q)
	})
	var got []byte
	id, calls := "", 0
	for int64(len(got)) < int64(len(want)) {
		c, err := readChunkRPC(t.Context(), rcReq(int64(len(got)), 1<<40, id))
		if err != nil {
			t.Fatal(err)
		}
		if c.Mime != "video/mp4" || c.Total != int64(len(want)) || c.Offset != int64(len(got)) || c.Mtime != 42 || c.Identity != rcID {
			t.Fatalf("at %d: %s %d %d %d %s", len(got), c.Mime, c.Total, c.Offset, c.Mtime, c.Identity)
		}
		if n := proto.Size(c); n >= 4<<20 {
			t.Fatalf("answer of %d bytes is over gRPC's default receive limit", n)
		}
		id = c.Identity
		got = append(got, c.Data...)
		calls++
	}
	if calls != 3 || !bytes.Equal(got, want) {
		t.Fatalf("%d calls, equal=%v", calls, bytes.Equal(got, want))
	}
	for _, tc := range []struct{ off, n, want int64 }{
		{0, 0, 0}, {0, 2, 2}, {100, 1000, 1000}, {int64(len(want)) - 1, 9, 1}, {int64(len(want)), 9, 0}, {1 << 62, 1 << 62, 0},
	} {
		c, err := readChunkRPC(t.Context(), rcReq(tc.off, tc.n, rcID))
		if err != nil || int64(len(c.Data)) != tc.want || (tc.want > 0 && !bytes.Equal(c.Data, want[tc.off:tc.off+tc.want])) {
			t.Fatalf("%d+%d: %d bytes, %v", tc.off, tc.n, len(c.GetData()), err)
		}
	}
	rcIdle(t)
}

// Everything the guest says about a chunk is checked. Each row is one lie in
// an otherwise honest answer to a request at offset 100 (or at) for 1000 bytes.
func TestReadChunkLyingGuest(t *testing.T) {
	file := rcVideo(5000)
	for name, tc := range map[string]struct {
		at   int64
		lie  func(*pb.GuestChunk)
		want string
	}{
		"short data":       {100, func(c *pb.GuestChunk) { c.Data = c.Data[:999] }, "wrong length"},
		"long data":        {100, func(c *pb.GuestChunk) { c.Data = file[100:1101] }, "wrong length"},
		"no data":          {100, func(c *pb.GuestChunk) { c.Data = nil }, "wrong length"},
		"data past end":    {6000, func(c *pb.GuestChunk) { c.Data = []byte("x") }, "wrong length"},
		"other offset":     {100, func(c *pb.GuestChunk) { c.Offset = 200 }, "wrong offset"},
		"negative offset":  {100, func(c *pb.GuestChunk) { c.Offset = -1 }, "wrong offset"},
		"total zero":       {100, func(c *pb.GuestChunk) { c.Total = 0 }, "out of bounds"},
		"total negative":   {100, func(c *pb.GuestChunk) { c.Total = -5 }, "out of bounds"},
		"total over cap":   {100, func(c *pb.GuestChunk) { c.Total = readVideoMaxSize + 1 }, "out of bounds"},
		"total too small":  {100, func(c *pb.GuestChunk) { c.Total = 600 }, "wrong length"},
		"other identity":   {100, func(c *pb.GuestChunk) { c.Identity = rcOther }, "wrong identity"},
		"header injection": {100, func(c *pb.GuestChunk) { c.Identity = "a\r\nSet-Cookie: x=1" }, "malformed identity"},
		"no identity":      {100, func(c *pb.GuestChunk) { c.Identity = "" }, "malformed identity"},
		"no head":          {100, func(c *pb.GuestChunk) { c.Head = nil }, "wrong head length"},
		"long head":        {600, func(c *pb.GuestChunk) { c.Head = file[:513] }, "wrong head length"},
		"head not data":    {100, func(c *pb.GuestChunk) { c.Data = bytes.Repeat([]byte{1}, 1000) }, "head disagrees"},
		"html as video":    {600, func(c *pb.GuestChunk) { c.Head = bytes.Repeat([]byte("<html>.."), 64) }, "file type not allowed"},
		"html mime":        {100, func(c *pb.GuestChunk) { c.Mime = "text/html" }, "mime disagrees"},
		"webm mime":        {100, func(c *pb.GuestChunk) { c.Mime = "video/webm" }, "mime disagrees"},
	} {
		t.Run(name, func(t *testing.T) {
			rcGuest(t, func(q *pb.GuestReadChunkReq) *pb.AgentResponse {
				r := rcAnswer(file, rcID, q)
				r.Chunk = proto.Clone(r.Chunk).(*pb.GuestChunk)
				tc.lie(r.Chunk)
				return r
			})
			c, err := readChunkRPC(t.Context(), rcReq(tc.at, 1000, rcID))
			if c != nil || rfCode(err) != codes.Internal || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, %v; want Internal %q", c != nil, err, tc.want)
			}
		})
	}
	t.Run("no chunk", func(t *testing.T) {
		rcGuest(t, func(*pb.GuestReadChunkReq) *pb.AgentResponse {
			return &pb.AgentResponse{Ok: true, File: &pb.GuestFile{Mime: "text/plain"}}
		})
		if _, err := readChunkRPC(t.Context(), rcReq(0, 1, "")); rfCode(err) != codes.Internal {
			t.Fatal(err)
		}
	})
	t.Run("frame over the chunk bound", func(t *testing.T) {
		rcGuest(t, func(q *pb.GuestReadChunkReq) *pb.AgentResponse {
			r := rcAnswer(file, rcID, q)
			r.Chunk.Data = make([]byte, readChunkFrameMax+1)
			return r
		})
		_, err := readChunkRPC(t.Context(), rcReq(100, 1000, rcID))
		if rfCode(err) != codes.Unavailable || !strings.Contains(err.Error(), "channel maximum") {
			t.Fatalf("read into memory instead of refused by its length: %v", err)
		}
	})
	rcIdle(t)
}

// The guest's refusals: a file swapped, replaced or truncated between chunks,
// and an image from before read_chunk.
func TestReadChunkGuestRefusals(t *testing.T) {
	for msg, want := range map[string]struct {
		code codes.Code
		text string
	}{
		"file changed while it was being read": {codes.Aborted, "changed"},
		"symlinks are not followed":            {codes.PermissionDenied, "symlinks"},
		"no such file":                         {codes.NotFound, "no such file"},
		"not a regular file":                   {codes.FailedPrecondition, "regular"},
		errReadChunkType.Error():               {codes.FailedPrecondition, "mp4, webm"},
		"unknown op <nil>":                     {codes.FailedPrecondition, "newer guest image"},
	} {
		rcGuest(t, func(q *pb.GuestReadChunkReq) *pb.AgentResponse {
			if q.Identity != rcID {
				t.Errorf("identity %q did not reach the guest", q.Identity)
			}
			return &pb.AgentResponse{Error: msg}
		})
		c, err := readChunkRPC(t.Context(), rcReq(100, 1000, rcID))
		if c != nil || rfCode(err) != want.code || !strings.Contains(err.Error(), want.text) {
			t.Fatalf("%s: %v", msg, err)
		}
	}
	rcIdle(t)
}

func TestReadChunkRefusedBeforeGuest(t *testing.T) {
	rcSet(t, &readFileRunning, func(string) bool { return true })
	rcSet(t, &readChunkCall, func(context.Context, string, *pb.AgentRequest) (*pb.AgentResponse, error) {
		t.Error("guest called")
		return nil, errors.New("no")
	})
	for _, r := range []*pb.ReadFileChunkReq{
		{Group: "BAD GROUP", Path: "a.mp4"},
		{Group: "tg", Session: "bad session!", Path: "a.mp4"},
		{Group: "tg", Path: ""},
		{Group: "tg", Path: "../etc/passwd"},
		{Group: "tg", Path: "/etc/passwd"},
		{Group: "tg", Path: "a/../../b"},
		{Group: "tg", Path: ".secrets/a.mp4"},
		{Group: "tg", Path: "a.mp4", Offset: -1},
		{Group: "tg", Path: "a.mp4", Length: -1},
		{Group: "tg", Path: "a.mp4", Identity: "short"},
		{Group: "tg", Path: "a.mp4", Identity: strings.ToUpper(rcID)},
	} {
		if _, err := readChunkRPC(t.Context(), r); rfCode(err) != codes.InvalidArgument {
			t.Fatalf("%+v: %v", r, err)
		}
	}
}

// A stopped group answers Unavailable and is not booted (real fcRunning).
func TestReadChunkStoppedVMNotBooted(t *testing.T) {
	g := "rc-stopped-test"
	rcSet(t, &readChunkCall, func(context.Context, string, *pb.AgentRequest) (*pb.AgentResponse, error) {
		t.Error("guest dialed for a stopped group")
		return nil, errors.New("no")
	})
	_, err := (&kotoServer{}).ReadFileChunk(t.Context(), &pb.ReadFileChunkReq{Group: g, Path: "a.mp4", Length: 1})
	if rfCode(err) != codes.Unavailable {
		t.Fatal(err)
	}
	fcMu.Lock()
	_, booted := fcVMs[g]
	fcMu.Unlock()
	if _, serr := os.Stat(fcPidPath(g)); booted || !os.IsNotExist(serr) {
		t.Fatalf("booted=%v pidfile=%v", booted, serr)
	}
	if _, ok := readChunkGroups.Load(g); ok {
		t.Fatal("slot entry kept for a group that does not run")
	}
}

// A caller that goes away ends the guest round trip and frees the slots.
func TestReadChunkCancelHangsUpOnGuest(t *testing.T) {
	asked := make(chan struct{}, 1)
	hungUp := rcGuest(t, func(*pb.GuestReadChunkReq) *pb.AgentResponse { asked <- struct{}{}; return nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := readChunkRPC(ctx, rcReq(0, 1000, "")); done <- err }()
	<-asked
	cancel()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if rfCode(err) != codes.Canceled {
				t.Fatal(err)
			}
		case <-hungUp:
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled read still talks to the guest")
		}
	}
	rcIdle(t)
}

func TestReadChunkSilentGuestTimesOut(t *testing.T) {
	rcSet(t, &readChunkTimeout, 100*time.Millisecond)
	rcGuest(t, func(*pb.GuestReadChunkReq) *pb.AgentResponse { return nil })
	if _, err := readChunkRPC(t.Context(), rcReq(0, 1000, "")); rfCode(err) != codes.Unavailable {
		t.Fatal(err)
	}
	rcIdle(t)
}

// One group can fill its own slots only, the global limit holds over all
// groups, a waiter gets a freed slot, and ReadFile is not affected by any of it.
func TestReadChunkLimits(t *testing.T) {
	file := rcVideo(5000)
	var inGuest atomic.Int32
	block := make(chan struct{})
	entered := make(chan struct{}, 64)
	rcSet(t, &readFileRunning, func(string) bool { return true })
	rcSet(t, &readChunkSlotWait, 50*time.Millisecond)
	rcSet(t, &readChunkCall, func(_ context.Context, _ string, r *pb.AgentRequest) (*pb.AgentResponse, error) {
		inGuest.Add(1)
		defer inGuest.Add(-1)
		entered <- struct{}{}
		<-block
		return rcAnswer(file, rcID, r.GetReadChunk()), nil
	})
	read := func(g string) error {
		_, err := readChunkRPC(t.Context(), &pb.ReadFileChunkReq{Group: g, Path: "a.mp4", Length: 10})
		return err
	}
	done := make(chan error, 64)
	start := func(g string) { go func() { done <- read(g) }(); <-entered }
	for range readChunkMaxGroup {
		start("tg")
	}
	if err := read("tg"); rfCode(err) != codes.ResourceExhausted {
		t.Fatalf("group limit: %v", err)
	}
	groups := []string{"g1", "g2", "g3"}
	for i := range readChunkMaxGlobal - readChunkMaxGroup {
		start(groups[i/readChunkMaxGroup]) // another group is not held up by tg
	}
	if err := read("g9"); rfCode(err) != codes.ResourceExhausted {
		t.Fatalf("global limit: %v", err)
	}
	if n := inGuest.Load(); n != readChunkMaxGlobal {
		t.Fatalf("%d reads in the guests", n)
	}
	img := rfTestPNG(t, 2, 2)
	rcSet(t, &readFileCall, func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error) {
		return &pb.AgentResponse{Ok: true, File: &pb.GuestFile{Mime: "image/png", Data: img}}, nil
	})
	if _, err := readFileRPC(&pb.ReadFileReq{Group: "tg", Path: "a.png"}); err != nil {
		t.Fatalf("image read while every video slot is taken: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readChunkRPC(ctx, &pb.ReadFileChunkReq{Group: "tg", Path: "a.mp4"}); rfCode(err) != codes.Canceled {
		t.Fatalf("cancelled in the queue: %v", err)
	}
	readChunkSlotWait = 10 * time.Second
	go func() { done <- read("tg") }()
	close(block)
	for range readChunkMaxGlobal + 1 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	rcIdle(t)
}

// ReadFileChunk needs the read_file grant on the group and nothing else, and
// one video is one allowed line in the log.
func TestReadChunkACL(t *testing.T) {
	inboxRig(t)
	inboxACL(t, `{"viewer":{"read_file":["tg"]},"wrongverb":{"read_file_chunk":"*","history":"*"}}`)
	run := fmt.Sprintf("rc%d-", time.Now().UnixNano()) // the log ring outlives a test
	verb := verbFromMethod(pb.Koto_ReadFileChunk_FullMethodName)
	check := func(role string, r *pb.ReadFileChunkReq) codes.Code {
		return rfCode(aclCheck(t.Context(), clientIdentity{Name: run + role, Roles: []string{role}}, verb, r))
	}
	for _, tc := range []struct {
		role, group string
		want        codes.Code
	}{
		{"viewer", "tg", codes.OK}, {"viewer", "main", codes.PermissionDenied}, {"viewer", "", codes.PermissionDenied},
		{"wrongverb", "tg", codes.PermissionDenied}, {defaultRole, "main", codes.OK},
	} {
		for _, id := range []string{"", rcID} { // a later chunk is checked like the first
			if got := check(tc.role, &pb.ReadFileChunkReq{Group: tc.group, Identity: id}); got != tc.want {
				t.Fatalf("%s on %q id %q: %v", tc.role, tc.group, id, got)
			}
		}
	}
	count := func(s string) int { return strings.Count(logRingText(), s) }
	if n := count(run + "viewer (roles viewer) allowed read_file on"); n != 1 {
		t.Fatalf("%d allowed lines, want 1", n)
	}
	if n := count(run + `viewer (roles viewer) denied read_file on "main"`); n != 2 {
		t.Fatalf("%d denied lines, want 2", n)
	}
	if check("viewer", &pb.ReadFileChunkReq{Group: "tg", Identity: "x"}) != codes.OK || count(run+"viewer (roles viewer) allowed read_file on") != 2 {
		t.Fatal("a made-up identity hides the read from the log")
	}
}
