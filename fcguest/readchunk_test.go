package main

import (
	"bytes"
	"errors"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"koto-protocol/pb"
)

// rcMP4 is an ftyp box (major, compatible brands) followed by n seeded
// random bytes; only the header matters to the chunk reader.
func rcMP4(n int, major string, compat ...string) []byte {
	b := []byte{0, 0, 0, byte(16 + 4*len(compat))}
	b = append(b, "ftyp"+major+"\x00\x00\x02\x00"+strings.Join(compat, "")...)
	tail := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(tail)
	return append(b, tail...)
}

// rcWebM is an EBML header with the given DocType plus n filler bytes.
func rcWebM(n int, doctype string) []byte {
	body := []byte{0x42, 0x86, 0x81, 1, 0x42, 0x82, 0x80 | byte(len(doctype))}
	body = append(body, doctype...)
	b := append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x01, 0, 0, 0, 0, 0, 0, byte(len(body))}, body...)
	return append(b, bytes.Repeat([]byte{7}, n)...)
}

func rcRead(root, p string, off, n int64, id string) (*pb.GuestChunk, error) {
	return readWorkspaceChunk(root, &pb.GuestReadChunkReq{Path: p, Offset: off, Length: n, Identity: id})
}

func rcMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadChunkWholeFileInPieces(t *testing.T) {
	root := t.TempDir()
	want := rcMP4(2*readChunkMaxBytes+12345, "isom", "mp41")
	rfWrite(t, root, "out/clip.bin", want) // the name says nothing
	var got []byte
	id, calls := "", 0
	for {
		c, err := rcRead(root, "/workspace/out/clip.bin", int64(len(got)), 1<<40, id)
		rcMust(t, err)
		if c.Total != int64(len(want)) || c.Offset != int64(len(got)) || c.Mime != "video/mp4" ||
			!readChunkIDValid(c.Identity) || !bytes.Equal(c.Head, want[:readChunkHeadSize]) || len(c.Data) > readChunkMaxBytes {
			t.Fatalf("chunk at %d: total %d mime %s id %q, %d bytes", c.Offset, c.Total, c.Mime, c.Identity, len(c.Data))
		}
		if len(c.Data) == 0 {
			break
		}
		id = c.Identity
		got = append(got, c.Data...)
		calls++
	}
	if calls != 3 || !bytes.Equal(got, want) {
		t.Fatalf("%d calls, %d of %d bytes, equal=%v", calls, len(got), len(want), bytes.Equal(got, want))
	}
}

func TestReadChunkRanges(t *testing.T) {
	root := t.TempDir()
	want := rcWebM(10000, "webm")
	total := int64(len(want))
	rfWrite(t, root, "a.webm", want)
	for _, tc := range []struct{ off, n, from, to int64 }{
		{0, 0, 0, 0}, // metadata only
		{0, 1, 0, 1},
		{0, 2, 0, 2},
		{5000, 100, 5000, 5100},
		{total - 1, 1, total - 1, total},
		{total - 10, 500, total - 10, total},
		{total, 1, 0, 0},
		{total + 5, 1, 0, 0},
		{1 << 62, 1 << 62, 0, 0},
		{0, 1 << 62, 0, total},
	} {
		c, err := rcRead(root, "a.webm", tc.off, tc.n, "")
		if err != nil || !bytes.Equal(c.Data, want[tc.from:tc.to]) || c.Total != total || c.Mime != "video/webm" {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	for _, tc := range [][2]int64{{-1, 1}, {0, -1}, {-1 << 63, 1}} {
		if _, err := rcRead(root, "a.webm", tc[0], tc[1], ""); err == nil {
			t.Fatalf("%v served", tc)
		}
	}
}

func TestReadChunkSniff(t *testing.T) {
	for name, tc := range map[string]struct {
		head []byte
		want string
	}{
		"isom":           {rcMP4(0, "isom"), "video/mp4"},
		"iso5":           {rcMP4(0, "iso5", "iso6", "mp41"), "video/mp4"},
		"m4v":            {rcMP4(0, "M4V ", "mp42"), "video/mp4"},
		"compat only":    {rcMP4(0, "XAVC", "XAVC", "mp42"), "video/mp4"},
		"webm":           {rcWebM(0, "webm"), "video/webm"},
		"webm padded":    {rcWebM(0, "webm\x00\x00"), "video/webm"},
		"quicktime":      {rcMP4(0, "qt  ", "mp42"), ""},
		"m4a audio":      {rcMP4(0, "M4A ", "mp42", "isom"), ""},
		"heic":           {rcMP4(0, "heic", "mif1"), ""},
		"avif":           {rcMP4(0, "avif", "mif1", "iso8"), ""},
		"unknown brand":  {rcMP4(0, "zzzz", "yyyy"), ""},
		"brand past box": {append([]byte("\x00\x00\x00\x10ftypzzzz\x00\x00\x00\x00"), "mp42"...), ""},
		"box too small":  {[]byte("\x00\x00\x00\x08ftypisom\x00\x00\x00\x00"), ""},
		"short ftyp":     {[]byte("\x00\x00\x00\x10ftypisom"), ""},
		"matroska":       {rcWebM(0, "matroska"), ""},
		"ebml only":      {[]byte{0x1a, 0x45, 0xdf, 0xa3}, ""},
		"ebml bad vint":  {[]byte{0x1a, 0x45, 0xdf, 0xa3, 0, 0, 0}, ""},
		"ebml cut":       {rcWebM(0, "webm")[:20], ""},
		"ebml huge el":   {[]byte{0x1a, 0x45, 0xdf, 0xa3, 0x8f, 0x42, 0x82, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 'w'}, ""},
		"empty":          {nil, ""},
		"html":           {[]byte("<html><script>alert(1)</script>"), ""},
		"png":            {rfPNG(t, 2, 2), ""},
	} {
		if got, err := readChunkSniff(tc.head); got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", name, got, err, tc.want)
		}
	}
	// By content, never by name; and refused wherever in the file one asks.
	root := t.TempDir()
	rfWrite(t, root, "fake.mp4", bytes.Repeat([]byte("text\n"), 1000))
	rfWrite(t, root, "empty.mp4", nil)
	for _, p := range []string{"fake.mp4", "empty.mp4"} {
		for _, off := range []int64{0, 1000} {
			if _, err := rcRead(root, p, off, 10, ""); !errors.Is(err, errReadChunkType) {
				t.Errorf("%s at %d: %v", p, off, err)
			}
		}
	}
}

func FuzzReadChunkSniff(f *testing.F) {
	f.Add(rcMP4(8, "isom", "mp41"))
	f.Add(rcWebM(8, "webm"))
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = readChunkSniff(b) })
}

