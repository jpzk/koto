package ws

import (
	"context"
	"encoding/json"

	"koto/clients/mygo/backend"
)

// evConfigAck answers a config_get, config_models or config_set. It names
// its call as a session_ack does.
const evConfigAck = "config_ack"

var _ backend.ConfigBackend = (*Client)(nil)

type configAck struct {
	Config    map[string]string `json:"config"`
	Providers []string          `json:"providers"`
	Models    []backend.Model   `json:"models"`
	Saved     bool              `json:"saved"`
	Restarted bool              `json:"restarted"`
}

func (c *Client) configCall(ctx context.Context, op sessionOp, f frame) (configAck, error) {
	f.T = "config_" + op.op
	a, err := c.sessionCall(ctx, op, f)
	var out configAck
	if len(a.raw) > 0 {
		if bad := json.Unmarshal(a.raw, &out); err == nil {
			err = bad
		}
	}
	return out, err
}

// GroupConfig implements backend.ConfigBackend.
func (c *Client) GroupConfig(ctx context.Context, group string) (backend.GroupConfig, error) {
	a, err := c.configCall(ctx, sessionOp{op: "get", group: group}, frame{})
	return backend.GroupConfig{Values: a.Config, Providers: a.Providers}, err
}

// Models implements backend.ConfigBackend.
func (c *Client) Models(ctx context.Context, group, provider string) ([]backend.Model, error) {
	a, err := c.configCall(ctx, sessionOp{op: "models", group: group, provider: provider}, frame{})
	return a.Models, err
}

// SetGroupConfig implements backend.ConfigBackend.
func (c *Client) SetGroupConfig(ctx context.Context, group string, set map[string]string, restart bool) (backend.ConfigSaved, error) {
	a, err := c.configCall(ctx, sessionOp{op: "set", group: group}, frame{Set: set, Restart: restart})
	return backend.ConfigSaved{Saved: a.Saved, Restarted: a.Restarted, Values: a.Config}, err
}
