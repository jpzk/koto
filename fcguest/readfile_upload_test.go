package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The guest serves a picture a client sent, and nothing else of .cs: no other
// name, no text under a picture's name, no link.
func TestReadFileServesSentPictures(t *testing.T) {
	root := t.TempDir()
	rfWrite(t, root, ".cs/uploads/img-17-0a1b.png", rfPNG(t, 3, 3))
	rfWrite(t, root, ".cs/uploads/img-18-0a1b.png", []byte("text\n"))
	rfWrite(t, root, ".cs/uploads/vid-20-0123456789abcdef.mp4", []byte("text\n"))
	rfWrite(t, root, ".cs/uploads/other.png", rfPNG(t, 3, 3))
	rfWrite(t, root, ".cs/ctl.out", []byte("{}\n"))
	if err := os.Symlink("other.png", filepath.Join(root, ".cs/uploads/img-19-0a1b.png")); err != nil {
		t.Fatal(err)
	}
	if f, err := readWorkspaceFile(root, ".cs/uploads/img-17-0a1b.png"); err != nil || f.Mime != "image/png" {
		t.Fatalf("a sent picture: %v", err)
	}
	for _, p := range []string{".cs/uploads/img-18-0a1b.png", ".cs/uploads/vid-20-0123456789abcdef.mp4", ".cs/uploads/img-19-0a1b.png", ".cs/uploads/other.png", ".cs/ctl.out"} {
		if _, err := readWorkspaceFile(root, p); err == nil {
			t.Errorf("%s served", p)
		}
	}
}
