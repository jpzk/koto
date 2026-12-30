package main

import (
	"context"

	"koto/clients/mygo/backend"
)

// SendVideo is backend.VideoSender: a prompt with a video goes to POST
// /upload, not over the socket.
func (f fileBackend) SendVideo(ctx context.Context, group, session, text string, v backend.Video, sent func(int64)) error {
	return f.site.SendVideo(ctx, group, session, text, v, sent)
}

var _ backend.VideoSender = fileBackend{}
