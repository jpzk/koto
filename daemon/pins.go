package main

// pins.go: the groups and sessions the operator keeps at the top of the
// lists (rpc Pin, #298, #303). They are the daemon's, so every client shows
// the same ones. groups/<g>/.cs/pins.json, on the host only, is written in one
// rename and goes with the group. A pin's number is its place in the order of
// pinning over the whole daemon.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"koto-protocol/pb"
)

const (
	pinSessionsMax = 64      // pinned sessions of one group
	pinFileMax     = 1 << 14 // bytes; 64 names of 32 letters are far below
	pinOrderMax    = 1 << 53 // a client may read the number as a double
)

// groupPins is pins.json. The zero value: nothing is pinned.
type groupPins struct {
	Group    int64            `json:"group,omitempty"`
	Sessions map[string]int64 `json:"sessions,omitempty"` // "" = the default session
}

// pinMu serializes every read-change-write. sessRegMu and groupsLock are
// taken inside it, never the other way round.
var pinMu sync.Mutex

func pinPath(g string) string { return filepath.Join(vol(g), ".cs", "pins.json") }

// readPins is what the file says about sessions that exist. A file that
// cannot be read counts as no pins; the next Pin writes a good one.
func readPins(g string) groupPins {
	var p groupPins
	path := pinPath(g)
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() || fi.Size() > pinFileMax {
		return groupPins{}
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &p) != nil {
		return groupPins{}
	}
	valid := func(n int64) bool { return n > 0 && n < pinOrderMax }
	if !valid(p.Group) {
		p.Group = 0
	}
	if len(p.Sessions) > 0 {
		names := listSessions(g)
		for s, n := range p.Sessions {
			if !valid(n) || s != "" && !slices.Contains(names, s) {
				delete(p.Sessions, s)
			}
		}
	}
	return p
}

func writePins(g string, p groupPins) error {
	path := pinPath(g)
	if p.Group == 0 && len(p.Sessions) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func listPins(g string) groupPins {
	pinMu.Lock()
	defer pinMu.Unlock()
	return readPins(g)
}

// nextPin is the number after every pin there is. Callers hold pinMu.
func nextPin() int64 {
	var last int64
	for g := range readGroups() {
		p := readPins(g)
		last = max(last, p.Group)
		for _, n := range p.Sessions {
			last = max(last, n)
		}
	}
	return last + 1
}

// setPin pins or unpins group g, or its session s when session is set.
func setPin(g, s string, session, on bool) error {
	pinMu.Lock()
	defer pinMu.Unlock()
	if !registeredGroup(g) {
		return fmt.Errorf("no such group %s", g)
	}
	if session && s != "" && !slices.Contains(listSessions(g), s) {
		return fmt.Errorf("no such session %s in %s", s, g)
	}
	p := readPins(g)
	had := p.Group != 0
	if session {
		had = p.Sessions[s] != 0
	}
	if had == on {
		return nil
	}
	n := int64(0)
	if on {
		if session && len(p.Sessions) >= pinSessionsMax {
			return fmt.Errorf("%s has %d pinned sessions, that is the most", g, pinSessionsMax)
		}
		if n = nextPin(); n >= pinOrderMax {
			return fmt.Errorf("no number is left for a pin")
		}
	}
	switch {
	case !session:
		p.Group = n
	case !on:
		delete(p.Sessions, s)
	default:
		if p.Sessions == nil {
			p.Sessions = map[string]int64{}
		}
		p.Sessions[s] = n
	}
	if err := writePins(g, p); err != nil {
		emitLogfG("session", g, "error", "[%s] pins: %v", g, err)
		return fmt.Errorf("the pin could not be stored")
	}
	return nil
}

// forgetSessionPins drops the pin of a session that is gone, or with "" those
// of all named ones: the name can be used again. The default session always
// exists and keeps its pin.
func forgetSessionPins(g, s string) {
	pinMu.Lock()
	defer pinMu.Unlock()
	if !exists(pinPath(g)) {
		return
	}
	p := readPins(g)
	for name := range p.Sessions {
		if name != "" && (s == "" || s == name) {
			delete(p.Sessions, name)
		}
	}
	if err := writePins(g, p); err != nil {
		emitLogfG("session", g, "error", "[%s] pins: %v", g, err)
	}
}

func forgetGroupPins(g string) {
	pinMu.Lock()
	defer pinMu.Unlock()
	_ = os.Remove(pinPath(g))
}

// Pin pins or unpins a group or a session for every client. PinReq.session
// scopes as in Clear. No VM boot.
func (s *kotoServer) Pin(_ context.Context, r *pb.PinReq) (*pb.BaseResp, error) {
	if !validGroupName(r.Group) {
		return &pb.BaseResp{Error: "invalid group name"}, nil
	}
	sess, err := normalizeSession(r.Session)
	if err != nil {
		return &pb.BaseResp{Error: err.Error()}, nil
	}
	if isReservedSession(sess) {
		return &pb.BaseResp{Error: "a goal's session cannot be pinned"}, nil
	}
	if err := setPin(r.Group, sess, r.Session != "", r.On); err != nil {
		return &pb.BaseResp{Error: err.Error()}, nil
	}
	return &pb.BaseResp{Ok: true}, nil
}
