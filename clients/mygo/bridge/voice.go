package main

// Voice messages: the browser posts a recording, koto-web has it turned into
// text and answers with that. The recording is in memory only, for as long as
// the request runs: never in a file and never in a log line, and neither is the
// text. The engine is not part of koto-web (voicesock.go).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const (
	// maxVoice is 30 s of 16 kHz mono samples of 16 bit, little endian. Opus
	// packets are far smaller and have the same limit: only the helper in the
	// daemon's jail looks inside and counts their seconds (voice/decode.h).
	maxVoice = 30 * 16000 * 2
	// maxVoiceRunes caps the text: 30 s of speech are some 500.
	maxVoiceRunes = 4000
	// voiceOpus is the Content-Type of Opus packets, each behind its length as 16
	// bit little endian: mono, 20 ms. With any other the body is samples.
	voiceOpus = "audio/x-koto-opus"
	// maxVoiceRate is how many recordings a login may send in voicePer.
	maxVoiceRate = 12
	voicePer     = time.Minute
)

// Variables for tests.
var (
	voiceUpload  = time.Minute      // to send the recording: a phone's uplink is slow
	voiceTimeout = 90 * time.Second // for the engine
	voiceProbe   = 5 * time.Second  // to say whether there is one
)

// voiceEngine turns speech into text. Its errors must not carry any of the
// text: they are logged.
type voiceEngine interface {
	// Installed reports whether there is an engine to ask.
	Installed(ctx context.Context) bool
	// Opus reports whether Text takes Opus packets.
	Opus(ctx context.Context) bool
	// Text returns what is said in sound, 16 kHz mono samples of 16 bit, little
	// endian, or Opus packets; "" when nobody speaks. The text is not trusted.
	Text(ctx context.Context, opus bool, sound []byte) (string, error)
}

// What an engine may answer instead of a text; any other error is a failure.
var (
	errVoiceAbsent = errors.New("voice: no engine installed")
	errVoiceBusy   = errors.New("voice: the engine is busy")
	errVoiceLong   = errors.New("voice: the recording is too long for the engine")
	errVoiceNoOpus = errors.New("voice: the engine takes samples only")
)

// The reasons a client tells apart.
const (
	voiceNotInstalled = "not_installed"
	voiceBusy         = "busy"
	voiceRate         = "rate"
	voiceTooLong      = "too_long"
	voiceBad          = "bad_request"
	voiceNothing      = "nothing_heard"
	voiceLate         = "timeout"
	voiceFailed       = "failed"
	voiceNoOpus       = "no_opus" // send samples
)

