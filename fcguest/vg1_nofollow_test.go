package main

// Regression tests for audit vuln-guest VG-1: fc-agent runs as PID 1 (guest
// root) and /workspace is owned by the uid-1000 worker and persists across
// boots, so any component under it can be a symlink the worker planted.
// Root-side create/chown/write/unlink under /workspace must never follow one.

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func vg1UID(t *testing.T, p string) uint32 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	return st.Uid
}

func vg1Exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// The PoC, inverted: symlinks at /workspace/memory and /workspace/.tmp (and a
// job tree behind a symlinked jobs/) must not hand root-owned targets to the
// worker at boot. Writes the real /workspace, so root in a container only.
func TestSetupCSDoesNotFollowWorkspaceSymlinks(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	if _, err := os.Stat("/run/.containerenv"); err != nil {
		if _, err2 := os.Stat("/.dockerenv"); err2 != nil {
			t.Skip("refusing to run outside a container: writes /workspace")
		}
	}
	_ = os.RemoveAll(wsDir)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(wsDir) })
	_ = os.Chown(wsDir, workerUID, workerGID)
	victimDir, victimFile, victimJobs := "/vg1-victim-etc", "/vg1-victim-shadow", "/vg1-victim-jobs"
	for _, d := range []string{victimDir, victimJobs} {
		_ = os.RemoveAll(d)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(d) })
	}
	if err := os.WriteFile(victimFile, []byte("root:x:0:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(victimFile) })
	if err := os.MkdirAll(filepath.Join(victimJobs, "j1"), 0o755); err != nil {
		t.Fatal(err)
	}
	status := filepath.Join(victimJobs, "j1", "status")
	if err := os.WriteFile(status, []byte("running\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// What the worker can leave in its own /workspace before the next boot.
	if err := os.Symlink(victimDir, filepath.Join(wsDir, "memory")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimFile, filepath.Join(wsDir, ".tmp")); err != nil {
		t.Fatal(err)
	}

	setupCS() // next boot, as PID 1

	if u := vg1UID(t, victimDir); u != 0 {
		t.Errorf("%s chowned to %d through /workspace/memory symlink", victimDir, u)
	}
	if u := vg1UID(t, victimFile); u != 0 {
		t.Errorf("%s chowned to %d through /workspace/.tmp symlink", victimFile, u)
	}
	// .cs itself is still established, worker-owned, with its ctl FIFO.
	fi, err := os.Lstat(csDir)
	if err != nil || !fi.IsDir() || fi.Sys().(*syscall.Stat_t).Uid != workerUID {
		t.Fatalf(".cs not a worker-owned dir: %v %v", fi, err)
	}
	if fi, err := os.Lstat(filepath.Join(csDir, "ctl")); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("ctl fifo missing: %v %v", fi, err)
	}

	// jobs/ swapped for a link: the orphan sweep must not write through it.
	if err := os.Symlink(victimJobs, filepath.Join(csDir, "jobs")); err != nil {
		t.Fatal(err)
	}
	reconcileOrphanJobs(filepath.Join(csDir, "jobs"))
	if b, _ := os.ReadFile(status); string(b) != "running\n" {
		t.Errorf("job status behind a symlinked jobs/ rewritten to %q", b)
	}
	if u := vg1UID(t, status); u != 0 {
		t.Errorf("job status behind a symlinked jobs/ chowned to %d", u)
	}
}

// .cs swapped for a link between turns: writeWorkerFile must not create the
// file inside the link's target.
func TestWriteWorkerFileRefusesSymlinkedParent(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	cs := filepath.Join(dir, "cs")
	if err := os.Symlink(victim, cs); err != nil {
		t.Fatal(err)
	}
	writeWorkerFile(filepath.Join(cs, "config.json"), []byte(`{}`))
	ents, _ := os.ReadDir(victim)
	if len(ents) != 0 {
		t.Fatalf("writeWorkerFile wrote %d entries into the symlink target (first %q)", len(ents), ents[0].Name())
	}
}

// A symlink in a NON-final component must be refused too: Mkdir+Lchown only
// guard the last one.
func TestEnsureWorkerDirRefusesIntermediateSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "pi")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	err := ensureWorkerDir(filepath.Join(link, "sessions"))
	if vg1Exists(filepath.Join(victim, "sessions")) {
		t.Fatal("ensureWorkerDir created a directory inside the symlink target")
	}
	if err == nil {
		t.Fatal("ensureWorkerDir accepted a path through a symlink")
	}
}

func vg1Tar(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// uploads/ swapped for a link: the attachment must land in a real uploads
// directory, never inside the link's target.
func TestUntarIntoUploadsRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	up := filepath.Join(dir, "uploads")
	if err := os.Symlink(victim, up); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	defer close(done)
	go vg1ReapTracked(done)
	_ = untarInto(vg1Tar(t, "a.png", []byte("img")), up, true)
	if vg1Exists(filepath.Join(victim, "a.png")) {
		t.Fatal("upload extracted into the symlink target")
	}
}

// uploads/ swapped for a link: the prune must not unlink files in its target.
func TestPruneUploadsRefusesSymlinkedDir(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "keep"), bytes.Repeat([]byte("x"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	up := filepath.Join(dir, "uploads")
	if err := os.Symlink(victim, up); err != nil {
		t.Fatal(err)
	}
	pruneUploads(up, 0)
	if !vg1Exists(filepath.Join(victim, "keep")) {
		t.Fatal("pruneUploads unlinked a file inside the symlink target")
	}
}

// vg1ReapTracked stands in for PID 1's central reaper for the pids
// startTracked registered, and only those (a wait4(-1) here would steal exit
// statuses from other tests' os/exec children). Stops when done is closed.
func vg1ReapTracked(done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		default:
		}
		trackMu.Lock()
		pids := make([]int, 0, len(tracked))
		for pid := range tracked {
			pids = append(pids, pid)
		}
		trackMu.Unlock()
		for _, pid := range pids {
			var ws unix.WaitStatus
			if got, err := unix.Wait4(pid, &ws, unix.WNOHANG, nil); err == nil && got == pid {
				onReaped(pid, ws)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The ctl response file is opened by root on every ctl reply: with .cs
// swapped for a link, the create/append must not land in the link's target.
func TestOpenCtlOutRefusesSymlinkedParent(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	cs := filepath.Join(dir, "cs")
	if err := os.Symlink(victim, cs); err != nil {
		t.Fatal(err)
	}
	if f, err := openCtlOut(filepath.Join(cs, "ctl.out"), os.O_APPEND|os.O_CREATE|os.O_WRONLY); err == nil {
		f.Close()
	}
	if vg1Exists(filepath.Join(victim, "ctl.out")) {
		t.Fatal("openCtlOut created ctl.out inside the symlink target")
	}
}
