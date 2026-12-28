package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"os"
	"testing"
	"time"

	"koto-protocol/pb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func rfTestPNG(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	out := b.Bytes()
	binary.BigEndian.PutUint32(out[16:20], w)
	binary.BigEndian.PutUint32(out[20:24], h)
	binary.BigEndian.PutUint32(out[29:33], crc32.ChecksumIEEE(out[12:29]))
	return out
}

// rfSeams swaps the running check and the guest round trip for the test.
func rfSeams(t *testing.T, running bool, call func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error)) *int {
	t.Helper()
	calls := new(int)
	oldR, oldC := readFileRunning, readFileCall
	t.Cleanup(func() { readFileRunning, readFileCall = oldR, oldC })
	readFileRunning = func(string) bool { return running }
	readFileCall = func(g string, r *pb.AgentRequest, d time.Duration) (*pb.AgentResponse, error) {
		*calls++
		return call(g, r, d)
	}
	return calls
}

func rfCode(err error) codes.Code { return status.Code(err) }

// The content rules are one file kept identical in both modules.
func TestReadFileCheckInSync(t *testing.T) {
	a, err := os.ReadFile("readfile_check.go")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../fcguest/readfile_check.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("daemon/readfile_check.go and fcguest/readfile_check.go differ")
	}
}

// A stopped group answers Unavailable and is NOT booted: the real fcRunning
// is used, the guest is never dialed, and no VM or pidfile appears.
func TestReadFileStoppedVMNotBooted(t *testing.T) {
	g := "rf-stopped-test"
	oldC := readFileCall
	t.Cleanup(func() { readFileCall = oldC })
	dialed := false
	readFileCall = func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error) {
		dialed = true
		return nil, errors.New("must not dial")
	}
	_, err := (&kotoServer{}).ReadFile(t.Context(), &pb.ReadFileReq{Group: g, Path: "a.png"})
	if rfCode(err) != codes.Unavailable {
		t.Fatalf("stopped group: %v", err)
	}
	if dialed {
		t.Fatal("guest dialed for a stopped group")
	}
	fcMu.Lock()
	_, booted := fcVMs[g]
	fcMu.Unlock()
	if booted {
		t.Fatal("ReadFile registered a VM for a stopped group")
	}
	if _, err := os.Stat(fcPidPath(g)); !os.IsNotExist(err) {
		t.Fatalf("pidfile for stopped group: %v", err)
	}
	if fcRunning(g) {
		t.Fatal("group running after ReadFile")
	}
}

func TestReadFileRefusedBeforeGuest(t *testing.T) {
	calls := rfSeams(t, true, func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error) {
		return &pb.AgentResponse{Ok: true}, nil
	})
	for _, r := range []*pb.ReadFileReq{
		{Group: "BAD GROUP", Path: "a.png"},
		{Group: "g", Session: "bad session!", Path: "a.png"},
		{Group: "g", Path: "../etc/passwd"},
		{Group: "g", Path: "/workspace/../etc/passwd"},
		{Group: "g", Path: "/etc/passwd"},
		{Group: "g", Path: "a/../../b"},
		{Group: "g", Path: ".secrets/gh_token"},
		{Group: "g", Path: ""},
	} {
		if _, err := readFileRPC(r); rfCode(err) != codes.InvalidArgument {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	if *calls != 0 {
		t.Fatalf("guest called %d times for refused paths", *calls)
	}
}

func TestReadFileServesAndCleansPath(t *testing.T) {
	img := rfTestPNG(t, 2, 2)
	var sent string
	rfSeams(t, true, func(g string, r *pb.AgentRequest, _ time.Duration) (*pb.AgentResponse, error) {
		sent = r.GetReadFile().GetPath()
		return &pb.AgentResponse{Ok: true, File: &pb.GuestFile{Mime: "image/png", Data: img, Mtime: 42}}, nil
	})
	resp, err := readFileRPC(&pb.ReadFileReq{Group: "g", Session: "s1", Path: "/workspace/out//./a.png"})
	if err != nil {
		t.Fatal(err)
	}
	if sent != "out/a.png" {
		t.Fatalf("guest got path %q", sent)
	}
	if resp.Mime != "image/png" || resp.Size != int64(len(img)) || resp.Mtime != 42 || sha256.Sum256(resp.Data) != sha256.Sum256(img) {
		t.Fatalf("resp %s %d %d", resp.Mime, resp.Size, resp.Mtime)
	}
}

// The guest is untrusted: what it returns is re-checked on the host.
func TestReadFileHostRechecksGuestBytes(t *testing.T) {
	for name, f := range map[string]*pb.GuestFile{
		"oversized":  {Mime: "text/plain", Data: bytes.Repeat([]byte("a"), readFileMaxSize+1)},
		"elf":        {Mime: "text/plain", Data: []byte("\x7fELF\x02\x01\x01\x00")},
		"bomb":       {Mime: "image/png", Data: rfTestPNG(t, 1<<20, 1<<20)},
		"wrong mime": {Mime: "text/plain", Data: rfTestPNG(t, 2, 2)},
		"no file":    nil,
	} {
		rfSeams(t, true, func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error) {
			return &pb.AgentResponse{Ok: true, File: f}, nil
		})
		if resp, err := readFileRPC(&pb.ReadFileReq{Group: "g", Path: "x.txt"}); err == nil {
			t.Fatalf("%s: served %s", name, resp.Mime)
		}
	}
}

func TestReadFileGuestErrors(t *testing.T) {
	rfSeams(t, true, func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error) {
		return nil, errors.New("vsock CONNECT 10000: refused")
	})
	if _, err := readFileRPC(&pb.ReadFileReq{Group: "g", Path: "a.png"}); rfCode(err) != codes.Unavailable {
		t.Fatalf("transport failure: %v", err)
	}
	for msg, want := range map[string]codes.Code{
		"no such file":              codes.NotFound,
		"symlinks are not followed": codes.PermissionDenied,
		"not a regular file":        codes.FailedPrecondition,
	} {
		rfSeams(t, true, func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error) {
			return &pb.AgentResponse{Ok: false, Error: msg}, errors.New(msg)
		})
		if _, err := readFileRPC(&pb.ReadFileReq{Group: "g", Path: "a.png"}); rfCode(err) != want {
			t.Fatalf("%s: %v", msg, err)
		}
	}
}

// read_file is authorized like history / job_logs: group-scoped, and a role
// needs the read_file verb itself (new verbs are denied by default).
func TestReadFileACL(t *testing.T) {
	if v := verbFromMethod("/koto.Koto/ReadFile"); v != "read_file" {
		t.Fatalf("verb %q", v)
	}
	tgt, targeted := targetOf(&pb.ReadFileReq{Group: "dev", Path: "a.png"})
	if tgt != "dev" || !targeted {
		t.Fatalf("targetOf = %q %v", tgt, targeted)
	}
	acl := parseACL([]byte(`{"viewer":{"history":["dev"],"read_file":["dev"]},"histonly":{"history":"*"}}`))
	if !roleAllowed(acl, "viewer", "read_file", "dev", true) {
		t.Fatal("viewer denied on dev")
	}
	if roleAllowed(acl, "viewer", "read_file", "main", true) {
		t.Fatal("viewer allowed on main")
	}
	if roleAllowed(acl, "histonly", "read_file", "dev", true) {
		t.Fatal("history grant implied read_file")
	}
	if !roleAllowed(acl, defaultRole, "read_file", "anything", true) {
		t.Fatal("admin denied")
	}
}
