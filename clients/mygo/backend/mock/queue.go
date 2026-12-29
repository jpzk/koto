package mock

import (
	"context"
	"errors"
	"slices"

	"koto/clients/mygo/backend"
)

// queue.go: what waits while a turn runs, as the daemon keeps it. A prompt
// that starts is announced as starting, then its msg names it, then the list
// comes without it.

var _ backend.QueueBackend = (*Mock)(nil)

// waiting is a queued prompt and what is needed to run it.
type waiting struct {
	backend.Queued
	img *backend.Image
}

func (m *Mock) queueEvent(group, session string, sd *sessionData) backend.Event {
	ev := backend.Event{T: backend.EvQueue, Group: group, Session: session}
	for _, w := range sd.queue {
		ev.Queue = append(ev.Queue, w.Queued)
	}
	return ev
}

// enqueue adds a prompt behind the others. Caller holds mu.
func (m *Mock) enqueue(sd *sessionData, group, session, text string, img *backend.Image) {
	sd.queue = append(sd.queue, waiting{backend.Queued{ID: "q" + m.id(), Text: text, Bytes: int64(len(text)),
		TS: m.ts(0), Image: img != nil, By: "you"}, img})
	m.publish(sd, m.queueEvent(group, session, sd))
}

// next starts the head of the queue, if any. Caller holds mu; no turn runs.
func (m *Mock) next(sd *sessionData, group, session string) {
	if len(sd.queue) == 0 {
		return
	}
	sd.queue[0].Starting = true
	m.publish(sd, m.queueEvent(group, session, sd))
	w := sd.queue[0]
	sd.queue = slices.Clone(sd.queue[1:])
	m.start(sd, group, session, w.Text, w.img, w.ID)
	m.publish(sd, m.queueEvent(group, session, sd))
}

// SendNow implements backend.QueueBackend.
func (m *Mock) SendNow(ctx context.Context, group, session string, q backend.Queued) error {
	if m.opt.OnSendNow != nil {
		if err := m.opt.OnSendNow(group, session, q); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sd, err := m.lookup(group, session)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(sd.queue, func(w waiting) bool { return w.ID == q.ID })
	if i < 0 {
		return errors.New("mock: no such queued prompt")
	}
	w := sd.queue[i]
	w.Steer = true
	sd.queue = slices.Insert(slices.Delete(slices.Clone(sd.queue), i, i+1), 0, w)
	m.publish(sd, m.queueEvent(group, session, sd))
	m.interrupt(sd)
	return nil
}
