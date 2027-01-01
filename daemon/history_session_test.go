package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A busy session does not push a quiet one out of its page.
func TestHistoryOfSession(t *testing.T) {
	oldRoot := ROOT
	ROOT = t.TempDir()
	defer func() { ROOT = oldRoot }()
	const g = "hist-of"
	p := slotLogPath(g, 0)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	s := "[[session]] quiet\n[ts:1000]\n>>> hello\nanswer\n[[turn_end]]\n[[session]] -\n[ts:2000]\n>>> busy\n"
	for i := range 50 {
		s += fmt.Sprintf("line %d\n", i)
	}
	if err := os.WriteFile(p, []byte(s+"[[turn_end]]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ask := func(s *string) ([]Event, bool) { return readHistoryCtx(context.Background(), g, 10, 0, s) }
	quiet, def := "quiet", "default"
	if evs, more := ask(&quiet); more || len(evs) != 2 || evs[0].Msg != "hello" || evs[1].Text != "answer" {
		t.Fatalf("quiet: %+v more=%v", evs, more)
	}
	if evs, more := ask(&def); !more || len(evs) != 10 || evs[9].Text != "line 49" {
		t.Fatalf("default: %+v more=%v", evs, more)
	}
	if evs, _ := ask(nil); len(evs) != 10 {
		t.Fatalf("group: %d", len(evs))
	}
}
