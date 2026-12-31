package main

// recent.go gives the sidebar's session cards their title (the latest
// prompt) and age (the latest event), from the tail of each group's
// History, cached for recentTTL so a busy tree does not page every group
// on every change.

import (
	"context"
	"strings"
	"sync"
	"time"

	"koto-protocol/pb"
)

const recentTTL = 15 * time.Second

type recentInfo struct {
	title string
	last  float64
}

type recentEntry struct {
	at       time.Time
	sessions map[string]recentInfo
}

type recentCache struct {
	mu     sync.Mutex
	m      map[string]recentEntry
	forgot map[string]int // how often forget was called: a page from before it is not kept
}

// annotate fills Title and Last of groups' sessions.
func (r *recentCache) annotate(ctx context.Context, api daemonAPI, groups []groupOut) {
	for gi := range groups {
		info := r.get(ctx, api, groups[gi].Name)
		for si := range groups[gi].Sessions {
			s := &groups[gi].Sessions[si]
			if v, ok := info[s.Name]; ok {
				s.Title, s.Last = v.title, v.last
			}
		}
	}
}

// forget drops a group's cached titles: one of its sessions was deleted or
// cleared, and must not have its old title when it is there again.
func (r *recentCache) forget(group string) {
	r.mu.Lock()
	delete(r.m, group)
	if r.forgot == nil {
		r.forgot = map[string]int{}
	}
	r.forgot[group]++
	r.mu.Unlock()
}

func (r *recentCache) get(ctx context.Context, api daemonAPI, group string) map[string]recentInfo {
	r.mu.Lock()
	if r.m == nil {
		r.m = map[string]recentEntry{}
	}
	e, ok := r.m[group]
	forgot := r.forgot[group]
	r.mu.Unlock()
	if ok && time.Since(e.at) < recentTTL {
		return e.sessions
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	h, err := api.History(ctx, &pb.HistoryReq{Group: group, Limit: 300})
	if err != nil || !h.GetOk() {
		return e.sessions // the stale answer beats none
	}
	m := map[string]recentInfo{}
	for _, ev := range h.GetEvents() {
		s := normSession(ev.GetSession())
		v := m[s]
		if ts := ev.GetTs(); ts > v.last {
			v.last = ts
		}
		if ev.GetEvent() == "prompt" {
			if t := strings.TrimSpace(ev.GetMsg()); t != "" {
				if len(t) > 300 {
					t = t[:300]
				}
				v.title = t
			}
		}
		m[s] = v
	}
	r.mu.Lock()
	if r.forgot[group] == forgot {
		r.m[group] = recentEntry{at: time.Now(), sessions: m}
	}
	r.mu.Unlock()
	return m
}
