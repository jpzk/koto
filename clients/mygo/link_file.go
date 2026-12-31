package main

import (
	"context"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/ws"
)

// fileBackend adds GET /file and /voice to the ws backend. It embeds
// the client itself, not the Backend interface: that would hide every optional
// interface from the app, and with it the "+", Delete and Configure.
type fileBackend struct {
	*ws.Client
	site ws.Site
}

func (f fileBackend) ReadFile(ctx context.Context, group, path string) (backend.File, error) {
	return f.site.ReadFile(ctx, group, path)
}

func (f fileBackend) Voice(ctx context.Context) (backend.VoiceHost, error) { return f.site.Voice(ctx) }

func (f fileBackend) ReadPreview(ctx context.Context, group, path string) (backend.File, error) {
	return f.site.ReadPreview(ctx, group, path)
}

func (f fileBackend) Transcribe(ctx context.Context, s backend.VoiceSound) (string, error) {
	return f.site.Transcribe(ctx, s)
}

// What the app asks its backend for with a type assertion.
var (
	_ backend.Backend        = fileBackend{}
	_ backend.FileReader     = fileBackend{}
	_ backend.PreviewReader  = fileBackend{}
	_ backend.ShellBackend   = fileBackend{}
	_ backend.InboxBackend   = fileBackend{}
	_ backend.SessionBackend = fileBackend{}
	_ backend.StatsBackend   = fileBackend{}
	_ backend.ConfigBackend  = fileBackend{}
	_ backend.VoiceBackend   = fileBackend{}
)
