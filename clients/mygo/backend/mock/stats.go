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
		s.VM = vm(4, 1.5, 4, 17.3, 24, 1.3, 3.9, 0.4)
	case "researcher":
		s.TokS, s.CPU, s.Mem, s.Space = 54, 0.87, 0.61, 0.33
		s.VM = vm(2, 1.2, 2, 2.6, 8, 3.3, 3.9, 0)
	case "codex":
		s.TokS, s.CPU, s.Mem, s.Space = 31, 0.44, 0.83, 0.52
		s.VM = vm(2, 3.3, 4, 8.3, 16, 2.1, 3.9, 0.05)
	case "infrastructure-nightly-sweeps":
		s.TokS, s.CPU, s.Mem, s.Space = 7, 0.03, 0.29, 0.96
		s.VM = vm(1, 0.6, 2, 23, 24, 3.8, 3.9, 1.2)
	default: // stopped: only what the host knows
		s.TokS, s.VM = 0, &backend.VMStats{Alloc: gb(2.2)}
	}
	s.Info = m.info(group)
	if m.opt.Layout { // it has two more groups
		s.TokSAll += 31 + 7
	}
	if m.opt.HighUsage {
		s.RL5h, s.RL7d = 0.86, 0.82
		if s.Mem >= 0 {
			s.Mem = 0.96
		}
	}
	return backend.Event{T: backend.EvStats, Group: group, Session: session, Stats: &s}
}

func gb(n float64) int64 { return int64(n * (1 << 30)) }

// vm is a running VM's sizes, in GB, with a disk that grows by grow an hour.
func vm(cpus int, mem, memOf, disk, diskOf, root, rootOf, grow float64) *backend.VMStats {
	return &backend.VMStats{VCPUs: cpus, MemUsed: gb(mem), MemTotal: gb(memOf), DiskUsed: gb(disk), DiskTotal: gb(diskOf),
		Root: root / rootOf, RootUsed: gb(root), RootTotal: gb(rootOf), Growth: gb(grow), GrowthSpan: 600,
		Alloc: gb(disk + 1.8), RSS: gb(memOf)}
}

// info is the setup of a group. Caller holds mu.
func (m *Mock) info(group string) *backend.GroupStats {
	for _, g := range m.groups {
		if g.Name == group {
			s := &backend.GroupStats{Running: g.Running, Provider: "claudesdk", Network: "wan", Allow: 3}
			if group == "main" {
				s.Allow, s.Sudo = 0, true
			}
			return s
		}
	}
	return nil
}

// host is the machine under the groups. Caller holds mu.
func (m *Mock) host() *backend.HostStats {
	h := &backend.HostStats{DiskFree: gb(210), DiskTotal: gb(500), MemCap: gb(32), Groups: len(m.groups)}
	for _, g := range m.groups {
		if g.Running {
			h.Running++
			h.MemCommitted += gb(4)
		}
	}
	return h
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
		ev := backend.Event{T: backend.EvFleet, Host: m.host()}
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
