package main

// readchunk_check.go: the content rules of the ReadFileChunk RPC. The same
// code, byte for byte, lives in daemon/readchunk_check.go and
// fcguest/readchunk_check.go (TestReadChunkCheckInSync in the daemon
// compares them), for the reason readfile_check.go gives: the guest enforces
// the rules before it replies, and the host enforces them again on what
// comes back. The path rules are readFileCleanPath, unchanged.
//
// The type is decided by the first bytes of the file, never by its name, and
// must be video/mp4 or video/webm.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
)

const (
	readVideoMaxSize  = 512 << 20 // bytes, the whole file
	sentVideoMaxSize  = 100 << 20 // bytes, a video a client sends
	readChunkMaxBytes = 2 << 20   // bytes per answer; fits gRPC's default 4 MiB receive limit
	readChunkHeadSize = 512       // leading bytes the type is decided on
	readChunkIDLen    = 32        // hex digits of an identity
)

var errReadChunkType = errors.New("file type not allowed (mp4, webm video only)")

// readChunkSpan is how many bytes an answer to (offset, length) holds for a
// file of total bytes: never more than readChunkMaxBytes, 0 past the end.
func readChunkSpan(offset, length, total int64) int64 {
	if offset < 0 || length <= 0 || offset >= total {
		return 0
	}
	return min(length, readChunkMaxBytes, total-offset)
}

// readChunkIDValid: exactly readChunkIDLen lower case hex digits. It ends up
// in an HTTP header, so nothing else may pass.
func readChunkIDValid(id string) bool {
	if len(id) != readChunkIDLen {
		return false
	}
	for _, c := range []byte(id) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// readChunkSniff decides the mime type from the first bytes of the file.
func readChunkSniff(head []byte) (string, error) {
	head = head[:min(len(head), readChunkHeadSize)]
	switch {
	case readChunkIsMP4(head):
		return "video/mp4", nil
	case readChunkIsWebM(head):
		return "video/webm", nil
	}
	return "", errReadChunkType
}

// readChunkIsMP4 wants a leading ftyp box: size, "ftyp", major brand, minor
// version, compatible brands. The same box starts HEIC/AVIF images, M4A
// audio and QuickTime files, so those major brands are refused by name and
// the rest must name an MP4 video brand.
func readChunkIsMP4(b []byte) bool {
	if len(b) < 16 || string(b[4:8]) != "ftyp" {
		return false
	}
	size := binary.BigEndian.Uint32(b)
	if size < 16 || size%4 != 0 {
		return false
	}
	b = b[:min(uint64(len(b)), uint64(size))]
	major := string(b[8:12])
	switch major {
	case "qt  ", "M4A ", "M4B ", "M4P ", "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1", "avif", "avis", "crx ":
		return false
	}
	if readChunkMP4Brand(major) {
		return true
	}
	for i := 16; i+4 <= len(b); i += 4 {
		if readChunkMP4Brand(string(b[i : i+4])) {
			return true
		}
	}
	return false
}

func readChunkMP4Brand(s string) bool {
	switch s {
	case "avc1", "M4V ", "dash":
		return true
	}
	return strings.HasPrefix(s, "mp4") || strings.HasPrefix(s, "iso")
}

// readChunkIsWebM wants an EBML header whose DocType element is "webm"
// (Matroska has the same magic and the DocType "matroska").
func readChunkIsWebM(b []byte) bool {
	magic := []byte{0x1a, 0x45, 0xdf, 0xa3}
	if !bytes.HasPrefix(b, magic) {
		return false
	}
	b = b[len(magic):]
	size, n := readChunkVint(b, true)
	if n == 0 {
		return false
	}
	b = b[n:]
	b = b[:min(uint64(len(b)), size)]
	for len(b) > 0 {
		id, n := readChunkVint(b, false)
		if n == 0 {
			return false
		}
		b = b[n:]
		size, n := readChunkVint(b, true)
		if n == 0 || size > uint64(len(b)-n) {
			return false
		}
		if id == 0x4282 { // DocType, may be padded with NUL
			return string(bytes.TrimRight(b[n:n+int(size)], "\x00")) == "webm"
		}
		b = b[n+int(size):]
	}
	return false
}

// readChunkVint reads one EBML variable-length integer and its width, 0 when
// there is none. mask drops the length marker (sizes do, element ids keep it).
func readChunkVint(b []byte, mask bool) (uint64, int) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0
	}
	n := 1
	for m := byte(0x80); b[0]&m == 0; m >>= 1 {
		n++
	}
	if len(b) < n {
		return 0, 0
	}
	v := uint64(b[0])
	if mask {
		v &= 0xff >> n
	}
	for _, c := range b[1:n] {
		v = v<<8 | uint64(c)
	}
	return v, n
}
