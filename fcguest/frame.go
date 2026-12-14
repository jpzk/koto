package main

// frame.go — length-prefixed protobuf framing for the daemon↔guest vsock
// channels (protocol/guest.proto): one uint32 big-endian length, then one
// serialized message, with the maximum enforced on the length BEFORE the
// payload is allocated. Same code as daemon/fcframe.go — this module cannot
// import the daemon's, and protocol/ carries generated code only.

import (
	"encoding/binary"
	"fmt"
	"io"

	"google.golang.org/protobuf/proto"
)

const (
	frameMaxHost = 64 << 20 // host→guest request / shell input frame
)

func writeFrame(w io.Writer, m proto.Message) error {
	b, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(b)))
	_, err = w.Write(append(hdr[:], b...))
	return err
}

func readFrame(r io.Reader, max uint32, m proto.Message) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > max {
		return fmt.Errorf("frame of %d bytes exceeds the %d-byte channel maximum", n, max)
	}
	b, err := readFrameBody(r, n)
	if err != nil {
		return err
	}
	return proto.Unmarshal(b, m)
}

// frameReadChunk is the most a frame read allocates before the peer has sent
// bytes to fill it. The declared length is only a claim: a peer that declares
// the channel maximum and then stalls must not pin that much memory up front
// (audit vuln-guest VG-3). The buffer grows, at most doubling, as the body arrives,
// so what a reader holds is bounded by what the peer actually sent.
const frameReadChunk = 64 << 10

func readFrameBody(r io.Reader, n uint32) ([]byte, error) {
	b := make([]byte, 0, min(n, frameReadChunk))
	for uint32(len(b)) < n {
		if len(b) == cap(b) {
			nb := make([]byte, len(b), min(uint64(cap(b))*2, uint64(n)))
			copy(nb, b)
			b = nb
		}
		k, err := io.ReadFull(r, b[len(b):cap(b)])
		b = b[:len(b)+k]
		if err != nil {
			// io.ReadFull on the whole body reports io.EOF only when no
			// body byte arrived; keep that contract for the callers.
			if err == io.EOF && len(b) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
	return b, nil
}
