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
