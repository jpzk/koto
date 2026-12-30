package main

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"koto-protocol/pb"
)

// A picture a client sent can be read back under the name saveImage gave it.
// Nothing else hidden can, and what comes back has to be an image.
func TestReadFileServesSentPictures(t *testing.T) {
	img := rfTestPNG(t, 2, 2)
	data, mime := img, "image/png"
	calls := rfSeams(t, true, func(string, *pb.AgentRequest, time.Duration) (*pb.AgentResponse, error) {
		return &pb.AgentResponse{Ok: true, File: &pb.GuestFile{Mime: mime, Data: data}}, nil
	})
	prevRoot := ROOT
	ROOT = t.TempDir()
	t.Cleanup(func() { ROOT = prevRoot })
	const g = "rfupload"
	for _, m := range []string{"image/png", "image/jpeg", "image/webp", "image/gif"} {
		p, err := saveImage(g, img, m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readFileRPC(&pb.ReadFileReq{Group: g, Path: p}); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	n := *calls
	for _, p := range []string{
		".cs/uploads", ".cs/uploads/notes.txt", ".cs/uploads/img-1-ab.bin", ".cs/uploads/img-1-ab.png.md",
		".cs/uploads/x/img-1-ab.png", ".cs/img-1-ab.png", "a/.cs/uploads/img-1-ab.png", ".cs/uploads/img-1-ab.png\n",
		".cs/uploads/../ctl", ".secrets/img-1-ab.png",
	} {
		if _, err := readFileRPC(&pb.ReadFileReq{Group: g, Path: p}); rfCode(err) != codes.InvalidArgument {
			t.Errorf("%q: %v, want it refused", p, err)
		}
	}
	if *calls != n {
		t.Errorf("the guest was asked for a refused path")
	}
	data, mime = []byte("not a picture\n"), "text/plain"
	if _, err := readFileRPC(&pb.ReadFileReq{Group: g, Path: ".cs/uploads/img-1-ab.png"}); rfCode(err) != codes.FailedPrecondition {
		t.Errorf("text under a picture's name: %v, want it refused", err)
	}
}
