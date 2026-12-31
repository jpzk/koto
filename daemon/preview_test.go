package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"koto-protocol/pb"

	"google.golang.org/grpc/codes"
)

// The wish for a preview reaches the guest, and what comes back is one more
// untrusted image: any size and type of picture, by the same limits.
func TestReadFilePreview(t *testing.T) {
	var asked bool
	answer := &pb.GuestFile{Mime: "image/png", Data: rfTestPNG(t, 2, 2)}
	rfSeams(t, true, func(_ string, r *pb.AgentRequest, _ time.Duration) (*pb.AgentResponse, error) {
		asked = r.GetReadFile().GetPreview()
		return &pb.AgentResponse{Ok: true, File: answer}, nil
	})
	for _, want := range []bool{true, false} {
		// The name says jpeg and the answer is a png, as a preview may be; a
		// guest that knows no previews sends the file, which looks the same.
		r, err := readFileRPC(&pb.ReadFileReq{Group: "g", Path: "a.jpg", Preview: want})
		if err != nil || asked != want || r.GetMime() != "image/png" {
			t.Errorf("preview %v: guest asked %v, %v", want, asked, err)
		}
	}
	for what, f := range map[string]*pb.GuestFile{
		"too many pixels": {Mime: "image/png", Data: rfTestPNG(t, 20000, 20)},
		"another type":    {Mime: "image/jpeg", Data: rfTestPNG(t, 2, 2)},
		"too large":       {Mime: "image/png", Data: append(rfTestPNG(t, 2, 2), make([]byte, readFileMaxSize)...)},
		"no picture":      {Mime: "image/png", Data: []byte("\x7fELF\x00\x00")},
	} {
		answer = f
		if _, err := readFileRPC(&pb.ReadFileReq{Group: "g", Path: "a.jpg", Preview: true}); rfCode(err) != codes.FailedPrecondition && rfCode(err) != codes.Internal {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// The host reads image headers and decodes no image: not in the daemon, not in
// koto web.
func TestHostDecodesNoImage(t *testing.T) {
	bad := regexp.MustCompile(`\b(image|png|jpeg|gif|webp)\.(Decode|DecodeAll)\(|mygo/picture"|fcagent/picture"`)
	for _, dir := range []string{".", "../clients/mygo/bridge"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		if len(files) < 5 {
			t.Fatalf("%s: %d files", dir, len(files))
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if m := bad.Find(b); m != nil {
				t.Errorf("%s has %q", f, m)
			}
		}
	}
}
