package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"koto-protocol/pb"
)

// Clearing one session on the host drops its lines and nobody else's. With
// keep it stays on the list, without it leaves; its mode survives both.
func TestClearSessionHost(t *testing.T) {
	log := "[ts:1000]\n>>> default prompt\n[[turn_end]]\n" +
		"[[session]] side\n[ts:2000]\n>>> side prompt\n[[turn_end]]\n" +
		"[[session]] other\n[ts:2500]\n>>> other prompt\n[[turn_end]]\n"
	for _, tc := range []struct {
		sess, gone string
		keep       bool
		listed     []string
	}{
		{"side", "side prompt", true, []string{"other", "side"}},
		{"side", "side prompt", false, []string{"other"}},
		{"", "default prompt", true, []string{"other", "side"}},
	} {
		fcHarness(t)
		p := writeTestLog(t, "tg", log)
		for _, s := range []string{"side", "other"} {
			registerSession("tg", s)
			if _, err := setSessionMode("tg", s, "plan", providerClaude); err != nil {
				t.Fatal(err)
			}
		}
		if r := clearSessionHost("tg", tc.sess, tc.keep); !r.OK {
			t.Fatal(r.Error)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"default prompt", "side prompt", "other prompt"} {
			if got := strings.Contains(string(b), s); got == (s == tc.gone) {
				t.Errorf("%q keep=%v: %q in the log: %v", tc.sess, tc.keep, s, got)
			}
		}
		if got := listSessions("tg"); !slices.Equal(got, tc.listed) {
			t.Errorf("%q keep=%v: listed %q, want %q", tc.sess, tc.keep, got, tc.listed)
		}
		if m := sessionMode("tg", "side"); m != modePlan {
			t.Errorf("%q keep=%v: mode %q, want plan", tc.sess, tc.keep, m)
		}
	}
}

// The guest forgets the cleared conversation and no other, so the next turn
// has no id to resume. The script runs here on a copy of the guest's files.
func TestClearContextScript(t *testing.T) {
	ws := t.TempDir()
	files := []string{
		".cs/sessions/default.id", ".cs/sessions/side.id", ".cs/sessions/side.codex.id", ".cs/sessions/side.pi.id",
		".cs/sessions/other.id", ".cs/sessions/other.codex.id", ".cs/venice-history-side.json", ".cs/venice-history-other.json",
		".claude/projects/p/id-default.jsonl", ".claude/projects/p/id-side.jsonl", ".claude/projects/p/id-other.jsonl", "notes.md",
	}
	for _, f := range files {
		p := filepath.Join(ws, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		name := strings.SplitN(filepath.Base(f), ".", 2)[0]
		if err := os.WriteFile(p, []byte("id-"+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	left := func() (out []string) {
		for _, f := range files {
			if _, err := os.Stat(filepath.Join(ws, f)); err == nil {
				out = append(out, f)
			}
		}
		return out
	}
	clear := func(name, vh string, gone ...string) {
		t.Helper()
		want := slices.DeleteFunc(left(), func(f string) bool { return slices.Contains(gone, f) })
		script := strings.ReplaceAll(clearContextScript(name, vh), "/workspace", ws)
		if out, err := exec.Command("sh", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		if got := left(); !slices.Equal(got, want) {
			t.Errorf("after clearing %s: %q, want %q", name, got, want)
		}
	}
	clear("side", "/workspace/.cs/venice-history-side.json", ".cs/sessions/side.id", ".cs/sessions/side.codex.id",
		".cs/sessions/side.pi.id", ".cs/venice-history-side.json", ".claude/projects/p/id-side.jsonl")
	clear("default", "/workspace/.cs/venice-history.json", ".cs/sessions/default.id", ".claude/projects/p/id-default.jsonl")
}

// keep_listed with no session is a mistake of the caller: it must not become
// the group-wide clear.
func TestClearKeepNeedsSession(t *testing.T) {
	fcHarness(t)
	p := writeTestLog(t, "tg", ">>> prompt\n")
	registerSession("tg", "side")
	r, err := (&kotoServer{}).Clear(context.Background(), &pb.GroupReq{Group: "tg", KeepListed: true})
	if err != nil || r.Ok || !strings.Contains(r.Error, "needs a session") {
		t.Fatalf("%v %v", r, err)
	}
	if b, _ := os.ReadFile(p); len(b) == 0 || len(listSessions("tg")) != 1 {
		t.Error("something was cleared")
	}
}
