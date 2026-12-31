package ws

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"koto/clients/mygo/backend"
)

// maxVoiceAnswer is more than the longest text koto-web answers with.
const maxVoiceAnswer = 64 << 10

// Voice asks the bridge whether it has an engine for voice messages, and whether
// that takes Opus. A bridge that does not know the question has none.
func (s Site) Voice(ctx context.Context) (backend.VoiceHost, error) {
	resp, err := s.do(ctx, Request{Method: "GET"}, "/voice", s.Secrets.Load())
	if err != nil {
		return backend.VoiceHost{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case statusOK:
	case statusNotFound, statusNotImplemented:
		return backend.VoiceHost{}, nil
	default:
		return backend.VoiceHost{}, fmt.Errorf("voice: bridge answered %s", status(resp.StatusCode))
	}
	var a struct {
		Installed bool `json:"installed"`
		Opus      bool `json:"opus"` // an older bridge does not say it
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, maxVoiceAnswer)).Decode(&a)
	if err != nil || !a.Installed { // an old bridge answers with the page
		return backend.VoiceHost{}, nil
	}
	return backend.VoiceHost{Installed: true, Opus: a.Opus}, nil
}

// Transcribe posts a piece of a recording and returns its text.
func (s Site) Transcribe(ctx context.Context, snd backend.VoiceSound) (string, error) {
	resp, err := s.do(ctx, Request{Method: "POST", ContentType: snd.Type, Body: snd.Data}, "/voice", s.Secrets.Load())
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == statusUnauthorized {
		return "", backend.VoiceLogin
	}
	var a struct {
		Text   string `json:"text"`
		Reason string `json:"reason"`
	}
	bad := json.NewDecoder(io.LimitReader(resp.Body, maxVoiceAnswer)).Decode(&a) != nil
	switch e := backend.VoiceError(a.Reason); {
	case bad:
	case resp.StatusCode == statusOK && a.Text != "":
		return a.Text, nil
	case resp.StatusCode == statusOK:
		return "", backend.VoiceNothing
	case e == backend.VoiceNotInstalled, e == backend.VoiceBusy, e == backend.VoiceRate, e == backend.VoiceTooLong,
		e == backend.VoiceNothing, e == backend.VoiceTimeout, e == backend.VoiceFailed, e == backend.VoiceNoOpus:
		return "", e
	}
	return "", fmt.Errorf("voice: bridge answered %s", status(resp.StatusCode))
}
