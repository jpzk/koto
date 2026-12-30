package backend

import "context"

// VoiceBackend is a Backend that can have a recording turned into text. The
// sound goes to the operator's own koto-web and nowhere else.
type VoiceBackend interface {
	// Voice reports whether there is an engine. Without one the client offers
	// no voice messages.
	Voice(ctx context.Context) (bool, error)
	// Transcribe returns what is said in pcm: 16 kHz mono samples of 16 bit,
	// little endian, at most 30 s. A VoiceError says why there is no text.
	Transcribe(ctx context.Context, pcm []byte) (string, error)
}

// VoiceError is why koto-web has no text for a recording, by the reason of its
// answer. A client words them itself.
type VoiceError string

// The reasons of POST /voice.
const (
	VoiceNotInstalled VoiceError = "not_installed"
	VoiceBusy         VoiceError = "busy"
	VoiceRate         VoiceError = "rate"
	VoiceTooLong      VoiceError = "too_long"
	VoiceNothing      VoiceError = "nothing_heard"
	VoiceTimeout      VoiceError = "timeout"
	VoiceFailed       VoiceError = "failed"
)

func (e VoiceError) Error() string { return "voice: " + string(e) }
