package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"koto/clients/mygo/backend"
)

// maxVoiceAnswer is more than the longest text koto-web answers with.
const maxVoiceAnswer = 64 << 10

// Voice asks the bridge whether it has an engine for voice messages. A bridge
// that does not know the question has none.
func (s Site) Voice(ctx context.Context) (bool, error) {
	resp, err := s.do(ctx, Request{Method: "GET"}, "/voice", s.Secrets.Load())
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case statusOK:
	case statusNotFound, statusNotImplemented:
		return false, nil
	default:
		return false, fmt.Errorf("voice: bridge answered %s", status(resp.StatusCode))
	}
	var a struct {
		Installed bool `json:"installed"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, maxVoiceAnswer)).Decode(&a)
	return err == nil && a.Installed, nil // an old bridge answers with the page
}

// Transcribe posts a recording and returns its text.
func (s Site) Transcribe(ctx context.Context, pcm []byte) (string, error) {
	resp, err := s.do(ctx, Request{Method: "POST", ContentType: "application/octet-stream", Body: pcm}, "/voice", s.Secrets.Load())
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == statusUnauthorized {
		return "", errors.New("session expired, reload and log in again")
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
		e == backend.VoiceNothing, e == backend.VoiceTimeout, e == backend.VoiceFailed:
		return "", e
	}
	return "", fmt.Errorf("voice: bridge answered %s", status(resp.StatusCode))
}
