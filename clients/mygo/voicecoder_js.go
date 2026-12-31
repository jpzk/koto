//go:build js

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"syscall/js"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/voice"
)

// browserCoder has the browser's own encoder (WebCodecs) make Opus. It runs on
// the device. A browser without one sends samples.
type browserCoder struct{}

func newVoiceCoder() voice.Coder {
	if !js.Global().Get("AudioEncoder").Truthy() || !js.Global().Get("AudioData").Truthy() {
		return nil
	}
	return browserCoder{}
}

// Code implements voice.Coder.
func (browserCoder) Code(ctx context.Context, pcm []byte) (snd backend.VoiceSound, err error) {
	defer func() {
		if recover() != nil { // the browser threw
			snd, err = backend.VoiceSound{}, errors.New("voice: the browser's encoder threw")
		}
	}()
	win := js.Global()
	bytes := win.Get("Uint8Array")
	config := map[string]any{"codec": "opus", "sampleRate": voice.Rate, "numberOfChannels": 1, "bitrate": voice.Bitrate,
		"opus": map[string]any{"format": "opus", "frameDuration": 20000, "application": "voip"}}

	done := make(chan error, 4) // each callback says at most one thing
	say := func(e error) {
		select {
		case done <- e:
		default:
		}
	}
	var packets [][]byte
	output := js.FuncOf(func(_ js.Value, a []js.Value) any {
		n := a[0].Get("byteLength").Int()
		if n > 4096 { // no packet of a piece of speech: Packets refuses it
			n = 0
		}
		p := make([]byte, n)
		if n > 0 {
			b := bytes.New(n)
			a[0].Call("copyTo", b)
			js.CopyBytesToGo(p, b)
		}
		packets = append(packets, p)
		return nil
	})
	defer output.Release()
	failed := js.FuncOf(func(js.Value, []js.Value) any { say(errors.New("voice: the browser cannot encode")); return nil })
	defer failed.Release()
	flushed := js.FuncOf(func(_ js.Value, a []js.Value) any { say(nil); return nil })
	defer flushed.Release()
	wait := func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e := <-done:
			return e
		}
	}

	able := false
	supported := js.FuncOf(func(_ js.Value, a []js.Value) any { able = a[0].Get("supported").Truthy(); say(nil); return nil })
	defer supported.Release()
	win.Get("AudioEncoder").Call("isConfigSupported", config).Call("then", supported, failed)
	if err := wait(); err != nil {
		return snd, err
	}
	if !able {
		return snd, errors.New("voice: the browser has no Opus")
	}

	enc := win.Get("AudioEncoder").New(map[string]any{"output": output, "error": failed})
	defer func() {
		if enc.Get("state").String() != "closed" {
			enc.Call("close")
		}
	}()
	enc.Call("configure", config)
	samples := len(pcm) / 2
	f := make([]byte, 4*voice.Frame)
	// One frame more: the encoder is some samples behind, and the last word
	// must not stay in it.
	for at := 0; at < samples+voice.Frame; at += voice.Frame {
		clear(f)
		for i := at; i < min(at+voice.Frame, samples); i++ {
			v := float32(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768
			binary.LittleEndian.PutUint32(f[4*(i-at):], math.Float32bits(v))
		}
		b := bytes.New(len(f))
		js.CopyBytesToJS(b, f)
		d := win.Get("AudioData").New(map[string]any{"format": "f32-planar", "sampleRate": voice.Rate, "numberOfFrames": voice.Frame,
			"numberOfChannels": 1, "timestamp": at / voice.Frame * 20000, "data": b})
		enc.Call("encode", d)
		d.Call("close")
	}
	enc.Call("flush").Call("then", flushed, failed)
	if err := wait(); err != nil {
		return snd, err
	}
	return voice.Packets(packets, samples)
}
