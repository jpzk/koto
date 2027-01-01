package main

// stats.go feeds the UI's live indicators, as koto-tui shows them:
//
//	activity  {group, session, phase, detail, since}  a group's phase
//	          (llm, stream, work, retry, boot, ...; "" = idle), pushed on
//	          every change for every group, so the tree can mark busy ones
//	stats     {group, session, stats:{...}}           every statsEvery for
//	          the subscribed session: tok/s, ctx, cache, 5h/7d rate limits,
//	          the group VM's cpu/mem/space, its sizes (vm) and the group's
//	          setup (info), vmstats.go; not between stats_hold
//	          and stats_live, while the client does not show the chat
//	fleet     {tok_s, host, sessions:[{group, session, stats}]}  every statsEvery
//	          while the client's Stats view is open (stats_watch {refs}): all
//	          its cards in one message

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
	// Not there: this daemon's answer did not have them.
	VM   *vmOut   `json:"vm,omitempty"`
	Info *infoOut `json:"info,omitempty"`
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

// fleetCache is the daemon's last List and Resources answer. Both are fleet
// wide, so every session's stats, on every socket, come out of the same one:
// one call of each per tick, however many cards are shown.
type fleetCache struct {
	mu   sync.Mutex // held over the calls: who comes meanwhile takes their answer
	done time.Time  // when that came
	fleet
}

type fleet struct {
	at     time.Time // when it was asked for
	groups map[string]*pb.GroupInfo
	vms    map[string]*pb.GroupResources
	host   *hostOut // nil: Resources did not answer
	tokS   float64  // all groups' output tokens/s
}

// fleetFor is how long an answer serves: a bit under a tick, so that a loop
// never gets its own previous one.
const fleetFor = statsEvery - 500*time.Millisecond

// fleetNow is the fleet as of now, at most fleetFor old. false: the daemon
// did not answer, and there is nothing to send. An old or made-up number
// would look live.
func (h *wsHandler) fleetNow(ctx context.Context) (fleet, bool) {
	came, f := time.Now(), &h.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.done.Before(came) && time.Since(f.at) >= fleetFor {
		at := time.Now()
		l, err := h.api.List(ctx, &pb.ListReq{})
		if err != nil || !l.GetOk() {
			return fleet{}, false
		}
		f.at, f.groups, f.vms, f.host, f.tokS = at, l.GetGroups(), map[string]*pb.GroupResources{}, nil, 0
		for _, gi := range f.groups {
			f.tokS += gi.GetTokPerSec()
		}
		if ra, ok := h.api.(resourcesAPI); ok {
			if r, err := ra.Resources(ctx, &pb.ResourcesReq{}); err == nil && r.GetOk() {
				for _, g := range r.GetGroups() {
					f.vms[g.GetGroup()] = g
				}
				f.host = hostStats(r.GetHost())
			}
		}
		f.done = time.Now()
	}
	return f.fleet, true // its maps are never written again
}

// everyTick runs send now and every statsEvery until ctx ends or it fails.
func everyTick(ctx context.Context, send func() error) {
	t := time.NewTicker(statsEvery)
	defer t.Stop()
	for send() == nil {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// statsLoop sends the subscribed session's stats until ctx (the
// subscription) ends.
func (c *conn) statsLoop(ctx context.Context, group, session string) {
	everyTick(ctx, func() error {
		rc, cancel := context.WithTimeout(ctx, rpcTimeout)
		defer cancel()
		fl, ok := c.h.fleetNow(rc)
		if !ok {
			return ctx.Err()
		}
		s := c.stats(rc, fl, group, session)
		if rc.Err() != nil { // closed meanwhile, or so slow that it is old: skip the tick
			return ctx.Err()
		}
		return c.send(statsFrame{T: "stats", Group: group, Session: session, Stats: s})
	})
}

// startStats sends the stats of a new subscription until sub ends, unless
// the client holds them.
func (c *conn) startStats(sub context.Context, group, session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.statsCan != nil {
		c.statsCan()
		c.statsCan = nil
	}
	c.statsRun = func() {
		ctx, cancel := context.WithCancel(sub)
		c.statsCan = cancel
		go c.statsLoop(ctx, group, session)
	}
	if !c.statsHeld {
		c.statsRun()
	}
}

// holdStats stops asking the daemon for the subscribed session's stats while
// the client does not show its chat (stats_hold), and goes on with a new one
// at once (stats_live). A client from before it never holds.
func (c *conn) holdStats(hold bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if hold == c.statsHeld {
		return
	}
	c.statsHeld = hold
	if c.statsCan != nil {
		c.statsCan()
		c.statsCan = nil
	}
	if !hold && c.statsRun != nil {
		c.statsRun()
	}
}

// maxWatched bounds the sessions of a stats_watch: each costs one Metrics
// call per tick.
const maxWatched = 32

// refIn names a session in a client frame.
type refIn struct {
	Group   string `json:"group"`
	Session string `json:"session"`
}

type sessionStats struct {
	Group   string   `json:"group"`
	Session string   `json:"session"`
	Stats   statsOut `json:"stats"`
}

type fleetFrame struct {
	T        string         `json:"t"`
	TokS     float64        `json:"tok_s"` // all groups' output tokens/s
	Host     *hostOut       `json:"host,omitempty"`
	Sessions []sessionStats `json:"sessions"`
}

// watchStats sends one fleet frame per tick with the stats of refs, the
// cards of the open Stats view, until the next stats_watch. One without refs
// is the view closing. Sessions of groups the daemon does not know are left
// out.
func (c *conn) watchStats(refs []refIn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.watchCan != nil {
		c.watchCan()
		c.watchCan = nil
	}
	if len(refs) == 0 {
		return
	}
	refs = refs[:min(len(refs), maxWatched)]
	ctx, cancel := context.WithCancel(c.ctx)
	c.watchCan = cancel
	go everyTick(ctx, func() error {
		rc, cancel := context.WithTimeout(ctx, rpcTimeout)
		defer cancel()
		fl, ok := c.h.fleetNow(rc)
		if !ok {
			return ctx.Err()
		}
		out := fleetFrame{T: "fleet", TokS: fl.tokS, Host: fl.host, Sessions: []sessionStats{}}
		for _, r := range refs {
			if fl.groups[r.Group] != nil && rc.Err() == nil {
				s := normSession(r.Session)
				out.Sessions = append(out.Sessions, sessionStats{r.Group, s, c.stats(rc, fl, r.Group, s)})
			}
		}
		if rc.Err() != nil { // closed meanwhile, or so slow that it is old: skip the tick
			return ctx.Err()
		}
		return c.send(out)
	})
}

// stats is a session's indicators: its group's part of fl, and what only
// Metrics knows of the session itself.
func (c *conn) stats(ctx context.Context, fl fleet, group, session string) statsOut {
	gi := fl.groups[group]
	s := statsOut{TokS: gi.GetTokPerSec(), TokSAll: fl.tokS, Ctx: -1, Cache: -1, RL5h: -1, RL7d: -1, CPU: -1, Mem: -1, Space: -1, Info: groupInfo(gi)}
	if r, err := c.h.api.Metrics(ctx, &pb.MetricsReq{Group: group, Session: session}); err == nil && r.GetOk() {
		if m := r.GetMetric(); m != nil {
			mm := m.AsMap()
			if u, ok := usageFromMetric(group, session, gi.GetModel(), mm); ok {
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
	if vm := fl.vms[group]; vm != nil {
		s.CPU, s.Mem, s.Space = vmUsage(vm)
		s.VM = vmSizes(vm)
	}
	return s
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
