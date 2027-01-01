package main

// Package updates of a group's system (#321, docs/images.md). A group keeps
// the packages its base image had on the day that was made, so the agent runs
// `dnf upgrade` inside the guest: on a fresh sys.img, and then at a start when
// the last good run is older than a day. Everything lands in the sys upper.
//
// This is koto's own fixed command, so it runs as root whatever the group's
// root= says. That is only safe while nothing the worker can write has an
// influence on it: the program is an absolute path that only root can change,
// the environment, the working directory and the arguments are fixed here, and
// the marker and the log are opened without following a link.
//
// It runs in the background at the lowest CPU and disk priority. Nothing that
// goes wrong here stops the group: a line in the log, and the next start
// tries again, because only a run that exits 0 writes the marker.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// updater holds the paths and limits, so a test can point them elsewhere.
type updater struct {
	dnf       string
	osRelease string
	off       string // the group is left alone while this file exists
	marker    string // in the sys upper, like provisionMarker
	log       string
	root      string // file system the packages land on
	minFree   uint64
	every     time.Duration // age of the last good run that is still fresh
	max       time.Duration // time limit of one run
	grace     time.Duration // between SIGTERM and SIGKILL
	owner     uint32        // owner dnf must have
}

var pkgUpdater = updater{
	dnf:       "/usr/bin/dnf",
	osRelease: "/etc/os-release",
	off:       "/etc/koto/no-update",
	marker:    "/var/lib/koto/updated",
	log:       "/var/log/koto-update.log",
	root:      "/",
	minFree:   1 << 30,
	every:     24 * time.Hour,
	max:       20 * time.Minute,
	grace:     time.Minute,
}

// updateEnv is the whole environment of the update. Not the agent's own:
// the daemon's init env is applied to that, and it has the tools' PATH.
var updateEnv = []string{
	"PATH=/usr/sbin:/usr/bin:/sbin:/bin",
	"HOME=/root", "USER=root", "LOGNAME=root", "LANG=C.UTF-8",
}

// updatePid is the running dnf, 0 when there is none (stopUpdate).
var updatePid atomic.Int64

// updatePackages starts the update when one is due. The channel is closed
// when there is nothing (more) to wait for; provision.sh waits for it, so the
// two never fight over the rpm lock.
func updatePackages(online bool) <-chan struct{} {
	done := make(chan struct{})
	if imageMode == nil {
		close(done) // the old rootfs.img is read-only
		return done
	}
	go func() {
		defer close(done)
		pkgUpdater.run(online, time.Now())
	}()
	return done
}

// due says whether an update has to run now, and if not, why. An empty reason
// means there is nothing to tell.
func (u updater) due(now time.Time) (bool, string) {
	b, err := os.ReadFile(u.osRelease)
	if err != nil || !isFedora(string(b)) {
		return false, ""
	}
	if _, err := os.Lstat(u.off); err == nil {
		return false, u.off + " exists"
	}
	// A marker from the future (the clock was wrong) counts as none.
	if age := now.Sub(u.lastRun()); age >= 0 && age < u.every {
		return false, ""
	}
	if err := u.checkDnf(); errors.Is(err, os.ErrNotExist) {
		return false, ""
	} else if err != nil {
		return false, err.Error()
	}
	return true, ""
}

// isFedora reads ID= of an os-release file.
func isFedora(osRelease string) bool {
	for _, l := range strings.Split(osRelease, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ID="); ok {
			return strings.Trim(v, `"'`) == "fedora"
		}
	}
	return false
}

// checkDnf refuses a dnf that somebody other than root could have put there,
// through the file or through a directory on the way to it.
func (u updater) checkDnf() error {
	p, err := filepath.EvalSymlinks(u.dnf)
	if err != nil {
		return err
	}
	for first := true; ; first = false {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || (st.Uid != 0 && st.Uid != u.owner) || (fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0) {
			return fmt.Errorf("%s can be changed by others than root, not running %s", p, u.dnf)
		}
		if first && !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		if p == "/" {
			return nil
		}
		p = filepath.Dir(p)
	}
}

// lastRun is the time of the last good run, zero when there was none.
func (u updater) lastRun() time.Time {
	f, err := openFileNoFollow(u.marker, unix.O_RDONLY, 0)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	b := make([]byte, 256)
	n, _ := f.Read(b)
	for _, l := range strings.Split(string(b[:n]), "\n") {
		if v, ok := strings.CutPrefix(l, "at="); ok {
			t, _ := time.Parse(time.RFC3339, v)
			return t
		}
	}
	return time.Time{}
}

