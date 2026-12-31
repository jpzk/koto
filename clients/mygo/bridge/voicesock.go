package main

// The engine is a program of its own that the koto daemon starts, jailed, for
// each recording. koto-web reaches it over a unix socket of the daemon. One
// request per connection, all numbers uint32 little endian:
//
//	request  byte count, samples (16 kHz mono, 16 bit little endian);
//	         with voiceOpusBit in the count, Opus packets
//	reply    status byte, byte count, text (UTF-8, at most maxVoiceReply)
//
// Closing the connection early means that nobody wants the text any more.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// maxVoiceReply is the longest text the daemon sends.
const maxVoiceReply = 16384

// voiceOpusBit marks Opus packets. For a daemon that does not know it the
// recording is too long, so it never takes packets for samples.
const voiceOpusBit = 1 << 31

// The reply's status byte.
const (
	voiceStOK = iota
	voiceStBusy
	voiceStTooLong
	voiceStFailed
	voiceStAbsent
)

var errVoiceFailed = errors.New("voice: the engine failed")

// voiceSocket is the voiceEngine behind the daemon's socket (-voice-socket).
type voiceSocket struct{ path string }

// Installed sends a recording of no samples: the daemon says status 4 when it
// has no engine. Any other answer means that there is one, busy or not.
func (v voiceSocket) Installed(ctx context.Context) bool {
	_, err := v.Text(ctx, false, nil)
	return err == nil || errors.Is(err, errVoiceBusy) || errors.Is(err, errVoiceFailed)
}

// Opus asks the same with voiceOpusBit.
func (v voiceSocket) Opus(ctx context.Context) bool {
	_, err := v.Text(ctx, true, nil)
	return err == nil
}

func (v voiceSocket) Text(ctx context.Context, opus bool, sound []byte) (string, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", v.path)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("%w: %v", errVoiceAbsent, err)
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })
	defer stop()
	go func() { // apart: a daemon that is busy answers without reading all of it
		n := uint32(len(sound))
		if opus {
			n |= voiceOpusBit
		}
		req := net.Buffers{binary.LittleEndian.AppendUint32(nil, n), sound}
		_, _ = req.WriteTo(c)
	}()
	var head [5]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return "", v.broken(ctx, err)
	}
	switch head[0] {
	case voiceStOK:
	case voiceStBusy:
		return "", errVoiceBusy
	case voiceStTooLong:
		if opus { // koto-web has checked the size: the daemon does not know the bit
			return "", errVoiceNoOpus
		}
		return "", errVoiceLong
	case voiceStAbsent:
		return "", errVoiceAbsent
	default:
		return "", errVoiceFailed
	}
	n := binary.LittleEndian.Uint32(head[1:])
	if n > maxVoiceReply {
		return "", fmt.Errorf("voice: the daemon announced a text of %d bytes", n)
	}
	text := make([]byte, n)
	if _, err := io.ReadFull(c, text); err != nil {
		return "", v.broken(ctx, err)
	}
	return string(text), nil
}

func (v voiceSocket) broken(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("voice: no whole reply from the daemon: %v", err)
}

// fakeVoice (-voice-fake) listens to nothing and always says the same. To try
// the client without an engine, development only.
type fakeVoice struct{}

func (fakeVoice) Installed(context.Context) bool { return true }

func (fakeVoice) Opus(context.Context) bool { return true }

func (fakeVoice) Text(ctx context.Context, opus bool, sound []byte) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(time.Second):
	}
	if opus {
		return fmt.Sprintf("fake voice engine, %d bytes of Opus", len(sound)), nil
	}
	return fmt.Sprintf("fake voice engine, %.1f seconds of sound", float64(len(sound))/32000), nil
}
