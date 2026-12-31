package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"koto/clients/mygo/backend"
)

// Only what the host reads leaves: mono, 20 ms, and as many packets as the
// piece needs. (voice/decode.h refuses the same, and has its own tests.)
func TestPackets(t *testing.T) {
	pkt := []byte{9 << 3, 1, 2}
	many := func(n int, p []byte) (all [][]byte) {
		for range n {
			all = append(all, p)
		}
		return all
	}
	s, err := Packets(many(3, pkt), 2*Frame+1)
	want := bytes.Repeat([]byte{3, 0, 9 << 3, 1, 2}, 3)
	if err != nil || s.Type != backend.VoiceOpus || !bytes.Equal(s.Data, want) {
		t.Errorf("%+v, %v, want %v", s, err, want)
	}
	// A whole piece of 30 s: 1500 packets, one for what the encoder is behind,
	// and what it adds after that is left out.
	if s, err := Packets(many(1510, pkt), maxPiece); err != nil || len(s.Data) != 1501*5 {
		t.Errorf("30 s: %d bytes, %v", len(s.Data), err)
	}
	for name, bad := range map[string][][]byte{
		"a packet is missing": many(2, pkt),
		"empty packet":        {pkt, {}, pkt},
		"too long":            {pkt, append([]byte{9 << 3}, make([]byte, maxPacket)...), pkt},
		"stereo":              {pkt, {9<<3 | 4}, pkt},
		"two frames":          {pkt, {9<<3 | 1}, pkt},
		"60 ms":               {pkt, {11 << 3}, pkt},
		"CELT, 10 ms":         {pkt, {30 << 3}, pkt},
	} {
		if s, err := Packets(bad, 2*Frame+1); !errors.Is(err, ErrCode) || s.Data != nil {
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