// run does one update if it is due, and waits for it.
func (u updater) run(online bool, now time.Time) {
	ok, why := u.due(now)
	if !ok {
		if why != "" {
			logf("update: skipped: %s", why)
		}
		return
	}
	lf, err := u.openLog()
	if err != nil {
		logf("update: log: %v", err)
		return
	}
	defer lf.Close()
	say := func(format string, a ...any) {
		s := fmt.Sprintf(format, a...)
		logf("update: %s", s)
		fmt.Fprintf(lf, "# koto %s: %s\n", time.Now().UTC().Format(time.RFC3339), s)
	}
	if !online {
		say("skipped: the group has no network")
		return
	}
	free, err := freeBytes(u.root)
	if err != nil {
		say("skipped: free space of %s: %v", u.root, err)
		return
	}
	if free < u.minFree {
		say("skipped: %d MB free on %s, %d MB needed", free>>20, u.root, u.minFree>>20)
		return
	}
	t0 := time.Now()
	say("dnf upgrade, %d MB free", free>>20)
	rc, err := u.dnfRun(lf, t0.Add(u.max), "upgrade", "-y", "--refresh", "--setopt=install_weak_deps=False")
	// Always: what a failed run downloaded must not fill the disk.
	if _, cerr := u.dnfRun(lf, time.Now().Add(u.max/10), "clean", "all"); cerr != nil {
		say("dnf clean all: %v", cerr)
	}
	took := time.Since(t0).Round(time.Second)
	if err != nil {
		say("dnf upgrade: %v, after %s; the next start tries again", err, took)
		return
	}
	if rc != 0 {
		say("dnf upgrade failed, rc=%d, after %s; the next start tries again", rc, took)
		return
	}
	left, _ := freeBytes(u.root)
	m := fmt.Sprintf("at=%s\ntook=%s\n", time.Now().UTC().Format(time.RFC3339), took)
	if err := writeFileNoFollow(u.marker, []byte(m), 0o644, 0, 0); err != nil {
		say("marker: %v", err)
		return
	}
	say("done in %s, %d MB free", took, left>>20)
}

// openLog starts a new log, readable by the worker. Only the last run is kept.
func (u updater) openLog() (*os.File, error) {
	f, err := openFileNoFollow(u.log, unix.O_CREAT|unix.O_WRONLY|unix.O_TRUNC, 0o644)
	if err == nil {
		_ = f.Chmod(0o644)
	}
	return f, err
}

func freeBytes(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// updateCmd is dnf with nothing inherited from the agent or the group.
func (u updater) updateCmd(args ...string) *exec.Cmd {
	cmd := exec.Command(u.dnf, args...)
	cmd.Env, cmd.Dir = updateEnv, "/"
	return cmd
}

// dnfRun runs dnf once and gives its exit status. At the deadline dnf gets a
// SIGTERM first: rpm holds that back until a transaction is complete, so
// packages are not left half installed.
func (u updater) dnfRun(lf *os.File, deadline time.Time, args ...string) (int, error) {
	cmd := u.updateCmd(args...)
	cmd.Stdout, cmd.Stderr = lf, lf
	pid, ch, err := startTracked(cmd)
	if err != nil {
		return 0, err
	}
	updatePid.Store(int64(pid))
	defer updatePid.Store(0)
	lowerPriority(pid)
	select {
	case ws := <-ch:
		return exitCode(ws), nil
	case <-time.After(time.Until(deadline)):
	}
	_ = unix.Kill(pid, unix.SIGTERM)
	select {
	case <-ch:
	case <-time.After(u.grace):
		killGroup(pid, unix.SIGKILL)
		<-ch
	}
	return 0, fmt.Errorf("stopped at the time limit")
}

// exitCode is never 0 for a run that a signal ended.
func exitCode(ws unix.WaitStatus) int {
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}

// lowerPriority puts a turn first: lowest CPU priority, disk only when nobody
// else wants it, and the first one to go when memory runs out. dnf's children
// inherit all three.
func lowerPriority(pid int) {
	const (
		whoPgrp   = 2       // IOPRIO_WHO_PGRP
		classIdle = 3 << 13 // IOPRIO_CLASS_IDLE
	)
	if err := unix.Setpriority(unix.PRIO_PGRP, pid, 19); err != nil {
		logf("update: nice: %v", err)
	}
	if _, _, e := unix.Syscall(unix.SYS_IOPRIO_SET, whoPgrp, uintptr(pid), classIdle); e != 0 {
		logf("update: ionice: %v", e)
	}
	if err := os.WriteFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid), []byte("900"), 0o644); err != nil {
		logf("update: oom_score_adj: %v", err)
	}
}

// stopUpdate asks a running dnf to end before the VM goes down, and waits a
// little for it. A download stops at once; a transaction gets the time to end.
func stopUpdate(wait time.Duration) {
	pid := int(updatePid.Load())
	if pid == 0 {
		return
	}
	logf("update: the VM stops, ending dnf")
	_ = unix.Kill(pid, unix.SIGTERM)
	for end := time.Now().Add(wait); int(updatePid.Load()) == pid && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
}
