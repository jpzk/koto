package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReloadHubBroadcastsChanges(t *testing.T) {
	dir := t.TempDir()
	idx := filepath.Join(dir, "index.html")
	if err := os.WriteFile(idx, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newReloadHub()
	ch := h.sub()
	stop := make(chan struct{})
	defer close(stop)
	go h.watch(dir, 10*time.Millisecond, stop, nil)
	select {
	case r := <-ch:
		t.Fatalf("first revision broadcast %q; only changes should be", r)
	case <-time.After(60 * time.Millisecond):
	}
	if err := os.WriteFile(idx, []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-ch:
		if r != indexRev(dir) {
			t.Fatalf("rev %q, want %q", r, indexRev(dir))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no reload after index.html changed")
	}
	// Missing index (mid-copy) is not a revision.
	if err := os.Remove(idx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-ch:
		t.Fatalf("reload %q while index.html is missing", r)
	case <-time.After(60 * time.Millisecond):
	}
	h.unsub(ch)
	if h.set("x") != true || len(h.subs) != 0 {
		t.Fatal("unsub left the channel registered")
	}
}
