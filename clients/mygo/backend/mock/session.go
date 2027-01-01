package mock

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"koto/clients/mygo/backend"
)

var _ backend.SessionBackend = (*Mock)(nil)

func (m *Mock) onSession(op, group, session string) error {
	if m.opt.OnSession == nil {
		return nil
	}
	return m.opt.OnSession(op, group, session)
}

func (m *Mock) groupAt(name string) *backend.Group {
	for i := range m.groups {
		if m.groups[i].Name == name {
			return &m.groups[i]
		}
	}
	return nil
}

// CreateSession implements backend.SessionBackend.
func (m *Mock) CreateSession(_ context.Context, group, session string) (backend.Created, error) {
	if err := m.onSession("create", group, session); err != nil {
		return backend.Created{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	g := m.groupAt(group)
	if g == nil {
		return backend.Created{}, fmt.Errorf("no group %s", group)
	}
	if _, err := m.lookup(group, session); err == nil {
		return backend.Created{}, fmt.Errorf("%s already has a session %s", group, session)
	}
	m.add(g, backend.Session{Name: session, Mode: g.NewMode}, 0, 0, 0)
	m.sendGroups()
	return backend.Created{Mode: g.NewMode}, nil
}

// DeleteSession implements backend.SessionBackend, with the bridge's
// refusals as far as the mock has the state for them.
func (m *Mock) DeleteSession(_ context.Context, group, session string, force bool) error {
	if err := m.onSession("delete", group, session); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if session == "" || session == "-" || session == "default" || strings.HasPrefix(session, "goal-") || group == "main" {
		return errors.New("refused")
	}
	sd, err := m.lookup(group, session)
	if err != nil {
		return err
	}
	if sd.turn == backend.TurnRunning && !force {
		return backend.ErrBusy{Why: "still in use: its turn is running"}
	}
	g := m.groupAt(group)
	g.Sessions = slices.DeleteFunc(g.Sessions, func(s backend.Session) bool { return s.Name == session })
	m.sendGroups()
	delete(m.sess, key{group, session})
	return nil
}

// ClearSession implements backend.SessionBackend.
func (m *Mock) ClearSession(_ context.Context, group, session string) error {
	if err := m.onSession("clear", group, session); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.HasPrefix(session, "goal-") {
		return errors.New("refused")
	}
	sd, err := m.lookup(group, session)
	if err != nil {
		return err
	}
	if sd.turn == backend.TurnRunning {
		return errors.New("still in use: its turn is running")
	}
	sd.log, sd.stats = nil, nil
	sd.usage = backend.Event{T: backend.EvUsage, Group: group, Session: session}
	g := m.groupAt(group)
	for i := range g.Sessions {
		if s := &g.Sessions[i]; s.Name == session {
			s.Title, s.Last, s.Unread = "", 0, 0
		}
	}
	m.sendGroups()
	return nil
}

var _ backend.ModeBackend = (*Mock)(nil)

// SetSessionMode implements backend.ModeBackend, with the bridge's refusals.
func (m *Mock) SetSessionMode(_ context.Context, group, session, mode string) (backend.Created, error) {
	if err := m.onSession("mode "+mode, group, session); err != nil {
		return backend.Created{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	g := m.groupAt(group)
	if g == nil || strings.HasPrefix(session, "goal-") || !slices.Contains(g.Modes, mode) {
		return backend.Created{}, errors.New("refused")
	}
	i := slices.IndexFunc(g.Sessions, func(s backend.Session) bool { return s.Name == session })
	if i < 0 {
		return backend.Created{}, fmt.Errorf("%s has no session %s", group, session)
	}
	if g.Sessions[i].Mode = mode; mode == "yolo" {
		g.Sessions[i].Mode = ""
	}
	g.Sessions[i].Pending = 0
	m.sendGroups()
	return backend.Created{Mode: mode}, nil
}

// sendGroups sends the list to every subscriber. Caller holds mu.
func (m *Mock) sendGroups() {
	ev := backend.Event{T: backend.EvGroups, Groups: cloneGroups(m.groups)}
	for _, sd := range m.sess {
		for _, ch := range sd.subs {
			select {
			case ch <- ev:
			default:
			}
		}
	}
}
