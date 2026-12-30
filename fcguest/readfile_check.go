package main

// readfile_check.go: the content rules of the ReadFile RPC. The same code,
// byte for byte, lives in daemon/readfile_check.go and
// fcguest/readfile_check.go (TestReadFileCheckInSync in the daemon compares
// them): the guest agent enforces the rules before it replies, and the host
// enforces them again on whatever bytes come back, because a guest is
// untrusted and may have been rewritten by its own worker.
//
// Rules: the path is relative to /workspace or absolute inside it, holds no
// ".." component and no hidden (dot) component (two exceptions: a picture or a
// video a client sent, readFileUpload and sentVideoName), and is cleaned; the file is
// at most readFileMaxSize bytes; its type is decided by its content, never
// by its name, and must be one of image/png, image/jpeg, image/gif,
// image/webp or UTF-8 text (text/plain, or text/markdown when the name ends
// in .md / .markdown); an image's header must decode and declare at most
// readFileMaxDim pixels per side, so a client never inflates a
// decompression bomb.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	readFileRoot    = "/workspace"
	readFileMaxSize = 10 << 20 // bytes
	readFileMaxDim  = 16384    // pixels per side
	readFileMaxPath = 4096
)

// The other exception to "no hidden component": a video a client sent, under
// the name the daemon gave it. Without it the chat could never play one back.
const sentVideoDir = ".cs/uploads"

// sentVideoName: vid-<digits>-<16 hex digits>.mp4 or .webm.
func sentVideoName(name string) bool {
	name, ok := strings.CutPrefix(name, "vid-")
	base, mp4 := strings.CutSuffix(name, ".mp4")
	if !mp4 {
		var webm bool
		if base, webm = strings.CutSuffix(name, ".webm"); !webm {
			return false
		}
	}
	num, id, cut := strings.Cut(base, "-")
	return ok && cut && num != "" && len(num) <= 20 && len(id) == 16 &&
		strings.Trim(num, "0123456789") == "" && strings.Trim(id, "0123456789abcdef") == ""
}

// isSentVideo: rel is where a video a client sent is, and no text is served
// from there (readFileSniff).
func isSentVideo(rel string) bool {
	name, ok := strings.CutPrefix(rel, sentVideoDir+"/")
	return ok && sentVideoName(name)
}

// readFileUpload is a hidden place that is served: a picture a client
// sent, under the exact name the daemon gave it (daemon/attachments.go
// saveImage). Nothing else in .cs matches, and its content has to be an image.
var readFileUpload = regexp.MustCompile(`^\.cs/uploads/img-[0-9]{1,20}-[0-9a-f]{1,32}\.(png|jpg|gif|webp)$`)

// readFileCleanPath turns a client path into a cleaned path relative to
// readFileRoot, or refuses it.
func readFileCleanPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	if len(p) > readFileMaxPath || strings.IndexByte(p, 0) >= 0 || !utf8.ValidString(p) {
		return "", errors.New("invalid path")
	}
	for _, c := range strings.Split(p, "/") {
		if c == ".." {
			return "", errors.New("path may not contain ..")
		}
	}
	rel := p
	if strings.HasPrefix(p, "/") {
		c := path.Clean(p)
		if c == readFileRoot {
			return "", errors.New("path is a directory")
		}
		if !strings.HasPrefix(c, readFileRoot+"/") {
			return "", errors.New("path is outside /workspace")
		}
		rel = strings.TrimPrefix(c, readFileRoot+"/")
	}
	rel = path.Clean(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") {
		return "", errors.New("path is outside /workspace")
	}
	if isSentVideo(rel) {
		return rel, nil
	}
	if readFileUpload.MatchString(rel) {
		return rel, nil
	}
	for _, c := range strings.Split(rel, "/") {
		if strings.HasPrefix(c, ".") {
			return "", errors.New("hidden path components are not served")
		}
	}
	return rel, nil
}

var (
	readFilePNGMagic = []byte("\x89PNG\r\n\x1a\n")
	readFileJPGMagic = []byte{0xff, 0xd8, 0xff}
)