func TestReadChunkPathRules(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "ws")
	clip := rcMP4(5000, "isom")
	rfWrite(t, parent, "out/secret.mp4", clip)
	rfWrite(t, root, "real/in.mp4", clip)
	rfWrite(t, root, ".hidden/in.mp4", clip)
	rcMust(t, os.Symlink(filepath.Join(parent, "out", "secret.mp4"), filepath.Join(root, "leaf.mp4")))
	rcMust(t, os.Symlink(filepath.Join(parent, "out"), filepath.Join(root, "dir")))
	rcMust(t, os.Symlink("real/in.mp4", filepath.Join(root, "inner.mp4")))
	rcMust(t, unix.Mkfifo(filepath.Join(root, "fifo"), 0o644))
	ln, err := net.Listen("unix", filepath.Join(root, "sock"))
	rcMust(t, err)
	defer ln.Close()
	good, err := rcRead(root, "real/in.mp4", 0, 10, "")
	rcMust(t, err)
	for _, p := range []string{
		"", ".", "..", "/etc/passwd", "../out/secret.mp4", "real/../real/in.mp4", "/workspace/../etc/passwd",
		".hidden/in.mp4", "leaf.mp4", "dir/secret.mp4", "inner.mp4", "real", "fifo", "sock", "nope.mp4", "real/in.mp4\x00",
	} {
		// On the first chunk and on a later one that names a good identity.
		for _, off := range []int64{0, 100} {
			done := make(chan error, 1)
			go func() { _, err := rcRead(root, p, off, 10, good.Identity); done <- err }()
			select {
			case err := <-done:
				if err == nil || errors.Is(err, errReadChunkChanged) {
					t.Errorf("%q at %d: %v", p, off, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%q: read hung", p)
			}
		}
	}
}

func TestReadChunkSizeCap(t *testing.T) {
	root := t.TempDir()
	rfWrite(t, root, "big.mp4", rcMP4(0, "isom"))
	p := filepath.Join(root, "big.mp4")
	rcMust(t, os.Truncate(p, readVideoMaxSize)) // sparse
	c, err := rcRead(root, "big.mp4", readVideoMaxSize-5, 100, "")
	if err != nil || len(c.Data) != 5 {
		t.Fatalf("file at the cap: %v", err)
	}
	rcMust(t, os.Truncate(p, readVideoMaxSize+1))
	if _, err := rcRead(root, "big.mp4", 0, 1, ""); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("file over the cap: %v", err)
	}
}

