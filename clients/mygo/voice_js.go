//go:build js

package main

import (
	"encoding/binary"
	"math"
	"sync"
	"syscall/js"
	"time"

	"koto/clients/mygo/shell"
)

// askAfter is how long the browser may take before it is taken to be asking the
// user, where it does not tell.
const askAfter = 1500 * time.Millisecond

// micWorklet hands on what the microphone hears, one channel, some 2048 samples
// at a time. It runs on the browser's audio thread.
const micWorklet = `registerProcessor("koto-mic", class extends AudioWorkletProcessor {
  constructor() { super(); this.buf = new Float32Array(2048); this.n = 0; }
  process(inputs) {
    const ch = inputs[0];
    if (!ch || !ch.length) return true;
    for (let i = 0; i < ch[0].length; i++) {
      let v = 0;
      for (const c of ch) v += c[i];
      this.buf[this.n++] = v / ch.length;
      if (this.n === this.buf.length) {
        this.port.postMessage(this.buf, [this.buf.buffer]);
        this.buf = new Float32Array(2048); this.n = 0;
      }
    }
    return true;
  }
});`

// browserMic is a shell.Microphone: getUserMedia into an audio worklet. The
// samples go into Go and nowhere else. The microphone is on from Open to close,
// and off as soon as the page is hidden.
type browserMic struct {
	granted bool // in this page, whatever the browser says of the next time
}

func newMicrophone() shell.Microphone { return &browserMic{} }

// hearing is one Open.
type hearing struct {
	events chan shell.MicEvent // to the shell, off the browser's thread
	over   bool
	answer bool // the browser has given the microphone
	asked  bool
	stream js.Value
	audio  js.Value // AudioContext
	node   js.Value
	source js.Value
	funcs  []js.Func
	undo   []func()
}

func (m *browserMic) Open(on func(shell.MicEvent)) func() {
	h := &hearing{events: make(chan shell.MicEvent, 1024)}
	go func() {
		for ev := range h.events {
			on(ev)
		}
	}()
	m.start(h)
	return sync.OnceFunc(h.close)
}

// tell hands ev on. The shell takes them faster than they come.
func (h *hearing) tell(ev shell.MicEvent) {
	if h.over {
		return
	}
	select {
	case h.events <- ev:
	default:
	}
}

func (h *hearing) fail(e shell.MicError) {
	h.tell(shell.MicEvent{Kind: shell.MicFailed, Err: e})
	h.close()
}

// fn is a callback that lives as long as h, and does nothing after it.
func (h *hearing) fn(f func(js.Value)) js.Func {
	cb := js.FuncOf(func(_ js.Value, a []js.Value) any {
		if !h.over {
			v := js.Undefined()
			if len(a) > 0 {
				v = a[0]
			}
			f(v)
		}
		return nil
	})
	h.funcs = append(h.funcs, cb)
	return cb
}

func (h *hearing) listen(on js.Value, event string, f func(js.Value)) {
	cb := h.fn(f)
	on.Call("addEventListener", event, cb)
	h.undo = append(h.undo, func() { on.Call("removeEventListener", event, cb) })
}

// close turns everything off.
func (h *hearing) close() {
	if h.over {
		return
	}
	h.over = true
	close(h.events)
	for _, u := range h.undo {
		u()
	}
	if h.stream.Truthy() {
		stopTracks(h.stream)
	}
	if h.source.Truthy() {
		h.source.Call("disconnect")
	}
	if h.node.Truthy() {
		h.node.Get("port").Set("onmessage", js.Null())
		h.node.Call("disconnect")
	}
	if h.audio.Truthy() {
		h.audio.Call("close").Call("catch", ignore)
	}
	// Not at once: a promise that is still open may yet call one.
	time.AfterFunc(time.Minute, func() {
		for _, f := range h.funcs {
			f.Release()
		}
	})
}

func (h *hearing) asking() {
	if !h.answer && !h.asked {
		h.asked = true
		h.tell(shell.MicEvent{Kind: shell.MicAsking})
	}
}

