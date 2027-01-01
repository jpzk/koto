package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakeUpdater is an updater in a temp dir with a dnf that writes down what it
// was called with. body runs for `dnf upgrade`.
func fakeUpdater(t *testing.T, body string) (updater, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { // whatever the umask is
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	u := pkgUpdater
	u.dnf = filepath.Join(dir, "dnf")
	u.osRelease = filepath.Join(dir, "os-release")
	u.off = filepath.Join(dir, "no-update")
	u.marker = filepath.Join(dir, "updated")
	u.log = filepath.Join(dir, "update.log")
	u.root, u.minFree = dir, 1
	u.grace = 200 * time.Millisecond
	u.owner = uint32(os.Getuid())
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %s\n[ \"$1\" = upgrade ] || exit 0\n%s\n", calls, body)
	if err := os.WriteFile(u.dnf, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.osRelease, []byte("NAME=\"Fedora Linux\"\nID=fedora\nVERSION_ID=45\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Stands in for the PID-1 reaper, for the update's own children only.
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			if pid := int(updatePid.Load()); pid != 0 {
				var ws unix.WaitStatus
				if got, err := unix.Wait4(pid, &ws, unix.WNOHANG, nil); err == nil && got == pid {
					onReaped(pid, ws)
				}
			}
		}
	}()
	return u, calls
}

func slurp(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func setMarker(t *testing.T, u updater, at time.Time) {
	t.Helper()
	if err := os.WriteFile(u.marker, []byte("at="+at.UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

const upgradeCalls = "upgrade -y --refresh --setopt=install_weak_deps=False\nclean all\n"

func TestUpdateFreshDisk(t *testing.T) {
	u, calls := fakeUpdater(t, "echo Complete")
	u.run(true, time.Now())
	if got := slurp(calls); got != upgradeCalls {
		t.Fatalf("dnf calls:\n%s", got)
	}
	if age := time.Since(u.lastRun()); age < 0 || age > time.Minute {
		t.Fatalf("marker: %q", slurp(u.marker))
	}
	if l := slurp(u.log); !strings.Contains(l, "Complete") || !strings.Contains(l, "done in") {
		t.Fatalf("log:\n%s", l)
	}
	// The next start has nothing to do.
	u.run(true, time.Now())
	if got := slurp(calls); got != upgradeCalls {
		t.Fatalf("a second start ran it again:\n%s", got)
	}
}

func TestUpdateAge(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"older than a day", 24*time.Hour + time.Minute, true},
		{"younger than a day", 23 * time.Hour, false},
		{"marker from the future", -time.Hour, true},
	} {
		u, calls := fakeUpdater(t, "")
		setMarker(t, u, now.Add(-c.age))
		u.run(true, now)
		if got := slurp(calls) != ""; got != c.want {
			t.Errorf("%s: ran=%v, want %v", c.name, got, c.want)
		}
	}
	u, calls := fakeUpdater(t, "")
	_ = os.WriteFile(u.marker, []byte("garbage"), 0o644)
	u.run(true, now)
	if slurp(calls) == "" {
		t.Error("an unreadable marker must count as none")
	}
}

// wantSkipped: no dnf, no marker, and the reason is in the log.
func wantSkipped(t *testing.T, u updater, calls, why string) {
	t.Helper()
	if got := slurp(calls); got != "" {
		t.Errorf("dnf ran: %s", got)
	}
	if _, err := os.Lstat(u.marker); err == nil {
		t.Error("marker written")
	}
	if l := slurp(u.log); !strings.Contains(l, why) {
		t.Errorf("log %q has no %q", l, why)
	}
}

func TestUpdateNoNetwork(t *testing.T) {
	u, calls := fakeUpdater(t, "")
	u.run(false, time.Now())
	wantSkipped(t, u, calls, "no network")
	u.run(true, time.Now())
	if slurp(calls) == "" {
		t.Error("the next start with a network must run it")
	}
}

func TestUpdateLittleSpace(t *testing.T) {
	u, calls := fakeUpdater(t, "")
	u.minFree = 1 << 62
	u.run(true, time.Now())
	wantSkipped(t, u, calls, "MB needed")
}

func TestUpdateFailure(t *testing.T) {
	u, calls := fakeUpdater(t, "echo no mirror; exit 1")
	u.run(true, time.Now())
	if _, err := os.Lstat(u.marker); err == nil {
		t.Fatal("a failed run wrote the marker")
	}
	if l := slurp(u.log); !strings.Contains(l, "no mirror") || !strings.Contains(l, "rc=1") {
		t.Fatalf("log:\n%s", l)
	}
	if got := slurp(calls); got != upgradeCalls {
		t.Fatalf("the downloads of a failed run must be cleaned too:\n%s", got)
	}
	u.run(true, time.Now())
	if got := slurp(calls); got != upgradeCalls+upgradeCalls {
		t.Fatalf("the next start must try again:\n%s", got)
	}
}

// A dnf that a signal ended (out of memory) is a failure, never a good run.
func TestUpdateKilled(t *testing.T) {
	u, _ := fakeUpdater(t, "kill -KILL $$")
	u.run(true, time.Now())
	if _, err := os.Lstat(u.marker); err == nil {
		t.Fatal("a killed run wrote the marker")
	}
	if l := slurp(u.log); !strings.Contains(l, "rc=137") {
		t.Fatalf("log:\n%s", l)
	}
}

func TestUpdateTimeLimit(t *testing.T) {
	// SIGTERM is not enough for this one, and it has a child.
	u, _ := fakeUpdater(t, "trap '' TERM\nsleep 60")
	u.max = 300 * time.Millisecond
	t0 := time.Now()
	u.run(true, time.Now())
	if d := time.Since(t0); d > 20*time.Second {
		t.Fatalf("took %s", d)
	}
	if _, err := os.Lstat(u.marker); err == nil {
		t.Fatal("a run over the limit wrote the marker")
	}
	if l := slurp(u.log); !strings.Contains(l, "time limit") {
		t.Fatalf("log:\n%s", l)
	}
}

func TestUpdateNotFedora(t *testing.T) {
	for name, prep := range map[string]func(u updater){
		"debian":        func(u updater) { _ = os.WriteFile(u.osRelease, []byte("ID=debian\n"), 0o644) },
		"fedora-like":   func(u updater) { _ = os.WriteFile(u.osRelease, []byte("ID=rocky\nID_LIKE=\"rhel fedora\"\n"), 0o644) },
		"no os-release": func(u updater) { _ = os.Remove(u.osRelease) },
		"no dnf":        func(u updater) { _ = os.Remove(u.dnf) },
		"switched off":  func(u updater) { _ = os.WriteFile(u.off, nil, 0o644) },
	} {
		u, calls := fakeUpdater(t, "")
		prep(u)
		u.run(true, time.Now())
		if slurp(calls) != "" || slurp(u.marker) != "" {
			t.Errorf("%s: the update ran", name)
		}
	}
	for _, s := range []string{"ID=fedora", "ID=\"fedora\"\n", "NAME=x\nID='fedora'"} {
		if !isFedora(s) {
			t.Errorf("%q is Fedora", s)
		}
	}
	// The old rootfs.img: nothing starts, and provision.sh has nothing to wait for.
	if imageMode == nil {
		select {
		case <-updatePackages(true):
		default:
			t.Error("without an image the channel must be closed at once")
		}
	}
}

// Root runs this for a group with root=no too, so nothing the worker can write
// may reach it. The agent's own environment is hostile here.
func TestUpdateNothingFromWorkspace(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env")
	u, _ := fakeUpdater(t, "/usr/bin/env > "+out+"; pwd >> "+out)
	for k, v := range map[string]string{
		"PATH": wsDir + "/bin", "HOME": wsDir, "TMPDIR": wsDir, "LD_PRELOAD": wsDir + "/x.so",
		"XDG_CONFIG_HOME": wsDir, "http_proxy": "http://evil", "RPM_CONFIGDIR": wsDir, "PYTHONPATH": wsDir,
	} {
		t.Setenv(k, v)
	}
	u.run(true, time.Now())
	got := slurp(out)
	if got == "" {
		t.Fatalf("the fake dnf did not run:\n%s", slurp(u.log))
	}
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if cwd := lines[len(lines)-1]; cwd != "/" {
		t.Errorf("cwd = %q", cwd)
	}
	for _, l := range lines[:len(lines)-1] {
		// PWD, OLDPWD, SHLVL and _ are the shell's own.
		if k, _, _ := strings.Cut(l, "="); !slices.Contains(updateEnv, l) && !slices.Contains([]string{"PWD", "OLDPWD", "SHLVL", "_"}, k) {
			t.Errorf("environment has %q", l)
		}
	}
	cmd := pkgUpdater.updateCmd("upgrade")
	if all := strings.Join(append(append(cmd.Args, cmd.Env...), cmd.Dir, cmd.Path), " "); strings.Contains(all, wsDir) || cmd.Path != "/usr/bin/dnf" {
		t.Errorf("command: %s", all)
	}
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.Credential != nil {
		t.Error("dnf needs root")
	}
	for _, p := range []string{pkgUpdater.osRelease, pkgUpdater.off, pkgUpdater.marker, pkgUpdater.log} {
		if !strings.HasPrefix(p, "/etc/") && !strings.HasPrefix(p, "/var/l") {
			t.Errorf("%s: only root may write where this is", p)
		}
	}
}

// Links are not followed, and a dnf others can change is not run.
func TestUpdateLinksAndOwner(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "victim")
	_ = os.WriteFile(victim, []byte("keep"), 0o644)

	u, calls := fakeUpdater(t, "")
	_ = os.Symlink(victim, u.log)
	u.run(true, time.Now())
	if slurp(victim) != "keep" || slurp(calls) != "" {
		t.Error("the log followed a link")
	}

	u, _ = fakeUpdater(t, "")
	_ = os.Symlink(victim, u.marker)
	u.run(true, time.Now())
	if slurp(victim) != "keep" {
		t.Error("the marker followed a link")
	}

	u, calls = fakeUpdater(t, "")
	_ = os.Chmod(u.dnf, 0o777)
	u.run(true, time.Now())
	if slurp(calls) != "" {
		t.Error("ran a dnf that everybody can write")
	}

	u, calls = fakeUpdater(t, "")
	_ = os.Chmod(filepath.Dir(u.dnf), 0o777)
	u.run(true, time.Now())
	if slurp(calls) != "" {
		t.Error("ran a dnf from a directory that everybody can write")
	}
}

func TestUpdatePriority(t *testing.T) {
	out := filepath.Join(t.TempDir(), "nice")
	// The priority is set right after the start: give it a moment.
	u, _ := fakeUpdater(t, "sleep 0.3; cut -d' ' -f19 /proc/self/stat > "+out+"; cat /proc/self/oom_score_adj >> "+out)
	u.run(true, time.Now())
	if got := slurp(out); got != "19\n900\n" {
		t.Errorf("nice and oom_score_adj = %q", got)
	}
}

func TestStopUpdate(t *testing.T) {
	stopUpdate(time.Second) // nothing runs: returns at once
	u, _ := fakeUpdater(t, "exec sleep 60")
	done := make(chan struct{})
	go func() { u.run(true, time.Now()); close(done) }()
	for i := 0; updatePid.Load() == 0 && i < 400; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	stopUpdate(5 * time.Second)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("dnf still runs")
	}
	if _, err := os.Lstat(u.marker); err == nil {
		t.Error("a stopped run wrote the marker")
	}
}
