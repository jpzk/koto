package main

// stats.go feeds the UI's live indicators, as koto-tui shows them:
//
//	activity  {group, session, phase, detail, since}  a group's phase
//	          (llm, stream, work, retry, boot, ...; "" = idle), pushed on
//	          every change for every group, so the tree can mark busy ones
//	stats     {group, session, stats:{...}}           every statsEvery for
//	          the subscribed session: tok/s, ctx, cache, 5h/7d rate limits,
//	          the group VM's cpu/mem/space

import (
	"context"
	"log"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc"
	"koto-protocol/pb"
)

const statsEvery = 3 * time.Second

// resourcesAPI is the daemon call behind the cpu/mem/space chips;
// pb.KotoClient has it.
type resourcesAPI interface {
	Resources(ctx context.Context, in *pb.ResourcesReq, opts ...grpc.CallOption) (*pb.ResourcesResp, error)
}

type activityFrame struct {
	T       string  `json:"t"`
	Group   string  `json:"group"`
	Session string  `json:"session"`
	Phase   string  `json:"phase"`
	Detail  string  `json:"detail,omitempty"`
	Since   float64 `json:"since,omitempty"`
}

// statsOut is one session's indicators. -1 means unknown (no sample yet,
// VM stopped): the UI leaves that chip out rather than show a fake 0.
type statsOut struct {
	TokS     float64 `json:"tok_s"`
	TokSAll  float64 `json:"tok_s_all"`
	Ctx      float64 `json:"ctx"`
	Cache    float64 `json:"cache"`
	RL5h     float64 `json:"rl_5h"`
	RL5hEnds int64   `json:"rl_5h_reset"`
	RL7d     float64 `json:"rl_7d"`
	CPU      float64 `json:"cpu"`
	Mem      float64 `json:"mem"`
	Space    float64 `json:"space"`
}

type statsFrame struct {
	T       string   `json:"t"`
	Group   string   `json:"group"`
	Session string   `json:"session"`
	Stats   statsOut `json:"stats"`
}

// activityHub follows every group's activity with one SubscribeGroup
// stream per group, shared by all sockets.
type activityHub struct {
	api      daemonAPI
	mu       sync.Mutex
	watching map[string]bool
	cur      map[string]activityFrame
	turns    map[string]*groupTurns // turns.go
	subs     map[chan activityFrame]struct{}
}

func newActivityHub(api daemonAPI) *activityHub {
	return &activityHub{api: api, watching: map[string]bool{}, cur: map[string]activityFrame{}, turns: map[string]*groupTurns{},
		subs: map[chan activityFrame]struct{}{}}
}

// ensure starts following groups not followed yet.
func (h *activityHub) ensure(groups []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range groups {
		if !h.watching[g] {
			h.watching[g] = true
			go h.follow(g)
		}
	}
}

func (h *activityHub) follow(g string) {
	wait := time.Second
	for {
		st, err := h.api.SubscribeGroup(context.Background(), &pb.SubscribeReq{Group: g})
		if err == nil {
			wait = time.Second
			// Headers come once the subscriber is registered (conn.sub).
			if _, err := st.Header(); err == nil {
				h.turnReset(g, true)
			}
			for {
				ev, err := st.Recv()
				if err != nil {
					break
				}
				h.turnEvent(g, ev)
				if ev.GetEvent() != "activity" || ev.GetHistorical() {
					continue
				}
				h.set(activityFrame{T: "activity", Group: g, Session: normSession(ev.GetSession()),
					Phase: ev.GetName(), Detail: ev.GetText(), Since: ev.GetTs()})
			}
		} else {
			log.Printf("activity %s: %v", g, err)
		}
		// The stream dropped (daemon restart, group gone): it was idle as
		// far as anyone can tell until it comes back.
		h.turnReset(g, false)
		h.set(activityFrame{T: "activity", Group: g})
		time.Sleep(wait)
		if wait < 30*time.Second {
			wait *= 2
		}
	}
}

func (h *activityHub) set(f activityFrame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old, ok := h.cur[f.Group]; ok && old == f || !ok && f.Phase == "" {
		return
	}
	if f.Phase == "" {
		delete(h.cur, f.Group)
	} else {
		h.cur[f.Group] = f
	}
	for ch := range h.subs {
		select {
		case ch <- f:
		default: // a slow socket misses a beat; the next change catches up
		}
	}
}

// sub returns the current phases and a channel of changes.
func (h *activityHub) sub() ([]activityFrame, chan activityFrame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan activityFrame, 64)
	h.subs[ch] = struct{}{}
	now := make([]activityFrame, 0, len(h.cur))
	for _, f := range h.cur {
		now = append(now, f)
	}
	return now, ch
}

