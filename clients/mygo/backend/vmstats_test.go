package backend

import (
	"encoding/json"
	"testing"
)

// A fleet frame of an older bridge has none of the newer numbers, and that is
// not the same as 0.
func TestFleetFrameOldAndNew(t *testing.T) {
	var old, now Event
	if err := json.Unmarshal([]byte(`{"t":"fleet","tok_s":3,"sessions":[{"group":"a","session":"","stats":{"cpu":0.5}}]}`), &old); err != nil {
		t.Fatal(err)
	}
	if s := old.Cards[0].Stats; old.Host != nil || s.VM != nil || s.Info != nil || s.CPU != 0.5 {
		t.Errorf("old frame: %+v", old)
	}
	if err := json.Unmarshal([]byte(`{"t":"fleet","host":{"groups":5,"running":3},"sessions":[{"group":"a","session":"","stats":{"vm":{"root":0.6,"root_total":9},"info":{"network":"wan","sudo":true}}}]}`), &now); err != nil {
		t.Fatal(err)
	}
	s := now.Cards[0].Stats
	if now.Host == nil || *now.Host != (HostStats{Groups: 5, Running: 3}) || s.VM == nil || *s.VM != (VMStats{Root: 0.6, RootTotal: 9}) ||
		s.Info == nil || *s.Info != (GroupStats{Network: "wan", Sudo: true}) {
		t.Errorf("new frame: %+v", now)
	}
}
