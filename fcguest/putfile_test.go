package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"koto-protocol/pb"
)

const putName = "vid-1767081600000000000-0123456789abcdef.mp4"

// putRig is a workspace with .cs, as the guest has it.
func putRig(t *testing.T) (root, cs string) {
	t.Helper()
	old := putFileDiskFree
	putFileDiskFree = 0
	t.Cleanup(func() { putFileDiskFree = old })
	root = t.TempDir()
	cs = filepath.Join(root, ".cs")
	rcMust(t, os.Mkdir(cs, 0o755))
	return root, cs
}

// put runs the op over body and returns its answers, "" for ok.
func put(t *testing.T, cs, name string, size int64, body []byte) (answers []string) {
	t.Helper()
	var out bytes.Buffer
	handlePutFile(&out, bytes.NewReader(body), &pb.GuestPutFileReq{Name: name, Size: size}, cs)
	for {
		r := &pb.AgentResponse{}
		if err := readFrame(&out, frameMaxHost, r); err == io.EOF {
			return answers
		} else if err != nil {
			t.Fatal(err)
		}
		if r.Ok != (r.Error == "") {
			t.Fatalf("answer %v", r)
		}
		answers = append(answers, r.Error)
	}
}

func putNames(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var s []string
	for _, e := range ents {
		s = append(s, e.Name())
	}
	return strings.Join(s, " ")
}

func TestPutFile(t *testing.T) {
	root, cs := putRig(t)
	want := rcMP4(200_000, "isom", "mp41")
	if a := put(t, cs, "", 0, nil); len(a) != 1 || a[0] != "" || putNames(t, cs) != "" {
		t.Fatalf("asked only: %q, %s", a, putNames(t, cs))
	}
	// What a killed VM left goes, a picture stays, and a turn that runs
	// again brings the same file once more.
	rfWrite(t, cs, "uploads/.put-vid-1-0.mp4", want)
	rfWrite(t, cs, "uploads/img-1.png", []byte("x"))
	for range 2 {
		if a := put(t, cs, putName, int64(len(want)), append(bytes.Clone(want), "more"...)); len(a) != 2 || a[0]+a[1] != "" {
			t.Fatalf("answers %q", a)
		}
		if n := putNames(t, filepath.Join(cs, "uploads")); n != "img-1.png "+putName {
			t.Fatalf("uploads holds %s", n)
		}
	}
	c, err := rcRead(root, ".cs/uploads/"+putName, 0, int64(len(want)), "")
	rcMust(t, err)
	if !bytes.Equal(c.Data, want) || c.Mime != "video/mp4" {
		t.Fatalf("read back %d bytes, %s", len(c.Data), c.Mime)
	}
}

func TestPutFileLeavesNothing(t *testing.T) {
	_, cs := putRig(t)
	up := filepath.Join(cs, "uploads")
	v := rcMP4(5000, "isom", "mp41")
	if a := put(t, cs, putName, int64(len(v))+1, v); len(a) != 1 || a[0] != "" || putNames(t, up) != "" {
		t.Fatalf("the host went away: answers %q, uploads holds %q", a, putNames(t, up))
	}
	for _, c := range []struct {
		name string
		size int64
	}{{"../log", 5}, {"img-1.png", 5}, {".put-" + putName, 5}, {putName, -1}, {putName, sentVideoMaxSize + 1}} {
		if a := put(t, cs, c.name, c.size, v); len(a) != 1 || a[0] == "" {
			t.Fatalf("%s, %d bytes: %q", c.name, c.size, a)
		}
	}
	putFileDiskFree = 1 << 62
	if a := put(t, cs, putName, int64(len(v)), v); len(a) != 1 || !strings.Contains(a[0], "too full") || putNames(t, up) != "" {
		t.Fatalf("full disk: %q, uploads holds %q", a, putNames(t, up))
	}
	putFileDiskFree = 0
	// A link in place of the directory is replaced, never followed.
	out := t.TempDir()
	rcMust(t, os.Remove(up))
	rcMust(t, os.Symlink(out, up))
	if a := put(t, cs, putName, int64(len(v)), v); len(a) != 2 || a[1] != "" || putNames(t, out) != "" || putNames(t, up) != putName {
		t.Fatalf("link: %q, outside %q, uploads %q", a, putNames(t, out), putNames(t, up))
	}
}

// Pictures of another turn may push out old files, not the one arriving.
func TestPutFileNotPruned(t *testing.T) {
	_, cs := putRig(t)
	up := filepath.Join(cs, "uploads")
	f, err := openPutFile(up, putName, 100)
	rcMust(t, err)
	defer f.drop()
	_, err = f.Write(make([]byte, 100))
	rcMust(t, err)
	rfWrite(t, cs, "uploads/img-1.png", make([]byte, 100))
	pruneUploads(up, 50)
	rcMust(t, f.keep())
	if n := putNames(t, up); n != putName {
		t.Fatalf("uploads holds %q", n)
	}
}