func (h *activityHub) unsub(ch chan activityFrame) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

// startActivity pushes the hub's phases to this socket. Started by the
// first list, with the tree.
func (c *conn) startActivity() {
	h := c.h.activity
	if h == nil {
		return
	}
	now, ch := h.sub()
	for _, f := range now {
		_ = c.send(f)
	}
	go func() {
		defer h.unsub(ch)
		for {
			select {
			case <-c.ctx.Done():
				return
			case f := <-ch:
				if c.send(f) != nil {
					return
				}
			}
		}
	}()
}

// statsLoop sends the subscribed session's stats now and every statsEvery
// until ctx (the subscription) ends.
func (c *conn) statsLoop(ctx context.Context, group, session string) {
	t := time.NewTicker(statsEvery)
	defer t.Stop()
	for {
		if f, ok := c.stats(ctx, group, session); ok {
			if c.send(f) != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *conn) stats(ctx context.Context, group, session string) (statsFrame, bool) {
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	s := statsOut{Ctx: -1, Cache: -1, RL5h: -1, RL7d: -1, CPU: -1, Mem: -1, Space: -1}
	model := ""
	if l, err := c.h.api.List(ctx, &pb.ListReq{}); err == nil && l.GetOk() {
		for n, gi := range l.GetGroups() {
			s.TokSAll += gi.GetTokPerSec()
			if n == group {
				s.TokS, model = gi.GetTokPerSec(), gi.GetModel()
			}
		}
	} else if ctx.Err() != nil {
		return statsFrame{}, false
	}
	if r, err := c.h.api.Metrics(ctx, &pb.MetricsReq{Group: group, Session: session}); err == nil && r.GetOk() {
		if m := r.GetMetric(); m != nil {
			mm := m.AsMap()
			if u, ok := usageFromMetric(group, session, model, mm); ok {
				s.Ctx = u.CtxPct / 100
			}
			s.Cache = cacheHit(mm)
		}
		if g := r.GetGlobalMetric(); g != nil {
			gm := g.AsMap()
			s.RL5h = rlFloat(gm, "anthropic-ratelimit-unified-5h-utilization")
			s.RL7d = rlFloat(gm, "anthropic-ratelimit-unified-7d-utilization")
			if v := rlFloat(gm, "anthropic-ratelimit-unified-5h-reset"); v > 0 {
				s.RL5hEnds = int64(v)
			}
		}
	}
	if ra, ok := c.h.api.(resourcesAPI); ok {
		if r, err := ra.Resources(ctx, &pb.ResourcesReq{}); err == nil && r.GetOk() {
			for _, g := range r.GetGroups() {
				if g.GetGroup() == group {
					s.CPU, s.Mem, s.Space = vmUsage(g)
				}
			}
		}
	}
	return statsFrame{T: "stats", Group: group, Session: session, Stats: s}, true
}

// vmUsage is the TUI's cpu/mem/space: cpu over the whole vcpu allotment,
// the guest's own memory and filesystem fill (df's used/(used+avail)), or
// -1 when the guest cannot say (stopped VM).
func vmUsage(g *pb.GroupResources) (cpu, mem, space float64) {
	cpu, mem, space = -1, -1, -1
	if v := g.GetVcpus(); v > 0 {
		cpu = g.GetCpuPct() / 100 / float64(v)
	}
	if t, a := g.GetGuestMemTotalBytes(), g.GetGuestMemAvailBytes(); t > 0 && a >= 0 && a <= t {
		mem = float64(t-a) / float64(t)
	}
	if g.GetGuestDiskTotalBytes() > 0 {
		if den := g.GetGuestDiskUsedBytes() + g.GetGuestDiskAvailBytes(); den > 0 {
			space = float64(g.GetGuestDiskUsedBytes()) / float64(den)
		}
	} else if d := g.GetDeclaredBytes(); d > 0 {
		space = float64(g.GetAllocBytes()) / float64(d)
	}
	return
}

// cacheHit is cache_read / all input of the last call, -1 without one.
func cacheHit(m map[string]any) float64 {
	u, _ := m["usage"].(map[string]any)
	read := float64(num(u["cache_read_input_tokens"]))
	den := float64(num(u["input_tokens"])) + read + float64(num(u["cache_creation_input_tokens"]))
	if den <= 0 {
		return -1
	}
	return read / den
}

// rlFloat reads a rate-limit header the daemon mirrors as a string or
// number; -1 when missing.
func rlFloat(m map[string]any, key string) float64 {
	rl, _ := m["ratelimit"].(map[string]any)
	switch v := rl[key].(type) {
	case float64:
		return v
	case string:
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return -1
}
