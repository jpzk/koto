//go:build js

package main

import (
	"context"
	"errors"
	"sync"
	"syscall/js"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/voice"
)

// workerCoder has web/opusenc.js make Opus: our own build of libopus, on the
// device, in a worker, so that the page does not stand still. The worker and its
// wasm file are loaded when the first recording begins.
type workerCoder struct {
	url string

	mu     sync.Mutex
	worker js.Value // undefined: none runs
	id     int
}

// newVoiceCoder is nil where there are no workers, or an index.html that names
// none: then the sound goes as samples.
func newVoiceCoder() voice.Coder {
	u := js.Global().Get("kotoOpusWorker")
	if u.Type() != js.TypeString || !js.Global().Get("Worker").Truthy() {
		return nil
	}
	return &workerCoder{url: u.String()}
}

var errCoder = errors.New("voice: the encoder does not run")

// Warm implements voice.Warmer.
func (c *workerCoder) Warm() {
	if c.mu.TryLock() { // else it runs
		defer c.mu.Unlock()
		defer func() { _ = recover() }() // Code says it
		c.start()
	}
}

func (c *workerCoder) start() {
	if !c.worker.Truthy() {
		c.worker = js.Global().Get("Worker").New(c.url)
	}
}

// stop ends the worker, whatever it does. The next recording starts another.
func (c *workerCoder) stop() {
	if c.worker.Truthy() {
		c.worker.Call("terminate")
	}
	c.worker = js.Undefined()
}

// Code implements voice.Coder.
func (c *workerCoder) Code(ctx context.Context, pcm []byte) (snd backend.VoiceSound, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		if recover() != nil { // the browser threw
			snd, err = backend.VoiceSound{}, errCoder
		}
		if err != nil {
			c.stop()
		}
	}()
	c.start()
	c.id++
	id := c.id
	type answer struct {
		opus []byte
		err  error
	}
	done := make(chan answer, 1)
	say := func(a answer) {
		select {
		case done <- a:
		default:
		}
	}
	array := js.Global().Get("Uint8Array")
	message := js.FuncOf(func(_ js.Value, a []js.Value) any {
		d := a[0].Get("data")
		if d.Get("id").Int() != id {
			return nil
		}
		opus := d.Get("opus")
		if !opus.Truthy() {
			say(answer{err: errCoder})
			return nil
		}
		b := make([]byte, min(opus.Get("byteLength").Int(), 2*len(pcm)+1024))
		js.CopyBytesToGo(b, array.New(opus))
		say(answer{opus: b})
		return nil
	})
	defer message.Release()
	failed := js.FuncOf(func(js.Value, []js.Value) any { say(answer{err: errCoder}); return nil })
	defer failed.Release()
	c.worker.Set("onmessage", message)
	c.worker.Set("onerror", failed) // also: its file is not there
	defer func() {
		c.worker.Set("onmessage", js.Null())
		c.worker.Set("onerror", js.Null())
	}()

	b := array.New(len(pcm))
	js.CopyBytesToJS(b, pcm)
	buf := b.Get("buffer")
	c.worker.Call("postMessage", map[string]any{"id": id, "pcm": buf}, []any{buf})
	select {
	case <-ctx.Done():
		return snd, ctx.Err()
	case a := <-done:
		if a.err != nil {
			return snd, a.err
		}
		return voice.Opus(a.opus, len(pcm)/2)
	}
}
