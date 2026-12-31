package main

// turns.go: which sessions of a group are in a turn. The daemon's activity
// frame names the session only while exactly one turn runs, and History
// leaves the ends of turns out, so the activity hub also follows the
// "prompt" and "turn_end" events of its streams. Used to refuse a
// delete or a clear.

import "koto-protocol/pb"

type turnState int

const (
	turnIdle turnState = iota
	turnRuns
	turnUnknown // the group works, and nothing says on which session
)

// groupTurns is what one group's stream told since it was opened.
type groupTurns struct {
	up    bool            // the stream stands
	phase string          // the group's phase; "" is idle: no turn runs
	open  map[string]bool // sessions seen in a turn
	all   bool            // open is complete: nothing started before we looked
	alone bool            // the last activity named the session that runs alone
}

// turnReset starts over: the stream opened (up) or dropped.
func (h *activityHub) turnReset(g string, up bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turns[g] = &groupTurns{up: up, open: map[string]bool{}}
}

func (h *activityHub) turnEvent(g string, ev *pb.Event) {
	if ev.GetHistorical() {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.turns[g]
	if t == nil {
		return
	}
	s := normSession(ev.GetSession())
	switch ev.GetEvent() {
	case "prompt":
		t.open[s] = true
	case "turn_end":
		delete(t.open, s)
	case "activity":
		t.phase, t.alone = ev.GetName(), s != ""
		switch {
		case t.phase == "":
			t.open, t.all = map[string]bool{}, true
		case s != "": // exactly this one runs
			t.open, t.all = map[string]bool{s: true}, true
		}
	}
}

// turnOf says whether session's turn runs. Without a standing stream, or if
// turns ran before it opened, a working group is turnUnknown.
func (h *wsHandler) turnOf(group, session string) turnState {
	if h.activity == nil {
		return turnUnknown
	}
	h.activity.mu.Lock()
	defer h.activity.mu.Unlock()
	t := h.activity.turns[group]
	switch {
	case t == nil || !t.up:
		return turnUnknown
	case t.phase == "":
		return turnIdle // a late prompt line cannot hold a session
	case t.open[session]:
		return turnRuns
	case !t.all:
		return turnUnknown
	case session == "" && !t.alone && len(t.open) < 2:
		// No name is the default session alone, or several: with fewer than
		// two seen, one that is not known yet may be this one.
		return turnUnknown
	}
	return turnIdle
}
