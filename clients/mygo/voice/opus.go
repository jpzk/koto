package voice

import (
	"context"
	"encoding/binary"
	"errors"
	"time"

	"koto/clients/mygo/backend"
)

const (
	opusFrame  = Rate / 50                                         // samples of a packet: 20 ms, the only size the host takes
	opusSkip   = 104                                               // samples the encoder puts ahead of the sound
	maxPacket  = 1275                                              // bytes, RFC 6716
	maxPackets = (maxPiece + opusSkip + opusFrame - 1) / opusFrame // what the host takes of one piece
	// codeTime is how long the encoder may take for a piece, and for being
	// loaded, before the piece goes as samples.
	codeTime = time.Minute
)

// ErrCode is an encoder whose output the host would refuse.
var ErrCode = errors.New("voice: the encoder made something else than mono Opus of 20 ms")

// Opus is what an encoder made of a piece of samples samples: packets, each
// behind its length, as the speech helper on the host reads it (voice/decode.h).
// What the host would refuse, or too few packets, is an error: a gap must not
// go unnoticed.
func Opus(b []byte, samples int) (backend.VoiceSound, error) {
	n := 0
	for at := 0; at < len(b); n++ {
		if len(b)-at < 3 {
			return backend.VoiceSound{}, ErrCode
		}
		size := int(binary.LittleEndian.Uint16(b[at:]))
		if at += 2; size == 0 || size > maxPacket || size > len(b)-at || !frame20(b[at]) {
			return backend.VoiceSound{}, ErrCode
		}
		at += size
	}
	if n > maxPackets || n*opusFrame < samples+opusSkip {
		return backend.VoiceSound{}, ErrCode
	}
	return backend.VoiceSound{Type: backend.VoiceOpus, Data: b}, nil
}

// frame20: does a packet with this first byte hold one mono frame of 20 ms?
// (RFC 6716, 3.1)
func frame20(toc byte) bool {
	if toc&7 != 0 { // stereo, or more than one frame
		return false
	}
	switch c := toc >> 3; {
	case c < 12: // SILK: 10, 20, 40, 60 ms
		return c%4 == 1
	case c < 16: // hybrid: 10, 20 ms
		return c%2 == 1
	default: // CELT: 2.5, 5, 10, 20 ms
		return c%4 == 3
	}
}

// Sender turns the pieces of one recording into text over Post: as Opus where
// Coder and the host can, as samples otherwise. Its Turn is a Turner.
type Sender struct {
	Coder Coder // nil: samples
	Post  func(ctx context.Context, s backend.VoiceSound) (string, error)

	of    *byte // the piece that coded was made of
	coded backend.VoiceSound
}

// Warmer is a Coder that has something to load before its first piece.
type Warmer interface{ Warm() }

// Turn has one piece turned into text. A piece that is tried again is not coded
// again.
func (s *Sender) Turn(ctx context.Context, pcm []byte) (string, error) {
	if s.Coder != nil && len(pcm) > 0 && s.of != &pcm[0] {
		cctx, cancel := context.WithTimeout(ctx, codeTime)
		snd, err := s.Coder.Code(cctx, pcm)
		cancel()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if s.of, s.coded = &pcm[0], snd; err != nil {
			s.Coder = nil // it will not do better on the next one
		}
	}
	if s.Coder != nil {
		text, err := s.Post(ctx, s.coded)
		if !errors.Is(err, backend.VoiceNoOpus) {
			return text, err
		}
		s.Coder = nil // the host was changed for an older one
	}
	s.coded = backend.VoiceSound{}
	return s.Post(ctx, backend.VoiceSound{Type: backend.VoiceRaw, Data: pcm})
}