func (m *browserMic) start(h *hearing) {
	defer func() {
		if recover() != nil { // the browser threw
			h.fail(shell.MicLost)
		}
	}()
	win := js.Global()
	if !win.Get("isSecureContext").Truthy() {
		h.fail(shell.MicInsecure)
		return
	}
	media := win.Get("navigator").Get("mediaDevices")
	if !media.Truthy() || !media.Get("getUserMedia").Truthy() || !win.Get("AudioWorkletNode").Truthy() {
		h.fail(shell.MicMissing)
		return
	}
	h.listen(win.Get("document"), "visibilitychange", func(js.Value) {
		if win.Get("document").Get("hidden").Truthy() {
			h.fail(shell.MicLost)
		}
	})
	h.listen(win, "pagehide", func(js.Value) { h.fail(shell.MicLost) })

	// It outlives h: a microphone given too late has to be turned off again.
	var got, no js.Func
	release := func() { got.Release(); no.Release() }
	got = js.FuncOf(func(_ js.Value, a []js.Value) any {
		release()
		m.granted = true
		if h.over {
			stopTracks(a[0])
			return nil
		}
		h.answer, h.stream = true, a[0]
		h.hear()
		return nil
	})
	no = js.FuncOf(func(_ js.Value, a []js.Value) any {
		release()
		h.fail(micError(a[0]))
		return nil
	})
	media.Call("getUserMedia", map[string]any{"video": false, "audio": map[string]any{
		"channelCount": map[string]any{"ideal": 1}, "echoCancellation": false, "noiseSuppression": true, "autoGainControl": true,
	}}).Call("then", got, no)
	m.watchQuestion(h)
}

// watchQuestion tells the shell when the browser asks the user. A microphone
// that is only slow to open is no question.
func (m *browserMic) watchQuestion(h *hearing) {
	if m.granted {
		return
	}
	slow := time.AfterFunc(askAfter, h.asking)
	perms := js.Global().Get("navigator").Get("permissions")
	if !perms.Truthy() {
		return
	}
	perms.Call("query", map[string]any{"name": "microphone"}).Call("then", h.fn(func(st js.Value) {
		switch st.Get("state").String() {
		case "prompt":
			h.asking()
		case "granted":
			slow.Stop()
		}
	}), ignore)
}

func micError(err js.Value) shell.MicError {
	if err.Type() == js.TypeObject {
		switch err.Get("name").String() {
		case "NotAllowedError", "SecurityError":
			return shell.MicDenied
		case "NotFoundError", "OverconstrainedError":
			return shell.MicMissing
		}
	}
	return shell.MicLost
}

// hear listens to h.stream.
func (h *hearing) hear() {
	defer func() {
		if recover() != nil {
			h.fail(shell.MicLost)
		}
	}()
	win := js.Global()
	if t := h.stream.Call("getAudioTracks").Index(0); t.Truthy() {
		h.listen(t, "ended", func(js.Value) { h.fail(shell.MicLost) }) // not fired by stop()
	}
	// At the device's own rate: some browsers refuse another.
	h.audio = win.Get("AudioContext").New()
	rate := h.audio.Get("sampleRate").Int()
	lost := h.fn(func(js.Value) { h.fail(shell.MicLost) })
	blob := win.Get("Blob").New([]any{micWorklet}, map[string]any{"type": "text/javascript"})
	url := win.Get("URL").Call("createObjectURL", blob)
	h.undo = append(h.undo, func() { win.Get("URL").Call("revokeObjectURL", url) })
	h.audio.Get("audioWorklet").Call("addModule", url).Call("then", h.fn(func(js.Value) {
		defer func() {
			if recover() != nil {
				h.fail(shell.MicLost)
			}
		}()
		h.node = win.Get("AudioWorkletNode").New(h.audio, "koto-mic")
		open := false
		h.node.Get("port").Set("onmessage", h.fn(func(ev js.Value) {
			if !open { // it hears: now the user can talk
				open = true
				h.tell(shell.MicEvent{Kind: shell.MicOpen, Rate: rate})
			}
			h.tell(shell.MicEvent{Kind: shell.MicSound, Sound: floats(ev.Get("data"))})
		}))
		h.source = h.audio.Call("createMediaStreamSource", h.stream)
		h.source.Call("connect", h.node)
		// Browsers run only what leads to the speaker. The worklet puts out
		// silence.
		h.node.Call("connect", h.audio.Get("destination"))
		h.audio.Call("resume").Call("catch", ignore)
	}), lost)
}

// floats copies a Float32Array.
func floats(a js.Value) []float32 {
	b := make([]byte, a.Get("byteLength").Int())
	js.CopyBytesToGo(b, js.Global().Get("Uint8Array").New(a.Get("buffer"), a.Get("byteOffset"), len(b)))
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out
}
