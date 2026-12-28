package main

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func rfPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// rfPNGDims rewrites the IHDR width/height (and its CRC) of a valid PNG, so
// the header claims a size the pixel data never had: a decompression bomb
// as far as a header-trusting client is concerned.
func rfPNGDims(t *testing.T, w, h uint32) []byte {
	b := rfPNG(t, 2, 2)
	// 8 magic, 4 len, 4 "IHDR", 13 data, 4 crc
	binary.BigEndian.PutUint32(b[16:20], w)
	binary.BigEndian.PutUint32(b[20:24], h)
	binary.BigEndian.PutUint32(b[29:33], crc32.ChecksumIEEE(b[12:29]))
	return b
}

func rfGIFDims(t *testing.T, w, h uint16) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	var b bytes.Buffer
	if err := gif.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	out := b.Bytes()
	binary.LittleEndian.PutUint16(out[6:8], w)
	binary.LittleEndian.PutUint16(out[8:10], h)
	return out
}

func rfJPEGDims(t *testing.T, w, h uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	out := b.Bytes()
	i := bytes.Index(out, []byte{0xff, 0xc0}) // SOF0: ff c0 len(2) prec(1) h(2) w(2)
	if i < 0 {
		t.Fatal("no SOF0")
	}
	binary.BigEndian.PutUint16(out[i+5:i+7], h)
	binary.BigEndian.PutUint16(out[i+7:i+9], w)
	return out
}

// rfWebPX is a RIFF/WEBP with a VP8X first chunk declaring w x h.
func rfWebPX(w, h int) []byte {
	b := []byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00")
	p := make([]byte, 10)
	p[4], p[5], p[6] = byte(w-1), byte((w-1)>>8), byte((w-1)>>16)
	p[7], p[8], p[9] = byte(h-1), byte((h-1)>>8), byte((h-1)>>16)
	return append(b, p...)
}

func rfWrite(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadFileServesAllowedTypes(t *testing.T) {
	root := t.TempDir()
	pngb := rfPNG(t, 3, 3)
	cases := []struct {
		rel, mime string
		data      []byte
	}{
		{"out/a.png", "image/png", pngb},
		{"b.jpg", "image/jpeg", rfJPEGDims(t, 2, 2)},
		{"c.gif", "image/gif", rfGIFDims(t, 2, 2)},
		{"d.webp", "image/webp", rfWebPX(64, 32)},
		{"notes/e.txt", "text/plain", []byte("hello\tworld\n")},
		{"f.md", "text/markdown", []byte("# title\n\nbody\n")},
		{"g.png.txt", "image/png", pngb}, // content decides, not the name
		{"empty.txt", "text/plain", nil},
	}
	for _, c := range cases {
		rfWrite(t, root, c.rel, c.data)
		for _, p := range []string{c.rel, "./" + c.rel, "/workspace/" + c.rel} {
			f, err := readWorkspaceFile(root, p)
			if err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			if f.Mime != c.mime || !bytes.Equal(f.Data, c.data) || f.Mtime == 0 {
				t.Fatalf("%s: mime %q len %d mtime %d", p, f.Mime, len(f.Data), f.Mtime)
			}
		}
	}
}

func TestReadFileDotDotEscapeRefused(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "ws")
	rfWrite(t, parent, "secret.txt", []byte("outside\n"))
	rfWrite(t, root, "in.txt", []byte("inside\n"))
	for _, p := range []string{
		"../secret.txt", "a/../../secret.txt", "in.txt/..", "..",
		"/workspace/../secret.txt", "/workspace/../../etc/passwd",
		"/etc/passwd", "/workspacex/in.txt", "/workspace", "/workspace/", "/", ".", "",
		"x/../in.txt", // even a harmless .. is refused outright
		".ssh/id_ed25519", "a/.git/config", ".secrets/token", "in.txt\x00",
	} {
		if f, err := readWorkspaceFile(root, p); err == nil {
			t.Fatalf("%q served (%d bytes)", p, len(f.Data))
		}
	}
}

