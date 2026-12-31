package mock

import (
	"context"

	"koto/clients/mygo/backend"
)

var _ backend.VoiceBackend = (*Mock)(nil)

// Voice implements backend.VoiceBackend: there is an engine when the options
// have one.
func (m *Mock) Voice(context.Context) (backend.VoiceHost, error) {
	return backend.VoiceHost{Installed: m.opt.Voice != nil}, nil
}

// Transcribe implements backend.VoiceBackend.
func (m *Mock) Transcribe(ctx context.Context, s backend.VoiceSound) (string, error) {
	if m.opt.Voice == nil {
		return "", backend.VoiceNotInstalled
	}
	return m.opt.Voice(ctx, s.Data)
}
