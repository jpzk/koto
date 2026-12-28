package mock

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"koto/clients/mygo/backend"
)

var _ backend.ConfigBackend = (*Mock)(nil)

// config is group g's configuration. Caller holds mu.
func (m *Mock) config(g *backend.Group) map[string]string {
	if c := m.conf[g.Name]; c != nil {
		return c
	}
	p := "claudesdk"
	if strings.HasPrefix(g.Model, "gpt-") {
		p = "openai"
	}
	c := map[string]string{"provider": p, "model": g.Model, "effort": g.Effort, "network": "wan", "size": "small",
		"root": "no", "autostart": "no", "kvm": "no", "ports": "", "allow": ""}
	if m.conf == nil {
		m.conf = map[string]map[string]string{}
	}
	m.conf[g.Name] = c
	return c
}

// GroupConfig implements backend.ConfigBackend.
func (m *Mock) GroupConfig(_ context.Context, group string) (backend.GroupConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g := m.groupAt(group)
	if g == nil {
		return backend.GroupConfig{}, fmt.Errorf("no group %s", group)
	}
	return backend.GroupConfig{Values: maps.Clone(m.config(g)), Providers: []string{"claudesdk", "openai"}}, nil
}

// Models implements backend.ConfigBackend.
func (m *Mock) Models(_ context.Context, _, provider string) ([]backend.Model, error) {
	switch provider {
	case "claudesdk":
		return []backend.Model{{ID: "claude-opus-5", Name: "Claude Opus 5"}, {ID: "claude-sonnet-5", Name: "Claude Sonnet 5"}}, nil
	case "openai":
		return []backend.Model{{ID: "gpt-5.5", Name: "GPT-5.5"}}, nil
	}
	return nil, errors.New("no login for " + provider)
}

// SetGroupConfig implements backend.ConfigBackend.
func (m *Mock) SetGroupConfig(_ context.Context, group string, set map[string]string, restart bool) (backend.ConfigSaved, error) {
	if m.opt.OnConfig != nil {
		if err := m.opt.OnConfig(group, maps.Clone(set), restart); err != nil {
			return backend.ConfigSaved{}, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	g := m.groupAt(group)
	if g == nil {
		return backend.ConfigSaved{}, fmt.Errorf("no group %s", group)
	}
	c := m.config(g)
	maps.Copy(c, set)
	g.Model, g.Effort = c["model"], c["effort"]
	g.Running = g.Running || restart
	m.sendGroups()
	return backend.ConfigSaved{Saved: len(set) > 0, Restarted: restart, Values: maps.Clone(c)}, nil
}
