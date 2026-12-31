package backend

import "context"

// VoiceBackend is a Backend that can have a recording turned into text. The
// sound goes to the operator's own koto-web and nowhere else.
type VoiceBackend interface {
	// Voice reports whether there is an engine. Without one the client offers
	// no voice messages.
	Voice(ctx context.Context) (bool, error)
	// Transcribe returns what is said in one piece of sound, at most 30 s. A
	// VoiceError says why there is no text.
	Transcribe(ctx context.Context, s VoiceSound) (string, error)
}

// VoiceSound is a piece of a recording as it goes to koto-web.
type VoiceSound struct {
	Type string // the Content-Type
	Data []byte
}

// VoiceRaw is the Type of plain samples: 16 kHz mono, 16 bit little endian.
// Every koto-web with voice messages takes it.
const VoiceRaw = "application/octet-stream"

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
	// VoiceLogin: the browser is not logged in any more.
	VoiceLogin VoiceError = "login"
)

func (e VoiceError) Error() string { return "voice: " + string(e) }
