package main

// recent.go gives the sidebar's session cards their title (the latest
// prompt) and age (the latest event), from the tail of each group's
// History, cached for recentTTL so a busy tree does not page every group
// on every change. A groups frame never waits for them: it goes out with what
// the cache has, and once more when that was old and something changed.

import (
	"context"
	"maps"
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
	gen    int            // counts the changes of m's titles and times

	loading sync.Mutex // one load at a time, the others then find its answers
}

// annotate fills Title and Last of groups' sessions from the cache and says
// which state of it that was.
func (r *recentCache) annotate(groups []groupOut) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for gi := range groups {
		info := r.m[groups[gi].Name].sessions
		for si := range groups[gi].Sessions {
			s := &groups[gi].Sessions[si]
			v := info[s.Name] // none: also a title from an earlier call goes
			s.Title, s.Last = v.title, v.last
		}
	}
	return r.gen
}

// load asks the daemon for what the cache lacks of these groups, or has too
// old, and returns the cache's state after that.
func (r *recentCache) load(ctx context.Context, api daemonAPI, groups []groupOut) int {
	r.loading.Lock()
	defer r.loading.Unlock()
	for _, g := range groups {
		if ctx.Err() != nil {
			break
		}
		r.get(ctx, api, g.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen
}

// forget drops the cached title of a session that was deleted or cleared: it
// must not have it when it is there again. The group's other sessions keep
// theirs, and the next load asks for all of them anew.
func (r *recentCache) forget(group, session string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.m[group]; ok {
		left := maps.Clone(e.sessions) // get's callers may still read the old one
		delete(left, normSession(session))
		r.m[group] = recentEntry{sessions: left}
		r.gen++
	}
	if r.forgot == nil {
		r.forgot = map[string]int{}
	}
	r.forgot[group]++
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
		if !maps.Equal(r.m[group].sessions, m) {
			r.gen++
		}
		r.m[group] = recentEntry{at: time.Now(), sessions: m}
	}
	r.mu.Unlock()
	return m
}