// What a worker can do to the file between two chunks, and inside one.
func TestReadChunkFileChanged(t *testing.T) {
	a := rcMP4(9000, "isom")
	b := append(bytes.Clone(a[:len(a)-1]), a[len(a)-1]^1) // same length, one byte differs
	type env struct{ root, p, outside string }
	for name, tc := range map[string]struct {
		do       func(t *testing.T, e env)
		want     string // error text between chunks
		inFlight string // same during a chunk, "" = the open descriptor is unaffected
	}{
		"replaced, same size": {func(t *testing.T, e env) {
			rcMust(t, os.WriteFile(e.p+".new", b, 0o644))
			rcMust(t, os.Rename(e.p+".new", e.p))
		}, "changed", "changed"}, // rename drops the old link: ctime moves
		"rewritten in place, mtime put back": {func(t *testing.T, e env) {
			st, err := os.Stat(e.p)
			rcMust(t, err)
			rcMust(t, os.WriteFile(e.p, b, 0o644))
			rcMust(t, os.Chtimes(e.p, st.ModTime(), st.ModTime()))
		}, "changed", "changed"},
		"truncated": {func(t *testing.T, e env) { rcMust(t, os.Truncate(e.p, 4000)) }, "changed", "changed"},
		"grown":     {func(t *testing.T, e env) { rcMust(t, os.Truncate(e.p, 20000)) }, "changed", "changed"},
		"symlink swapped in": {func(t *testing.T, e env) {
			rcMust(t, os.Remove(e.p))
			rcMust(t, os.Symlink(e.outside, e.p))
		}, "symlinks are not followed", "changed"},
		"parent swapped for a symlink": {func(t *testing.T, e env) {
			rcMust(t, os.Rename(filepath.Dir(e.p), filepath.Join(e.root, "old")))
			rcMust(t, os.Symlink(filepath.Dir(e.outside), filepath.Dir(e.p)))
		}, "symlinks are not followed", ""},
		"removed": {func(t *testing.T, e env) { rcMust(t, os.Remove(e.p)) }, "no such file", "changed"},
	} {
		setup := func(t *testing.T) env {
			parent := t.TempDir()
			root := filepath.Join(parent, "ws")
			rfWrite(t, parent, "out/clip.mp4", b)
			rfWrite(t, root, "v/clip.mp4", a)
			time.Sleep(20 * time.Millisecond) // past the coarse clock tick of older kernels
			return env{root, filepath.Join(root, "v", "clip.mp4"), filepath.Join(parent, "out", "clip.mp4")}
		}
		t.Run(name+"/between chunks", func(t *testing.T) {
			e := setup(t)
			c, err := rcRead(e.root, "v/clip.mp4", 0, 4096, "")
			rcMust(t, err)
			tc.do(t, e)
			if c, err := rcRead(e.root, "v/clip.mp4", 4096, 100, c.Identity); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("second chunk: %v %v", c, err)
			}
		})
		t.Run(name+"/during a chunk", func(t *testing.T) {
			e := setup(t)
			readChunkMidHook = func() { tc.do(t, e) }
			defer func() { readChunkMidHook = nil }()
			c, err := rcRead(e.root, "v/clip.mp4", 0, 1<<20, "")
			if tc.inFlight == "" {
				if err != nil || !bytes.Equal(c.Data, a) {
					t.Fatalf("pinned descriptor: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.inFlight) {
				t.Fatalf("chunk: %v", err)
			}
		})
	}
}

// Through the real dispatch: the op answers, and an op this image does not
// know (what an older image sees for read_chunk) gets the refusal the daemon
// turns into "needs a newer guest image", not silence.
func TestReadChunkDispatch(t *testing.T) {
	call := func(req *pb.AgentRequest) *pb.AgentResponse {
		t.Helper()
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		rcMust(t, err)
		host := os.NewFile(uintptr(fds[0]), "host")
		defer host.Close()
		go agentHandle(&vconn{os.NewFile(uintptr(fds[1]), "guest")})
		rcMust(t, writeFrame(host, req))
		resp := &pb.AgentResponse{}
		rcMust(t, readFrame(host, frameMaxHost, resp))
		return resp
	}
	r := call(&pb.AgentRequest{Op: &pb.AgentRequest_ReadChunk{ReadChunk: &pb.GuestReadChunkReq{Path: "../x"}}})
	if r.Ok || r.Error != "path may not contain .." {
		t.Fatalf("read_chunk: %+v", r)
	}
	future := &pb.AgentRequest{}
	future.ProtoReflect().SetUnknown([]byte{0xfa, 0x3e, 0}) // field 1007, empty message
	if r := call(future); r.Ok || !strings.HasPrefix(r.Error, "unknown op") {
		t.Fatalf("unknown op: %+v", r)
	}
}