// readFileSniff decides the mime type of data (name only refines text into
// markdown) and applies the image dimension cap. Anything else is refused.
func readFileSniff(name string, data []byte) (string, error) {
	if len(data) > readFileMaxSize {
		return "", fmt.Errorf("file is larger than %d bytes", readFileMaxSize)
	}
	var mime string
	switch {
	case bytes.HasPrefix(data, readFilePNGMagic):
		mime = "image/png"
	case bytes.HasPrefix(data, readFileJPGMagic):
		mime = "image/jpeg"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		mime = "image/gif"
	case len(data) >= 16 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" && string(data[12:15]) == "VP8":
		mime = "image/webp"
	default:
		if !readFileIsText(data) || readFileUpload.MatchString(name) || isSentVideo(name) {
			return "", errors.New("file type not allowed (png, jpeg, gif, webp, utf-8 text only)")
		}
		low := strings.ToLower(name)
		if strings.HasSuffix(low, ".md") || strings.HasSuffix(low, ".markdown") {
			return "text/markdown", nil
		}
		return "text/plain", nil
	}
	w, h, err := readFileImageDims(mime, data)
	if err != nil {
		return "", fmt.Errorf("%s header: %v", mime, err)
	}
	if w <= 0 || h <= 0 {
		return "", fmt.Errorf("%s has empty dimensions", mime)
	}
	if w > readFileMaxDim || h > readFileMaxDim {
		return "", fmt.Errorf("image is %dx%d, larger than %dx%d", w, h, readFileMaxDim, readFileMaxDim)
	}
	return mime, nil
}

// readFileIsText: valid UTF-8 without control characters other than tab,
// newline, carriage return and form feed. ESC is refused, so the text can
// not carry terminal escape sequences to a client.
func readFileIsText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, b := range data {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' {
			return false
		}
		if b == 0x7f {
			return false
		}
	}
	return true
}

// readFileImageDims reads the declared size from the header only
// (DecodeConfig, or the WebP chunk header); pixel data is never decoded.
func readFileImageDims(mime string, data []byte) (int, int, error) {
	var cfg image.Config
	var err error
	switch mime {
	case "image/png":
		cfg, err = png.DecodeConfig(bytes.NewReader(data))
	case "image/jpeg":
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
	case "image/gif":
		cfg, err = gif.DecodeConfig(bytes.NewReader(data))
	case "image/webp":
		return readFileWebPDims(data)
	default:
		return 0, 0, errors.New("not an image")
	}
	if err != nil {
		return 0, 0, err
	}
	return cfg.Width, cfg.Height, nil
}

// readFileWebPDims parses the first chunk of a RIFF/WEBP file: VP8X carries
// the canvas size (24-bit, minus one), VP8L a 14-bit size (minus one) after
// its 0x2f signature, VP8 a 14-bit size after the 9d 01 2a start code.
func readFileWebPDims(data []byte) (int, int, error) {
	if len(data) < 20 {
		return 0, 0, errors.New("truncated")
	}
	fourcc := string(data[12:16])
	p := data[20:]
	u24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
	switch fourcc {
	case "VP8X":
		if len(p) < 10 {
			return 0, 0, errors.New("truncated VP8X")
		}
		return u24(p[4:7]) + 1, u24(p[7:10]) + 1, nil
	case "VP8L":
		if len(p) < 5 || p[0] != 0x2f {
			return 0, 0, errors.New("bad VP8L header")
		}
		bits := binary.LittleEndian.Uint32(p[1:5])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, nil
	case "VP8 ":
		if len(p) < 10 || p[3] != 0x9d || p[4] != 0x01 || p[5] != 0x2a {
			return 0, 0, errors.New("bad VP8 header")
		}
		return int(binary.LittleEndian.Uint16(p[6:8]) & 0x3fff), int(binary.LittleEndian.Uint16(p[8:10]) & 0x3fff), nil
	}
	return 0, 0, errors.New("unknown WebP chunk")
}
