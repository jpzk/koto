package ws

import (
	"context"

	"koto/clients/mygo/backend"
)

var _ backend.PinBackend = (*Client)(nil)

// PinGroup implements backend.PinBackend.
func (c *Client) PinGroup(ctx context.Context, group string, on bool) error {
	return c.pin(ctx, sessionOp{op: "pin_group", group: group}, on)
}

// PinSession implements backend.PinBackend.
func (c *Client) PinSession(ctx context.Context, group, session string, on bool) error {
	if session == "default" || session == "-" { // the ack names it as the bridge does
		session = ""
	}
	return c.pin(ctx, sessionOp{op: "pin_session", group: group, session: session}, on)
}

func (c *Client) pin(ctx context.Context, op sessionOp, on bool) error {
	_, err := c.sessionCall(ctx, op, frame{T: op.op, On: on})
	return err
}
