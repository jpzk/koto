package mock

import (
	"context"
	"errors"
	"fmt"

	"koto/clients/mygo/backend"
)

var _ backend.PinBackend = (*Mock)(nil)

// PinGroup implements backend.PinBackend.
func (m *Mock) PinGroup(_ context.Context, group string, on bool) error {
	return m.pin(group, "", on, func(g *backend.Group) *int64 { return &g.Pin })
}

// PinSession implements backend.PinBackend.
func (m *Mock) PinSession(_ context.Context, group, session string, on bool) error {
	return m.pin(group, session, on, func(g *backend.Group) *int64 {
		for i := range g.Sessions {
			if g.Sessions[i].Name == session && !g.Sessions[i].Gone {
				return &g.Sessions[i].Pin
			}
		}
		return nil
	})
}

func (m *Mock) pin(group, session string, on bool, at func(*backend.Group) *int64) error {
	if m.opt.OnPin != nil {
		if err := m.opt.OnPin(group, session, on); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.opt.NoPins {
		return errors.New("this daemon is too old to keep pins")
	}
	g := m.groupAt(group)
	if g == nil {
		return fmt.Errorf("no group %s", group)
	}
	p := at(g)
	switch {
	case p == nil:
		return fmt.Errorf("no such session %s in %s", session, group)
	case !on:
		*p = 0
	case *p == 0:
		last := int64(0)
		for _, g := range m.groups {
			last = max(last, g.Pin)
			for _, s := range g.Sessions {
				last = max(last, s.Pin)
			}
		}
		*p = last + 1
	}
	m.sendGroups()
	return nil
}
