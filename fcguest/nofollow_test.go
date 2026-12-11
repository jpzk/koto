package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestEnsureDirNoFollow(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "d")
	if err := ensureDirNoFollow(p, 0o700, workerUID, workerGID, false); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(p)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("created %v %v", fi, err)
	}
	if os.Geteuid() == 0 && fi.Sys().(*syscall.Stat_t).Uid != workerUID {
		t.Fatalf("not worker-owned")
	}
	if err := ensureDirNoFollow(p, 0o700, workerUID, workerGID, false); err != nil { // idempotent
		t.Fatal(err)
	}
	// final-component symlink: refused without replace, unlinked (not its
	// target) with replace.
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	l := filepath.Join(dir, "l")
	if err := os.Symlink(target, l); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirNoFollow(l, 0o755, workerUID, workerGID, false); err == nil {
		t.Fatal("symlink accepted without replace")
	}
	if err := ensureDirNoFollow(l, 0o755, workerUID, workerGID, true); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(l); err != nil || !fi.IsDir() {
		t.Fatalf("replace did not make a real dir: %v %v", fi, err)
	}
	if !vg1Exists(target) {
		t.Fatal("replace removed the link target")
	}
	// a regular file in the way
	f := filepath.Join(dir, "f")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirNoFollow(f, 0o755, workerUID, workerGID, false); err == nil {
		t.Fatal("file accepted as dir")
	}
}

func TestChownNoFollowRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	l := filepath.Join(dir, "l")
	if err := os.Symlink(target, l); err != nil {
		t.Fatal(err)
	}
	if err := chownNoFollow(l, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("final symlink accepted")
	}
	ld := filepath.Join(dir, "ld")
	if err := os.Symlink(dir, ld); err != nil {
		t.Fatal(err)
	}
	if err := chownNoFollow(filepath.Join(ld, "target"), os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("intermediate symlink accepted")
	}
	if err := chownNoFollow(target, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("plain file: %v", err)
	}
}

func TestWriteFileNoFollowReplacesFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("orig"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "cfg")
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if err := writeFileNoFollow(p, []byte("new"), 0o644, workerUID, workerGID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "orig" {
		t.Fatalf("target rewritten: %q", b)
	}
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
		t.Fatalf("cfg %v %v", fi, err)
	}
}

// The worker-tree path still extracts (as the worker when root) into a real,
// worker-owned uploads directory.
func TestUntarIntoWorkerTreeExtracts(t *testing.T) {
	dir := t.TempDir()
	// As root, tar runs as the worker: let it traverse the test's temp dirs.
	_ = os.Chmod(filepath.Dir(dir), 0o755)
	_ = os.Chmod(dir, 0o755)
	done := make(chan struct{})
	defer close(done)
	go vg1ReapTracked(done)
	up := filepath.Join(dir, "uploads")
	if err := untarInto(vg1Tar(t, "a.png", []byte("img")), up, true); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(up, "a.png"))
	if err != nil || string(b) != "img" {
		t.Fatalf("extracted %q %v", b, err)
	}
	if os.Geteuid() == 0 {
		for _, p := range []string{up, filepath.Join(up, "a.png")} {
			var st syscall.Stat_t
			if err := syscall.Lstat(p, &st); err != nil || st.Uid != workerUID {
				t.Fatalf("%s owner %d (%v), want worker", p, st.Uid, err)
			}
		}
	}
}
