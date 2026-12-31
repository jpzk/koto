package backend

import "context"

// VoiceBackend is a Backend that can have a recording turned into text. The
// sound goes to the operator's own koto-web and nowhere else.
type VoiceBackend interface {
	// Voice reports what the host can do with a recording.
	Voice(ctx context.Context) (VoiceHost, error)
	// Transcribe returns what is said in one piece of sound, at most 30 s. A
	// VoiceError says why there is no text.
	Transcribe(ctx context.Context, s VoiceSound) (string, error)
}

// VoiceHost is what koto-web says of its engine.
type VoiceHost struct {
	Installed bool // there is one: without it the client offers no voice messages
	Opus      bool // it takes VoiceOpus as well as VoiceRaw
}

// VoiceSound is a piece of a recording as it goes to koto-web.
type VoiceSound struct {
	Type string // the Content-Type
	Data []byte
}

// VoiceRaw is the Type of plain samples: 16 kHz mono, 16 bit little endian.
// Every koto-web with voice messages takes it.
const VoiceRaw = "application/octet-stream"

// VoiceOpus is the Type of Opus packets, mono and 20 ms each, every one behind
// its length as 16 bit little endian. Only for a VoiceHost that says so.
const VoiceOpus = "audio/x-koto-opus"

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
	// VoiceNoOpus: this host takes samples only.
	VoiceNoOpus VoiceError = "no_opus"
	// VoiceLogin: the browser is not logged in any more.
	VoiceLogin VoiceError = "login"
)

func (e VoiceError) Error() string { return "voice: " + string(e) }
