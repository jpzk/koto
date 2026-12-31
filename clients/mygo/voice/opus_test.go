package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"testing"

	"koto/clients/mygo/backend"
)

// Only what the host reads leaves: mono, 20 ms, and as many packets as the
// piece needs. (voice/decode.h refuses the same, and has its own tests.)
func TestOpus(t *testing.T) {
	pkt := []byte{3, 0, 9 << 3, 1, 2} // behind its length
	with := func(b ...byte) []byte { return slices.Concat(pkt, b, pkt) }
	const three = 3*opusFrame - opusSkip // samples that need three packets
	if s, err := Opus(bytes.Repeat(pkt, 3), three); err != nil || s.Type != backend.VoiceOpus || !bytes.Equal(s.Data, bytes.Repeat(pkt, 3)) {
		t.Errorf("%+v, %v", s, err)
	}
	if s, err := Opus(bytes.Repeat(pkt, 1501), maxPiece); err != nil || len(s.Data) != 1501*5 {
		t.Errorf("30 s: %d bytes, %v", len(s.Data), err)
	}
	for name, bad := range map[string][]byte{
		"nothing":             nil,
		"a packet is missing": bytes.Repeat(pkt, 2),
		"more than 30 s":      bytes.Repeat(pkt, 1502),
		"empty packet":        with(0, 0),
		"too long a packet":   with(append([]byte{0xfc, 4, 9 << 3}, make([]byte, maxPacket)...)...),
		"cut in a packet":     bytes.Repeat(pkt, 4)[:18],
		"cut in a length":     bytes.Repeat(pkt, 4)[:16],
		"stereo":              with(1, 0, 9<<3|4),
		"two frames":          with(1, 0, 9<<3|1),
		"60 ms":               with(1, 0, 11<<3),
		"CELT, 10 ms":         with(1, 0, 30<<3),
	} {
		if s, err := Opus(bad, three); !errors.Is(err, ErrCode) || s.Data != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	good := 0
	for toc := range 256 {
		if frame20(byte(toc)) {
			good++
		}
	}
	if good != 9 { // 3 SILK, 2 hybrid, 4 CELT
		t.Errorf("%d first bytes are 20 ms mono", good)
	}
}

type coderFunc func(ctx context.Context, pcm []byte) (backend.VoiceSound, error)

func (f coderFunc) Code(ctx context.Context, pcm []byte) (backend.VoiceSound, error) {
	return f(ctx, pcm)
}

func TestSender(t *testing.T) {
	one, two := []byte{1, 0}, []byte{2, 0}
	coded := 0
	opus := coderFunc(func(_ context.Context, pcm []byte) (backend.VoiceSound, error) {
		coded++
		return backend.VoiceSound{Type: backend.VoiceOpus, Data: []byte{'o', pcm[0]}}, nil
	})
	cannot := coderFunc(func(context.Context, []byte) (backend.VoiceSound, error) {
		coded++
		return backend.VoiceSound{}, ErrCode
	})
	for _, c := range []struct {
		name  string
		coder Coder
		posts []error // what the host says, in order
		want  string  // what it got
		coded int
	}{
		{"no encoder", nil, []error{nil, nil, nil}, "r1 r1 r2", 0},
		{"Opus, the first piece twice", opus, []error{errNet, nil, nil}, "o1 o1 o2", 2},
		{"the encoder fails", cannot, []error{nil, nil, nil}, "r1 r1 r2", 1},
		{"the host cannot after all", opus, []error{backend.VoiceNoOpus, nil, nil, nil}, "o1 r1 r1 r2", 1},
	} {
		coded = 0
		var got bytes.Buffer
		s := Sender{Coder: c.coder, Post: func(_ context.Context, s backend.VoiceSound) (string, error) {
			err := c.posts[0]
			c.posts = c.posts[1:]
			switch s.Type {
			case backend.VoiceOpus:
				got.WriteString(" o" + string('0'+s.Data[1]))
			case backend.VoiceRaw:
				got.WriteString(" r" + string('0'+s.Data[0]))
			}
			return "x", err
		}}
		for _, p := range [][]byte{one, one, two} {
			_, _ = s.Turn(context.Background(), p)
		}
		if got.String() != " "+c.want || coded != c.coded {
			t.Errorf("%s: sent%s, coded %d times; want %s, %d", c.name, got.String(), coded, c.want, c.coded)
		}
	}
	// Cancel while the encoder works: nothing goes out, also not as samples.
	ctx, cancel := context.WithCancel(context.Background())
	s := Sender{Coder: coderFunc(func(ctx context.Context, _ []byte) (backend.VoiceSound, error) {
		cancel()
		return backend.VoiceSound{}, ctx.Err()
	}), Post: func(context.Context, backend.VoiceSound) (string, error) { t.Error("sent"); return "", nil }}
	if _, err := s.Turn(ctx, binary.LittleEndian.AppendUint16(nil, 1)); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