func TestReadFileSymlinkOutRefused(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "ws")
	outside := filepath.Join(parent, "out")
	rfWrite(t, outside, "secret.txt", []byte("outside\n"))
	rfWrite(t, root, "real/in.txt", []byte("inside\n"))
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "leaf.txt"))) // final component
	must(os.Symlink(outside, filepath.Join(root, "dir")))                                   // middle component
	must(os.Symlink("real/in.txt", filepath.Join(root, "inner.txt")))                       // relative, stays inside
	must(os.Symlink("../out/secret.txt", filepath.Join(root, "real", "up.txt")))            // relative, climbs out
	must(os.Symlink("/proc/self/root/etc/hostname", filepath.Join(root, "magic.txt")))      // magic link
	for _, p := range []string{"leaf.txt", "dir/secret.txt", "inner.txt", "real/up.txt", "magic.txt"} {
		if f, err := readWorkspaceFile(root, p); err == nil {
			t.Fatalf("%s served through a symlink (%q)", p, f.Data)
		}
	}
	// The root itself being a symlink is refused too (openDirNoFollow).
	link := filepath.Join(parent, "wslink")
	must(os.Symlink(root, link))
	if _, err := readWorkspaceFile(link, "real/in.txt"); err == nil {
		t.Fatal("symlinked workspace root followed")
	}
	if _, err := readWorkspaceFile(root, "real/in.txt"); err != nil {
		t.Fatalf("plain file refused: %v", err)
	}
}

func TestReadFileNonRegularRefused(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(root, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, p := range []string{"adir", "fifo", "sock"} {
		done := make(chan error, 1)
		go func() { _, err := readWorkspaceFile(root, p); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s served", p)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: read hung", p)
		}
	}
}

func TestReadFileTooLargeRefused(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "big.txt")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	// Sparse: the size check must fire on fstat, before any read.
	if err := f.Truncate(readFileMaxSize + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := readWorkspaceFile(root, "big.txt"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized file: %v", err)
	}
	// Exactly the cap is fine.
	rfWrite(t, root, "cap.txt", bytes.Repeat([]byte("a"), readFileMaxSize))
	if _, err := readWorkspaceFile(root, "cap.txt"); err != nil {
		t.Fatalf("file at the cap refused: %v", err)
	}
	// The content rule alone also refuses oversized data (host re-check).
	if _, err := readFileSniff("x.txt", make([]byte, readFileMaxSize+1)); err == nil {
		t.Fatal("sniff accepted oversized data")
	}
}

func TestReadFileDisallowedMimeRefused(t *testing.T) {
	root := t.TempDir()
	for name, data := range map[string][]byte{
		"elf.png":   []byte("\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
		"nul.txt":   []byte("text\x00more"),
		"esc.txt":   []byte("hi \x1b[2J clear"),
		"bad.md":    []byte{0xff, 0xfe, 'a'},
		"zip.txt":   []byte("PK\x03\x04\x14\x00"),
		"pdf.md":    []byte("%PDF-1.7\n\x00\x01"),
		"trunc.png": []byte("\x89PNG\r\n\x1a\n"), // magic but no IHDR
		"riff.webp": []byte("RIFF\x00\x00\x00\x00WEBPVP8Z\x00\x00\x00\x00"),
	} {
		rfWrite(t, root, name, data)
		if f, err := readWorkspaceFile(root, name); err == nil {
			t.Fatalf("%s served as %s", name, f.Mime)
		}
	}
}

func TestReadFileImageDimensionsRefused(t *testing.T) {
	root := t.TempDir()
	for name, data := range map[string][]byte{
		"wide.png":  rfPNGDims(t, readFileMaxDim+1, 1),
		"tall.png":  rfPNGDims(t, 1, readFileMaxDim+1),
		"bomb.png":  rfPNGDims(t, 1<<20, 1<<20),
		"wide.gif":  rfGIFDims(t, readFileMaxDim+1, 2),
		"tall.jpg":  rfJPEGDims(t, 2, readFileMaxDim+1),
		"big.webp":  rfWebPX(readFileMaxDim+1, 10),
		"zero.webp": rfWebPX(0, 10),
	} {
		rfWrite(t, root, name, data)
		if f, err := readWorkspaceFile(root, name); err == nil {
			t.Fatalf("%s served as %s", name, f.Mime)
		}
	}
	// The limit itself is inclusive.
	rfWrite(t, root, "max.png", rfPNGDims(t, readFileMaxDim, readFileMaxDim))
	if w, h, err := readFileImageDims("image/png", rfPNGDims(t, readFileMaxDim, readFileMaxDim)); err != nil || w != readFileMaxDim || h != readFileMaxDim {
		t.Fatalf("dims %dx%d %v", w, h, err)
	}
	if _, err := readWorkspaceFile(root, "max.png"); err != nil {
		t.Fatalf("16384x16384 header refused: %v", err)
	}
}

func TestReadFileNeverCreates(t *testing.T) {
	root := t.TempDir()
	if _, err := readWorkspaceFile(root, "sub/new.txt"); err == nil {
		t.Fatal("missing file served")
	}
	if _, err := readWorkspaceFile(root, "new.txt"); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("missing file: %v", err)
	}
	ents, err := os.ReadDir(root)
	if err != nil || len(ents) != 0 {
		t.Fatalf("workspace changed: %v %v", ents, err)
	}
}