// voiceAnswer is the body of every answer to POST /voice: a text or a reason.
type voiceAnswer struct {
	Text   string `json:"text,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// voiceUse is what one login has asked for lately.
type voiceUse struct {
	busy bool
	at   []time.Time // within voicePer
}

// takeVoice counts a recording of the request's login. One at a time: the slot
// is taken until release. With -no-auth all browsers share one.
func (s *server) takeVoice(r *http.Request) (release func(), reason string) {
	k := ""
	if !s.noAuth {
		k = sessKey(credOf(r).cookie)
	}
	s.vmu.Lock()
	defer s.vmu.Unlock()
	now := s.auth.now()
	for key, u := range s.voices {
		for len(u.at) > 0 && now.Sub(u.at[0]) >= voicePer {
			u.at = u.at[1:]
		}
		if !u.busy && len(u.at) == 0 {
			delete(s.voices, key)
		}
	}
	u := s.voices[k]
	if u == nil {
		u = &voiceUse{}
		s.voices[k] = u
	}
	switch {
	case u.busy:
		return nil, voiceBusy
	case len(u.at) >= maxVoiceRate:
		return nil, voiceRate
	}
	u.busy, u.at = true, append(u.at, now)
	return func() {
		s.vmu.Lock()
		defer s.vmu.Unlock()
		u.busy = false
	}, ""
}

// handleVoice serves /voice. GET says whether there is an engine: without one
// the client offers no voice messages, and without "opus" it sends samples. POST
// takes a recording and answers with JSON.
func (s *server) handleVoice(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	switch r.Method {
	case http.MethodGet:
		ctx, cancel := context.WithTimeout(r.Context(), voiceProbe)
		defer cancel()
		on := s.voice != nil && s.voice.Installed(ctx)
		_ = json.NewEncoder(w).Encode(map[string]bool{"installed": on, "opus": on && s.voice.Opus(ctx)})
	case http.MethodPost:
		code, a := s.voiceText(w, r)
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(a)
	default:
		h.Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(voiceAnswer{Reason: voiceBad})
	}
}

// voiceText reads the recording and has the engine turn it into text.
func (s *server) voiceText(w http.ResponseWriter, r *http.Request) (int, voiceAnswer) {
	no := func(code int, reason string) (int, voiceAnswer) { return code, voiceAnswer{Reason: reason} }
	if s.voice == nil {
		return no(http.StatusNotImplemented, voiceNotInstalled)
	}
	if r.ContentLength > maxVoice {
		return no(http.StatusRequestEntityTooLarge, voiceTooLong)
	}
	release, reason := s.takeVoice(r)
	switch reason {
	case voiceBusy:
		return no(http.StatusConflict, reason)
	case voiceRate:
		return no(http.StatusTooManyRequests, reason)
	}
	running := false // the engine has the slot
	defer func() {
		if !running {
			release()
		}
	}()

	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(voiceUpload)) // limitBody's is for a login code
	sound, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxVoice))
	if err != nil {
		var long *http.MaxBytesError
		var late interface{ Timeout() bool }
		switch {
		case errors.As(err, &long):
			return no(http.StatusRequestEntityTooLarge, voiceTooLong)
		case errors.As(err, &late) && late.Timeout():
			return no(http.StatusRequestTimeout, voiceLate)
		}
		return no(http.StatusBadRequest, voiceBad)
	}
	_ = rc.SetReadDeadline(time.Time{}) // one that passes ends the request's context
	opus := r.Header.Get("Content-Type") == voiceOpus
	if len(sound) == 0 || !opus && len(sound)%2 != 0 {
		return no(http.StatusBadRequest, voiceBad)
	}

	ctx, cancel := context.WithTimeout(r.Context(), voiceTimeout)
	defer cancel()
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	running = true
	go func() { // an engine that does not stop holds the login's slot, not the answer
		text, err := s.voice.Text(ctx, opus, sound)
		release() // before the answer: the next recording may follow at once
		done <- result{text, err}
	}()
	var res result
	select {
	case res = <-done:
	case <-ctx.Done():
		res.err = ctx.Err()
	}
	switch {
	case res.err == nil:
	case errors.Is(res.err, errVoiceAbsent):
		return no(http.StatusNotImplemented, voiceNotInstalled)
	case errors.Is(res.err, errVoiceBusy):
		return no(http.StatusConflict, voiceBusy)
	case errors.Is(res.err, errVoiceLong):
		return no(http.StatusRequestEntityTooLarge, voiceTooLong)
	case errors.Is(res.err, errVoiceNoOpus):
		return no(http.StatusUnsupportedMediaType, voiceNoOpus)
	case errors.Is(res.err, context.DeadlineExceeded), errors.Is(res.err, context.Canceled):
		return no(http.StatusGatewayTimeout, voiceLate)
	default:
		log.Printf("koto-web: %v", res.err)
		return no(http.StatusBadGateway, voiceFailed)
	}
	text := cleanVoice(res.text)
	if text == "" {
		return no(http.StatusUnprocessableEntity, voiceNothing)
	}
	return http.StatusOK, voiceAnswer{Text: text}
}

// cleanVoice makes one plain line of an engine's text: control characters and
// invisible ones (they can turn the reading direction) are out, all white space
// is a single space, and it has at most maxVoiceRunes.
func cleanVoice(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case r == unicode.ReplacementChar, unicode.In(r, unicode.C):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxVoiceRunes {
		s = strings.TrimSpace(string(r[:maxVoiceRunes]))
	}
	return s
}
