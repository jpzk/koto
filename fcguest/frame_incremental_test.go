package main

// Parity with daemon/fcframe.go (audit vuln-guest VG-3): a frame body is read
// as it arrives, so a declared length is never allocated up front.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"runtime"
	"testing"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestReadFrameAllocatesOnlyWhatArrives(t *testing.T) {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], frameMaxHost)
	in := append(hdr[:], make([]byte, 1024)...)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	err := readFrame(bytes.NewReader(in), frameMaxHost, &wrapperspb.BytesValue{})
	runtime.ReadMemStats(&after)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated body: err=%v, want io.ErrUnexpectedEOF", err)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 1<<20 {
		t.Fatalf("reader allocated %d KiB for a 1 KiB body", alloc>>10)
	}
	if err := readFrame(bytes.NewReader(hdr[:]), frameMaxHost, &wrapperspb.BytesValue{}); err != io.EOF {
		t.Fatalf("header-only: err=%v, want io.EOF", err)
	}
	for _, size := range []int{0, 1, 64 << 10, 64<<10 + 1, 3<<20 + 7} {
		p := bytes.Repeat([]byte{0x5a}, size)
		var buf bytes.Buffer
		if err := writeFrame(&buf, wrapperspb.Bytes(p)); err != nil {
			t.Fatal(err)
		}
		got := &wrapperspb.BytesValue{}
		if err := readFrame(&buf, frameMaxHost, got); err != nil || !bytes.Equal(got.Value, p) {
			t.Fatalf("size %d: err=%v len=%d", size, err, len(got.Value))
		}
	}
}
