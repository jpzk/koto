package main

// Regression (audit vuln-guest VG-3): a turn stream's first frame must be read
// with a TurnOpen-sized maximum, so a guest connection with no outstanding turn
// cannot make the daemon allocate and hold a guest-max (16 MiB) buffer before
// its slot is checked; and frame bodies are read incrementally, so a peer that
// declares a large length and stalls holds only what it actually sent.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestTurnSinkRefusesGuestMaxOpenFrame(t *testing.T) {
	fcHarness(t)
	const conns = 16
	const n = fcFrameMaxGuest
	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	var guests []net.Conn
	var dones []chan struct{}
	var writers sync.WaitGroup
	for i := 0; i < conns; i++ {
		a, b := net.Pipe()
		guests = append(guests, a)
		done := make(chan struct{})
		dones = append(dones, done)
		go func() { fcTurnSink("tg", b); close(done) }() // no fcExpectTurn
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], n)
		if _, err := a.Write(hdr[:]); err != nil {
			t.Fatal(err)
		}
		// Stream all but the last body byte, as the attack does. Once the
		// daemon refuses the header the pipe closes and the write fails: ok.
		writers.Add(1)
		go func(a net.Conn) {
			defer writers.Done()
			chunk := make([]byte, 1<<20)
			for left := n - 1; left > 0; {
				w := min(len(chunk), left)
				if _, err := a.Write(chunk[:w]); err != nil {
					return
				}
				left -= w
			}
		}(a)
	}
	wdone := make(chan struct{})
	go func() { writers.Wait(); close(wdone) }()
	select {
	case <-wdone:
	case <-time.After(10 * time.Second):
	}
	time.Sleep(200 * time.Millisecond)
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	held := int64(after.HeapInuse) - int64(before.HeapInuse)
	t.Logf("conns=%d declared=%d MiB each, no outstanding turn; HeapInuse grew by %d MiB", conns, n>>20, held>>20)
	defer func() {
		for _, g := range guests {
			g.Close()
		}
	}()
	if held > int64(conns)<<20 {
		t.Fatalf("daemon holds %d MiB for %d unauthorised turn streams; want < %d MiB", held>>20, conns, conns)
	}
	for i, d := range dones {
		select {
		case <-d:
		case <-time.After(2 * time.Second):
			t.Fatalf("conn %d: turn sink still reading a guest-max first frame instead of refusing it", i)
		}
	}
}

func TestFrameReadAllocatesOnlyWhatArrives(t *testing.T) {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], fcFrameMaxGuest)
	in := append(hdr[:], make([]byte, 1024)...)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	err := fcReadFrame(bytes.NewReader(in), fcFrameMaxGuest, &wrapperspb.BytesValue{})
	runtime.ReadMemStats(&after)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated body: err=%v, want io.ErrUnexpectedEOF", err)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	t.Logf("declared %d MiB, sent 1 KiB: allocated %d KiB", fcFrameMaxGuest>>20, alloc>>10)
	if alloc > 1<<20 {
		t.Fatalf("reader allocated %d KiB for a 1 KiB body; the declared length was trusted up front", alloc>>10)
	}
	// Header, then nothing: same io.EOF the whole-body io.ReadFull gave.
	if err := fcReadFrame(bytes.NewReader(hdr[:]), fcFrameMaxGuest, &wrapperspb.BytesValue{}); err != io.EOF {
		t.Fatalf("header-only: err=%v, want io.EOF", err)
	}
}

func TestFrameRoundTripAcrossChunkSizes(t *testing.T) {
	for _, size := range []int{0, 1, 4093, 64<<10 - 8, 64 << 10, 64<<10 + 1, 3<<20 + 7} {
		p := bytes.Repeat([]byte{0xa5}, size)
		var buf bytes.Buffer
		if err := fcWriteFrame(&buf, wrapperspb.Bytes(p)); err != nil {
			t.Fatal(err)
		}
		got := &wrapperspb.BytesValue{}
		if err := fcReadFrame(iotest1(&buf), fcFrameMaxGuest, got); err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if !bytes.Equal(got.Value, p) {
			t.Fatalf("size %d: payload mismatch (got %d bytes)", size, len(got.Value))
		}
	}
}

// iotest1 returns short reads, exercising the incremental path.
func iotest1(r io.Reader) io.Reader { return &shortReader{r} }

type shortReader struct{ r io.Reader }

func (s *shortReader) Read(p []byte) (int, error) {
	if len(p) > 1000 {
		p = p[:1000]
	}
	return s.r.Read(p)
}
