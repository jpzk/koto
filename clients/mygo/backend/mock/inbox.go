package mock

import (
	"context"
	"errors"
	"slices"

	"koto/clients/mygo/backend"
)

var _ backend.InboxBackend = (*Mock)(nil)

func (m *Mock) inboxFixtures() []backend.InboxItem {
	now := float64(m.opt.Now().Unix())
	return []backend.InboxItem{
		{Kind: "approval", ID: "ap1", Group: "main", Session: "triage", Title: "bash",
			Body: "rm -rf /workspace/.cache/old-builds", TS: now - 300, Deadline: now + 510, Input: `{"command":"rm -rf /workspace/.cache/old-builds","description":"free the disk"}`},
		{Kind: "ask", ID: "ask1", Group: "researcher", Session: "btc-signal", Title: "which environment?",
			Options: []string{"staging", "production"}, TS: now - 90},
		{Kind: "note", ID: "n1", Group: "builder", Title: "build broken", Body: "main red since 14:02",
			Severity: "high", TS: now - 600, Source: "guest"},
	}
}

// inboxEvent is the current inbox as an event; caller holds mu.
func (m *Mock) inboxEvent() backend.Event {
	return backend.Event{T: backend.EvInbox, Items: slices.Clone(m.inbox)}
}

// InboxAct implements backend.InboxBackend: an answered or dismissed item
// leaves the inbox, and every subscriber gets the new snapshot.
func (m *Mock) InboxAct(ctx context.Context, a backend.InboxAct) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := append(slices.Clone(a.IDs), a.ID)
	n := len(m.inbox)
	m.inbox = slices.DeleteFunc(m.inbox, func(it backend.InboxItem) bool {
		return it.Kind == a.Kind && slices.Contains(ids, it.ID)
	})
	if len(m.inbox) == n {
		return errors.New("mock: no such inbox item")
	}
	ev := m.inboxEvent()
	for _, sd := range m.sess {
		for _, ch := range sd.subs {
			select {
			case ch <- ev:
			default:
			}
		}
	}
	return nil
}
