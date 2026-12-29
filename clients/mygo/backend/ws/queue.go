package ws

import (
	"context"
	"encoding/base64"
	"errors"
	"time"

	"koto/clients/mygo/backend"
)

// queue.go: messages to a session. Each carries a req number and waits for
// the "sent" frame with the same one (ask), so that a refused text can go
// back in the message box.

const evSent = "sent"

var (
	errSentLost = errors.New("the connection dropped before koto confirmed the message: look for it in the chat before you send it again")
	errSentLate = errors.New("koto did not confirm the message in time: look for it in the chat before you send it again")
)

// How long a message waits for its answer. The bridge gives the daemon 15 s;
// an image has to get there first, over a phone's uplink.
const (
	textWait  = 40 * time.Second
	imageWait = 5 * time.Minute
)

var _ backend.QueueBackend = (*Client)(nil)

func (c *Client) say(ctx context.Context, f frame) error {
	wait := textWait
	if f.Image != "" {
		wait = imageWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	err := c.ask(ctx, f)
	switch {
	case errors.Is(err, ErrLost):
		return errSentLost
	case errors.Is(err, errUnconfirmed):
		return errSentLate
	}
	return err
}

// Send posts a user message, with an optional image.
func (c *Client) Send(ctx context.Context, group, session, text string, img *backend.Image) error {
	f := frame{T: "send", Group: group, Session: session, Text: text}
	if img != nil {
		f.Image, f.ImageMime = base64.StdEncoding.EncodeToString(img.Data()), img.Mime()
	}
	return c.say(ctx, f)
}

// Steer injects text into the running turn.
func (c *Client) Steer(ctx context.Context, group, session, text string) error {
	return c.say(ctx, frame{T: "steer", Group: group, Session: session, Text: text})
}

// SendNow implements backend.QueueBackend.
func (c *Client) SendNow(ctx context.Context, group, session string, q backend.Queued) error {
	return c.say(ctx, frame{T: "steer_queued", Group: group, Session: session, ID: q.ID, Text: q.Text})
}
