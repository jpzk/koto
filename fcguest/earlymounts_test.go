package main

import (
	"testing"

	"golang.org/x/sys/unix"
)

// The guest must mount securityfs so the lockdown level and the active LSM
// list (/sys/kernel/security/{lockdown,lsm}) are inspectable, after sysfs,
// and without suid/dev/exec.
func TestEarlyMountsSecurityfs(t *testing.T) {
	pos := map[string]int{}
	var sec *mountSpec
	ms := earlyMounts()
	for i := range ms {
		if _, dup := pos[ms[i].dst]; dup {
			t.Fatalf("%s mounted twice", ms[i].dst)
		}
		pos[ms[i].dst] = i
		if ms[i].typ == "securityfs" {
			sec = &ms[i]
		}
	}
	if sec == nil {
		t.Fatal("no securityfs mount in earlyMounts")
	}
	if sec.dst != "/sys/kernel/security" || sec.src != "securityfs" {
		t.Fatalf("securityfs mount = %+v, want securityfs on /sys/kernel/security", *sec)
	}
	want := uintptr(unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC)
	if sec.flags&want != want {
		t.Fatalf("securityfs flags %#x lack nosuid|nodev|noexec (%#x)", sec.flags, want)
	}
	// Ordering: every mount must come after the mount that holds its target.
	for _, c := range []struct{ parent, child string }{
		{"/sys", "/sys/kernel/security"},
		{"/sys", "/sys/fs/cgroup"},
		{"/dev", "/dev/pts"},
		{"/dev", "/dev/shm"},
	} {
		p, okp := pos[c.parent]
		ch, okc := pos[c.child]
		if !okp || !okc {
			t.Fatalf("missing %s or %s in earlyMounts", c.parent, c.child)
		}
		if p >= ch {
			t.Errorf("%s (#%d) must be mounted before %s (#%d)", c.parent, p, c.child, ch)
		}
	}
}
