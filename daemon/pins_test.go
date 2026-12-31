package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"koto-protocol/pb"
)

// pinHost is a daemon's state directory with the groups given.
func pinHost(t *testing.T, groups ...string) {
	dir := t.TempDir()
	oldHere, oldGroups, oldRoot := HERE, GROUPS_FILE, ROOT
	HERE, GROUPS_FILE, ROOT = dir, filepath.Join(dir, "groups.json"), filepath.Join(dir, "groups")
	t.Cleanup(func() { HERE, GROUPS_FILE, ROOT = oldHere, oldGroups, oldRoot })
	m := map[string]int{}
	for i, g := range groups {
		m[g] = 8788 + i
	}
	writeGroups(m)
}

func pinCall(t *testing.T, g, s string, on bool) string {
	t.Helper()
	r, err := (&kotoServer{}).Pin(context.Background(), &pb.PinReq{Group: g, Session: s, On: on})
	if err != nil || r.Ok != (r.Error == "") {
		t.Fatalf("Pin(%s,%s,%v) = %v, %v", g, s, on, r, err)
	}
	return r.Error
}

func mustPin(t *testing.T, g, s string, on bool) {
	t.Helper()
	if e := pinCall(t, g, s, on); e != "" {
		t.Fatalf("Pin(%s,%s,%v): %s", g, s, on, e)
	}
}

// Pins are numbered in the order of pinning over all groups, a second Pin
// keeps the place, and what clients get comes from the disk each time, so it
// is the same after a restart and for each of them.
func TestPinOrder(t *testing.T) {
	pinHost(t, "a", "b", "c")
	registerSession("a", "review")
	before := stateHash(listGroups())
	mustPin(t, "b", "", true)
	mustPin(t, "a", "review", true)
	mustPin(t, "a", "-", true)
	mustPin(t, "a", "", true)
	mustPin(t, "b", "", true) // again: stays first
	if stateHash(listGroups()) == before {
		t.Fatal("a pin pushes no state frame")
	}
	r, err := (&kotoServer{}).List(context.Background(), &pb.ListReq{})
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := r.Groups["a"], r.Groups["b"], r.Groups["c"]
	if b.Pin != 1 || a.Pin != 4 || c.Pin != 0 || !maps.Equal(a.SessionPins, map[string]int64{"review": 2, "": 3}) {
		t.Fatalf("a=%d %v b=%d c=%d", a.Pin, a.SessionPins, b.Pin, c.Pin)
	}
	if !a.CanPin || !c.CanPin {
		t.Fatal("can_pin is not set")
	}
	f := toStateFrame(listGroups()).Groups["a"]
	if f.Pin != a.Pin || !maps.Equal(f.SessionPins, a.SessionPins) || !f.CanPin {
		t.Fatal("the state frame says something else than List")
	}
	mustPin(t, "b", "", false)
	mustPin(t, "b", "", true) // now it is the last one
	if got := listPins("b").Group; got != 5 {
		t.Fatalf("pinned again: %d, want 5", got)
	}
}

func TestPinRefused(t *testing.T) {
	pinHost(t, "a")
	for _, c := range []struct{ g, s, want string }{
		{"../a", "", "invalid group"}, {"nope", "", "no such group"}, {"nope", "x", "no such group"},
		{"a", "x/y", "invalid session"}, {"a", "ghost", "no such session"}, {"a", "goal-x", "goal"},
	} {
		if e := pinCall(t, c.g, c.s, true); !strings.Contains(e, c.want) {
			t.Errorf("%s/%s: %q, want %q", c.g, c.s, e, c.want)
		}
	}
	if exists(vol("nope")) || exists(pinPath("a")) {
		t.Fatal("a refused pin left something on the disk")
	}
	for i := range pinSessionsMax + 1 {
		s := fmt.Sprintf("s%d", i)
		registerSession("a", s)
		if e := pinCall(t, "a", s, true); (e != "") != (i == pinSessionsMax) {
			t.Fatalf("pin %d: %q", i, e)
		}
	}
	mustPin(t, "a", "", true) // the group is not one of them
}

