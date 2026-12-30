package mock

import (
	"time"

	"koto/clients/mygo/backend"
)

// stats is a session's live indicators, every field set as the bridge
// sends them: the limits are the account's, the same in every session;
// the VM's are -1 when it is stopped. Caller holds mu.
func (m *Mock) stats(group, session string, usage backend.Event) backend.Event {
	s := backend.Stats{TokSAll: 78, Ctx: usage.CtxPct / 100, Cache: 0.94,
		RL5h: 0.41, RL5hEnds: m.opt.Now().Add(72*time.Minute + 30*time.Second).Unix(), RL7d: 0.14,
		CPU: -1, Mem: -1, Space: -1}
	switch group {
	case "main":
		s.TokS, s.CPU, s.Mem, s.Space = 24, 0.12, 0.38, 0.72
	case "researcher":
		s.TokS, s.CPU, s.Mem, s.Space = 54, 0.87, 0.61, 0.33
	}
	if m.opt.HighUsage {
		s.RL5h, s.RL7d = 0.86, 0.82
		if s.Mem >= 0 {
			s.Mem = 0.96
		}
	}
	return backend.Event{T: backend.EvStats, Group: group, Session: session, Stats: &s}
}

var _ backend.StatsBackend = (*Mock)(nil)

// sessionStats is the EvStats of a session. Caller holds mu.
func (m *Mock) sessionStats(group, session string, sd *sessionData) backend.Event {
	ev := m.stats(group, session, sd.usage)
	if sd.stats != nil {
		ev.Stats = sd.stats
	}
	return ev
}

// WatchStats implements backend.StatsBackend.
func (m *Mock) WatchStats(refs []backend.SessionRef) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unwatch != nil {
		m.unwatch()
		m.unwatch = nil
	}
	if len(refs) == 0 {
		return
	}
	stop := make(chan struct{})
	m.unwatch = func() { close(stop) }
	send := func() { // holds mu
		ev := backend.Event{T: backend.EvFleet}
		for _, r := range refs {
			if sd := m.sess[key{r.Group, r.Session}]; sd != nil {
				s := *m.sessionStats(r.Group, r.Session, sd).Stats
				ev.TokS = s.TokSAll
				ev.Cards = append(ev.Cards, backend.SessionStats{SessionRef: r, Stats: s})
			}
		}
		for _, sd := range m.sess {
			for _, ch := range sd.subs {
				select {
				case ch <- ev:
				default:
				}
			}
		}
	}
	send()
	go m.everyStats(stop, send)
}

// everyStats runs send, with mu held, every StatsEvery until stop.
func (m *Mock) everyStats(stop <-chan struct{}, send func()) {
	if m.opt.StatsEvery <= 0 {
		return
	}
	t := time.NewTicker(m.opt.StatsEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		m.mu.Lock()
		select {
		case <-stop:
		default:
			send()
		}
		m.mu.Unlock()
	}
}

var _ backend.ChatStatsBackend = (*Mock)(nil)

// ShowStats implements backend.ChatStatsBackend: with StatsEvery the stats of
// the subscribed sessions come again and again while on.
func (m *Mock) ShowStats(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unshow != nil {
		m.unshow()
		m.unshow = nil
	}
	if !on || m.opt.StatsEvery <= 0 {
		return
	}
	stop := make(chan struct{})
	m.unshow = func() { close(stop) }
	send := func() { // holds mu
		for k, sd := range m.sess {
			for _, ch := range sd.subs {
				select {
				case ch <- m.sessionStats(k.group, k.session, sd):
				default:
				}
			}
		}
	}
	send()
	go m.everyStats(stop, send)
}
