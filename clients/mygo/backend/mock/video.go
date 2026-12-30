package mock

import (
	"context"
	"fmt"
	"io"
	"time"

	"koto/clients/mygo/backend"
)

var _ backend.VideoSender = (*Mock)(nil)

// SendVideo implements backend.VideoSender: it reads the video in 20 steps,
// Delay apart, and then sends the text with the line that the daemon adds.
func (m *Mock) SendVideo(ctx context.Context, group, session, text string, v backend.Video, sent func(int64)) error {
	if m.opt.OnSendVideo != nil {
		if err := m.opt.OnSendVideo(ctx, group, session, text, v, sent); err != nil {
			return err
		}
	}
	r, gone := v.Reader(), int64(0)
	for gone < v.Size() {
		n, err := io.CopyN(io.Discard, r, min(v.Size()/20+1, v.Size()-gone))
		if err != nil {
			return err
		}
		gone += n
		sent(gone)
		select {
		case <-time.After(5 * m.opt.Delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m.mu.Lock()
	m.nextID++
	line := fmt.Sprintf("[video: .cs/uploads/vid-%d-%016x.%s]", m.nextID, m.nextID, v.Mime()[len("video/"):])
	m.mu.Unlock()
	if text != "" {
		line = text + "\n" + line
	}
	return m.Send(ctx, group, session, line, nil)
}