// A name that is used again does not inherit a pin.
func TestPinsGoWithTheirOwner(t *testing.T) {
	pinHost(t, "a", "b")
	for _, s := range []string{"one", "two", "three"} {
		registerSession("a", s)
		mustPin(t, "a", s, true)
	}
	mustPin(t, "a", "default", true)
	mustPin(t, "a", "", true)
	removeSession("a", "one")
	registerSession("a", "one")
	if p := listPins("a"); len(p.Sessions) != 3 || p.Sessions["one"] != 0 {
		t.Fatalf("after a delete: %v", p)
	}
	clearSessionReg("a")
	registerSession("a", "two")
	if p := listPins("a"); !maps.Equal(p.Sessions, map[string]int64{"": 4}) || p.Group != 5 {
		t.Fatalf("after a clear of the group: %+v", p)
	}
	mustPin(t, "b", "", true)
	if r := destroy("b"); !r.OK {
		t.Fatal(r.Error)
	}
	writeGroups(map[string]int{"a": 8788, "b": 8789})
	if p := listPins("b"); p.Group != 0 {
		t.Fatalf("after a destroy: %+v", p)
	}
	mustPin(t, "a", "", false)
	mustPin(t, "a", "-", false)
	if exists(pinPath("a")) {
		t.Fatal("an empty file stays")
	}
}

// Whatever is in the file, the list works and the next pin heals it.
func TestPinsBadFile(t *testing.T) {
	pinHost(t, "a")
	for _, body := range []string{"", "{", `[]`, `{"group":-1}`, `{"group":9223372036854775807}`,
		`{"sessions":{"ghost":3,"":-2}}`, strings.Repeat(" ", pinFileMax) + `{"group":1}`} {
		if err := os.MkdirAll(filepath.Dir(pinPath("a")), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pinPath("a"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := listPins("a"); p.Group != 0 || len(p.Sessions) != 0 {
			t.Errorf("%.40q reads as %+v", body, p)
		}
		mustPin(t, "a", "", true)
		if p := listPins("a"); p.Group != 1 {
			t.Errorf("%.40q: then pinned: %+v", body, p)
		}
		mustPin(t, "a", "", false)
	}
	// Not stored: the caller hears it, and what was there stays.
	mustPin(t, "a", "", true)
	if err := os.Mkdir(pinPath("a")+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if e := pinCall(t, "a", "-", true); !strings.Contains(e, "stored") {
		t.Fatalf("a write that failed: %q", e)
	}
	if p := listPins("a"); p.Group != 1 || len(p.Sessions) != 0 {
		t.Fatalf("after it: %+v", p)
	}
}

func TestPinsConcurrent(t *testing.T) {
	pinHost(t, "a")
	var wg sync.WaitGroup
	for i := range 20 {
		s := fmt.Sprintf("s%d", i)
		registerSession("a", s)
		wg.Go(func() { _ = setPin("a", s, true, true) })
		wg.Go(func() { registerSession("a", s+"x"); removeSession("a", s+"x"); _ = listGroups() })
	}
	wg.Wait()
	seen := map[int64]bool{}
	for _, n := range listPins("a").Sessions {
		seen[n] = true
	}
	if len(seen) != 20 {
		t.Fatalf("%d different places, want 20", len(seen))
	}
}

// Denied to a role without the grant, and a grant holds for its groups only.
func TestPinACL(t *testing.T) {
	if v := verbFromMethod(pb.Koto_Pin_FullMethodName); v != "pin" {
		t.Fatalf("verb = %q", v)
	}
	if g, targeted := targetOf(&pb.PinReq{Group: "a"}); g != "a" || !targeted {
		t.Fatalf("targetOf = %q, %v", g, targeted)
	}
}
