package main

// ctl_endpoint.go: per-session ctl endpoints.
//
// /workspace/.cs/ctl is shared by every chat session of the group, so the
// daemon could only learn who wrote a line from the line itself (a "session"
// key the prompt may or may not include). Each session therefore also gets
// its own FIFO, /workspace/.cs/ctl.d/<session> ("default" for the default
// session), created when the session's first turn starts (default at boot)
// and exported to that turn as KOTO_CTL. A forwarder per FIFO stamps
// CtlRequest.endpoint_session, which the daemon treats as authoritative
// (daemon/ctl_endpoint.go: omitted session filled in, a disagreeing one
// refused). Responses still go to the shared ctl.out.
//
// ctl.d is root-owned 0755, so the worker cannot unlink, rename or replace
// the FIFOs (unlike ctl, which sits in the worker-owned .cs). Each FIFO is
// worker-owned 0644 so the worker can write it. This is not a security
// boundary between sessions (all of them run as the same uid and can write
// any FIFO here); it makes the origin independent of what the prompt writes.

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"golang.org/x/sys/unix"
)

// ctlEndpointMax bounds the forwarders (one goroutine and descriptor each).
// A session past the cap gets no KOTO_CTL and its tools fall back to the
// shared ctl, which still works (session from JSON).
const ctlEndpointMax = 64

var (
	ctlEPMu sync.Mutex
	ctlEPs  = map[string]string{} // session -> FIFO path
	// The daemon's session charset (daemon/sessions.go sessionNameRE).
	ctlSessRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	// ctlDial connects a forwarder to the host ctl port. Test seam.
	ctlDial = func() *vconn { return dialRetry(portCtl) }
	// ctlOutPath is the shared reply file every forwarder appends to. Test seam.
	ctlOutPath = filepath.Join(csDir, "ctl.out")
	// ctlEndpointDirPath is where the per-session FIFOs live. Test seam.
	ctlEndpointDirPath = filepath.Join(csDir, "ctl.d")
	// ctlEndpointPump runs the forwarder. Test seam.
	ctlEndpointPump = ctlPump
)

func ctlEndpointDir() string { return ctlEndpointDirPath }

// ensureCtlEndpoint makes sure sess has its FIFO and forwarder and returns
// the FIFO path, or "" when it cannot (bad name, cap reached, setup failed).
func ensureCtlEndpoint(sess string) string {
	sess = sessionFileName(sess)
	if !ctlSessRE.MatchString(sess) {
		return ""
	}
	ctlEPMu.Lock()
	defer ctlEPMu.Unlock()
	if p, ok := ctlEPs[sess]; ok {
		return p
	}
	if len(ctlEPs) >= ctlEndpointMax {
		logf("ctl.d: %d endpoints open; session %q uses the shared ctl", len(ctlEPs), sess)
		return ""
	}
	dir := ctlEndpointDir()
	if err := ensureDirNoFollow(dir, 0o755, 0, 0, true); err != nil {
		logf("ctl.d: %v", err)
		return ""
	}
	dfd, err := openDirNoFollow(dir)
	if err != nil {
		logf("ctl.d open: %v", err)
		return ""
	}
	defer unix.Close(dfd)
	var st unix.Stat_t
	if err := unix.Fstatat(dfd, sess, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && st.Mode&unix.S_IFMT != unix.S_IFIFO {
		_ = unix.Unlinkat(dfd, sess, 0)
	}
	if err := unix.Mkfifoat(dfd, sess, 0o644); err != nil && !errors.Is(err, unix.EEXIST) {
		logf("ctl.d mkfifo %s: %v", sess, err)
		return ""
	}
	_ = unix.Fchmodat(dfd, sess, 0o644, 0)
	if os.Geteuid() == 0 {
		_ = unix.Fchownat(dfd, sess, workerUID, workerGID, unix.AT_SYMLINK_NOFOLLOW)
	}
	// O_RDWR: this process holds a writer too, so the reader never sees EOF
	// between writers (same as the shared ctl).
	fd, err := unix.Openat(dfd, sess, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		logf("ctl.d open %s: %v", sess, err)
		return ""
	}
	path := filepath.Join(dir, sess)
	ctlEPs[sess] = path
	go ctlEndpointPump(os.NewFile(uintptr(fd), "ctl-"+sess), sess)
	return path
}
