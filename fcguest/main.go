package main

// fc-agent — PID 1 inside a koto Firecracker microVM.
//
// The guest has NO network device; this agent is the sole bridge between the
// in-guest sidecar loop (sidecar/entrypoint.sh, byte-identical to the podman
// runtime) and the daemon, over one virtio-vsock device:
//
//   guest → host (agent dials CID 2)
//     9000  per-connection TCP bridge: the agent listens on
//           127.0.0.1:18888 and forwards each accepted connection to host
//           vsock 9000 (the daemon splices it into the group's proxy port).
//           ANTHROPIC_BASE_URL points at 18888.
//     9001  log stream: /workspace/.cs/log is a FIFO in the guest (NOT a
//           regular file — persistence lives host-side); the agent forwards
//           its bytes to the daemon, which appends them to the host log.
//     9002  ctl plane: /workspace/.cs/ctl FIFO lines forwarded up; response
//           lines appended to /workspace/.cs/ctl.out. Same file interface
//           the podman sidecar sees.
//
//   host → guest (daemon does hybrid-vsock "CONNECT 10000")
//     10000 agent RPC: init / msg / exec / exec_stream / run_script /
//           shutdown. One JSON line request; JSON line response
//           (exec_stream: raw output; run_script: framed output).
//
// As PID 1 the agent also owns early boot (mounts, loopback up, the /dev/vdb
// workspace mount — which formats the device only when it is provably blank,
// see mountWorkspace) and zombie reaping. All children are
// started via startTracked() so the central wait4(-1) reaper can route exit
// statuses back to whoever is waiting (Go's per-cmd Wait would race a
// global reaper).

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"koto-protocol/pb"

	"golang.org/x/sys/unix"
)

const (
	hostCID   = 2
	portProxy = 9000
	portLog   = 9001
	portCtl   = 9002
	// portLogSlot carries the per-slot turn streams. A group runs up to
	// groupSlots turns at once and the marker grammar is a block state
	// machine, so each concurrent turn needs its own stream or their frames
	// interleave mid-block. One connection per slot, each opening with a
	// "<slot>\n" header line.
	portLogSlot = 9004
	// portMcp: the host MCP gateway for this group (on unless the daemon runs
	// with KOTO_MCP_GATEWAY=0; only while the group has an effective grant).
	// The in-guest bridge 127.0.0.1:guestMcpTCP forwards each connection here.
	portMcp = 9005
	// guestSlots must equal the daemon's groupSlots (daemon/queue.go): the
	// daemon picks the slot, this side owns the FIFO it names.
	guestSlots    = 10
	portAgent     = 10000
	guestProxyTCP = 18888
	guestMcpTCP   = 18889

	wsDev = "/dev/vdb"
	wsDir = "/workspace"
	csDir = "/workspace/.cs"

	workerUID = 1000
	workerGID = 1000
)

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[fc-agent] "+format+"\n", args...)
}

func main() {
	// PID 1 starts with an empty environment; every exec.Command below (and
	// the reaper's children) needs a sane PATH.
	_ = os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	if os.Getpid() == 1 {
		bootImage()
		earlyInit()
	}
	go reaper()
	if err := mountWorkspace(); err != nil {
		logf("FATAL workspace: %v", err)
		// Without a workspace nothing works; stay up so the console shows
		// the error instead of a kernel panic (we're init).
		select {}
	}
	setupCS()
	initWorkerReg()
	loopbackUp()
	go proxyBridge()
	go mcpBridge()
	go ctlForward()
	ensureCtlEndpoint("default") // ctl_endpoint.go; named sessions on their first turn
	agentServer()                // blocks
}

// ---- early boot -------------------------------------------------------------

// mountSpec is one early-boot mount. earlyMounts is the ordered plan
// earlyInit runs: each target is created (best effort) and then mounted.
type mountSpec struct {
	src, dst, typ string
	flags         uintptr
	data          string
}

// earlyMounts — order matters: /sys before anything under it, devtmpfs
// before /dev/pts and /dev/shm (they live on it).
//
// securityfs (/sys/kernel/security) is where the LSMs publish their state:
// /sys/kernel/security/lockdown shows the guest's lockdown level
// ([confidentiality]) and the active LSM list. Without it the hardening the
// kernel enforces is invisible to anyone inspecting a group. Read-mostly:
// lockdown only accepts raising its level, never lowering it.
func earlyMounts() []mountSpec {
	const nsx = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	return []mountSpec{
		{"proc", "/proc", "proc", 0, ""},
		{"sysfs", "/sys", "sysfs", 0, ""},
		{"securityfs", "/sys/kernel/security", "securityfs", nsx, ""},
		{"devtmpfs", "/dev", "devtmpfs", 0, ""},
		{"tmpfs", "/tmp", "tmpfs", 0, "mode=1777"},
		{"tmpfs", "/run", "tmpfs", 0, "mode=755"},
		{"devpts", "/dev/pts", "devpts", 0, ""},
		{"tmpfs", "/dev/shm", "tmpfs", 0, "mode=1777"},
		{"cgroup2", "/sys/fs/cgroup", "cgroup2", 0, ""},
	}
}

func earlyInit() {
	for _, m := range earlyMounts() {
		// Best effort: sysfs/securityfs directories are created by the kernel
		// and refuse mkdir; the mount below reports what actually matters.
		_ = os.MkdirAll(m.dst, 0o755)
		if err := unix.Mount(m.src, m.dst, m.typ, m.flags, m.data); err != nil && err != unix.EBUSY {
			logf("mount %s: %v", m.dst, err)
		}
	}
	// /dev/net/tun for the L3 TAP (internet=full). With CONFIG_TUN=y devtmpfs
	// usually auto-creates it, but create it defensively so netUp never trips
	// on a missing node (harmless if it already exists).
	_ = os.MkdirAll("/dev/net", 0o755)
	if _, err := os.Stat("/dev/net/tun"); os.IsNotExist(err) {
		if err := unix.Mknod("/dev/net/tun", unix.S_IFCHR|0o666, int(unix.Mkdev(10, 200))); err != nil {
			logf("mknod /dev/net/tun: %v", err)
		}
	}
	// 0666 (not 0600): the L3 TAP (netUp, root) and rootless podman's pasta
	// (node) both open this cloning device. devtmpfs may pre-create it 0600.
	_ = os.Chmod("/dev/net/tun", 0o666)
	// Rootless-podman prereqs (the guest ships podman; the agent/entrypoint runs
	// containers as node). /dev/fuse → fuse-overlayfs storage; cgroup2 →
	// resource accounting; /run/user/1000 → podman's XDG_RUNTIME_DIR.
	if _, err := os.Stat("/dev/fuse"); os.IsNotExist(err) {
		if err := unix.Mknod("/dev/fuse", unix.S_IFCHR|0o666, int(unix.Mkdev(10, 229))); err != nil {
			logf("mknod /dev/fuse: %v", err)
		}
	}
	_ = os.Chmod("/dev/fuse", 0o666) // devtmpfs auto-creates it 0600 root; node needs it
	// rootless podman/fuse-overlayfs want mount propagation shared on / so
	// container mounts propagate correctly (else "/ is not a shared mount").
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_SHARED, ""); err != nil {
		logf("make-rshared /: %v", err)
	}
	// XDG_RUNTIME_DIR for rootless podman: /run/user must be world-traversable
	// (0755) so node can reach its own 0700 /run/user/1000.
	_ = os.MkdirAll("/run/user", 0o755)
	if err := os.Mkdir("/run/user/1000", 0o700); err == nil || os.IsExist(err) {
		_ = os.Chown("/run/user/1000", workerUID, workerGID)
	}
	_ = unix.Sethostname([]byte("koto-vm"))
}

// wsBlankProbe is how much of the device must be zero for it to count as never
// written. A freshly truncated sparse image reads as zeros throughout; an ext4
// filesystem has its primary superblock at offset 1024 and its group
// descriptors right behind it, so a megabyte is far more than enough to tell
// the two apart — and unlike a bare magic-number check it also refuses to
// declare "blank" a device whose superblock is damaged but whose data is not.
const wsBlankProbe = 1 << 20

// workspaceIsBlank reports whether the device has never been written: the only
// state in which formatting it destroys nothing.
func workspaceIsBlank(dev string) (bool, error) {
	f, err := os.Open(dev)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, wsBlankProbe)
	if _, err := io.ReadFull(f, buf); err != nil {
		// Short read means the device is smaller than the probe, which no
		// workspace image is. Refuse to guess rather than call it blank.
		return false, fmt.Errorf("read %s: %w", dev, err)
	}
	for _, b := range buf {
		if b != 0 {
			return false, nil
		}
	}
	return true, nil
}

// mountWorkspace mounts the group's persistent disk, and REFUSES to reformat a
// device that has anything on it (audit M138).
//
// This used to run `mkfs.ext4 -F` on any non-nil error from the first mount,
// which turned every transient or recoverable mount failure into permanent loss
// of the group's whole workspace: the conversation transcripts, the pinned
// claude session ids, the agent's memory, its jobs, its uploads and whatever the
// user put there. A dirty journal, a kernel without ext4, a wrong flag, an
// e2fsck-able inconsistency — all of them read as "no filesystem here" and all
// of them were answered by destroying the filesystem that was there.
//
// The host already formats a new image before the VM ever sees it
// (fcEnsureWorkspaceImg runs mkfs.ext4 on it, with -d to migrate an old
// workspace in), so a blank device reaching this point means the host's own
// format did not happen. That is the one case where formatting here is both
// necessary and free of consequence, and it is now the only case.
//
// Everything else gets e2fsck and a second attempt. If that does not produce a
// mountable filesystem the boot FAILS, loudly: an unbootable group whose data is
// intact is recoverable by the operator (backup superblocks, a sandboxed fsck,
// a copy of the image), and a booted group whose data was just erased is not.
func mountWorkspace() error {
	_ = os.MkdirAll(wsDir, 0o755)
	// nosuid,nodev: /workspace is node-writable and root-side code reads
	// under it; a setuid binary or device node there must not be one latent
	// bug away from mattering (audit L11). Every mount attempt below carries
	// the same flags — the old retry-after-mkfs dropped them, so a workspace
	// that had just been reformatted also came back without the hardening.
	const wsMountFlags = unix.MS_NOSUID | unix.MS_NODEV
	err := unix.Mount(wsDev, wsDir, "ext4", wsMountFlags, "")
	if err != nil {
		blank, perr := workspaceIsBlank(wsDev)
		if perr != nil {
			return fmt.Errorf("mount %s: %v; refusing to format because the device could not be examined: %w", wsDev, err, perr)
		}
		if !blank {
			logf("mount %s: %v — the device is NOT blank, so it will not be reformatted; running e2fsck", wsDev, err)
			// -p fixes what can be fixed without asking; -f forces the check
			// even on a filesystem marked clean, which a failed mount makes a
			// claim worth doubting. A non-zero exit here is normal (1 = errors
			// were corrected), so the retry decides, not the status.
			out, ferr := exec.Command("e2fsck", "-p", "-f", wsDev).CombinedOutput()
			logf("e2fsck %s: %v: %s", wsDev, ferr, bytes.TrimSpace(out))
			if err = unix.Mount(wsDev, wsDir, "ext4", wsMountFlags, ""); err != nil {
				return fmt.Errorf("mount %s failed and e2fsck did not repair it: %w — "+
					"the workspace has NOT been reformatted; recover a COPY of "+
					"groups/<g>/workspace.img in a sandbox (unprivileged container, no "+
					"credentials mounted) or move it aside to start fresh", wsDev, err)
			}
			logf("mount %s: recovered by e2fsck", wsDev)
		} else {
			logf("mount %s: %v — the device is blank, formatting", wsDev, err)
			if out, merr := exec.Command("mkfs.ext4", "-F", "-q", wsDev).CombinedOutput(); merr != nil {
				return fmt.Errorf("mkfs.ext4: %v: %s", merr, bytes.TrimSpace(out))
			}
			if err = unix.Mount(wsDev, wsDir, "ext4", wsMountFlags, ""); err != nil {
				return fmt.Errorf("mount after mkfs: %w", err)
			}
		}
	}
	// The host grows a disk by extending the backing file only; grow the
	// filesystem into it here, online. Best effort: never blocks boot.
	growWorkspace(wsDev)
	// entrypoint.sh runs as uid 1000 with HOME=/workspace; a root-owned
	// mount root would break every write.
	var st unix.Stat_t
	if unix.Lstat(wsDir, &st) == nil && st.Uid != workerUID {
		_ = chownNoFollow(wsDir, workerUID, workerGID)
	}
	return nil
}

// setupCS creates the .cs control files. `log`, the per-slot `log.<n>`, `in`
// and `ctl` are FIFOs here (consume-once transport; durable copies live
// host-side). A stale regular `log` file — e.g. a workspace image migrated
// from the podman runtime — is replaced.
func setupCS() {
	// .cs must be a real directory under /workspace, not whatever the worker
	// left in its place.
	//
	// /workspace is worker-owned and PERSISTS across boots, so uid 1000 can
	// remove .cs and drop a symlink there before the next one. Every call
	// below then operates on a pathname that resolves wherever that link
	// points, as PID 1: MkdirAll, Chown, Mkfifo and OpenFile would chown a
	// directory of the worker's choosing to the worker, and create or replace
	// `ctl` and `ctl.out` inside it (audit M118). /run is the obvious target —
	// it is a tmpfs the agent set up, and handing it to uid 1000 is a
	// guest-local escalation from worker to what PID 1 controls.
	//
	// The rootfs being read-only bounds this (nothing under / can be changed)
	// and KVM bounds it further — but "no path to root" is what root=no
	// promises inside the guest, and this was one.
	//
	// Every step below goes through the no-follow helpers (nofollow.go): the
	// same applies to memory/ and .tmp/, which the worker can equally replace
	// with a link (audit vuln-guest VG-1).
	if err := ensureDirNoFollow(csDir, 0o755, workerUID, workerGID, true); err != nil {
		logf("FATAL %s could not be established as a directory: %v", csDir, err)
		return
	}
	// Only the ctl FIFO remains: turns are delivered over the agent RPC and
	// their output leaves as TurnFrames (turn.go); no in/log FIFOs.
	if dfd, err := openDirNoFollow(csDir); err != nil {
		logf("open %s: %v", csDir, err)
	} else {
		for _, name := range []string{"ctl"} {
			var st unix.Stat_t
			if err := unix.Fstatat(dfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && st.Mode&unix.S_IFMT != unix.S_IFIFO {
				_ = unix.Unlinkat(dfd, name, 0)
			}
			if err := unix.Mkfifoat(dfd, name, 0o644); err != nil && !errors.Is(err, unix.EEXIST) {
				logf("mkfifo %s: %v", filepath.Join(csDir, name), err)
			}
			if os.Geteuid() == 0 {
				_ = unix.Fchownat(dfd, name, workerUID, workerGID, unix.AT_SYMLINK_NOFOLLOW)
			}
		}
		unix.Close(dfd)
	}
	out := filepath.Join(csDir, "ctl.out")
	f, err := openCtlOut(out, os.O_CREATE|os.O_WRONLY)
	if err != nil {
		// Not a regular file (the worker left a FIFO or a symlink) — replace
		// it, then try once more. A FIFO here is the interesting case: see
		// openCtlOut.
		logf("ctl.out unusable (%v) — replacing it", err)
		if dfd, derr := openDirNoFollow(csDir); derr == nil {
			_ = unix.Unlinkat(dfd, "ctl.out", 0) // the entry itself, never a link target
			unix.Close(dfd)
		}
		f, err = openCtlOut(out, os.O_CREATE|os.O_WRONLY)
	}
	if err == nil {
		if os.Geteuid() == 0 {
			_ = f.Chown(workerUID, workerGID)
		}
		f.Close()
	}
	if err := ensureDirNoFollow(filepath.Join(wsDir, "memory"), 0o755, workerUID, workerGID, false); err != nil {
		logf("memory dir: %v", err)
	}
	// Writable TMPDIR on the workspace disk (podman stages image blobs here;
	// /var/tmp is on the read-only rootfs). See entrypointEnviron.
	if err := ensureDirNoFollow(filepath.Join(wsDir, ".tmp"), 0o700, workerUID, workerGID, false); err != nil {
		logf(".tmp dir: %v", err)
	}
}

// loopbackUp brings lo up so the in-guest TCP proxy bridge (127.0.0.1:18888)
// is reachable. Kernel does not raise lo on its own.
func loopbackUp() {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		logf("loopback socket: %v", err)
		return
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		logf("loopback ifreq: %v", err)
		return
	}
	ifr.SetUint16(unix.IFF_UP | unix.IFF_LOOPBACK | unix.IFF_RUNNING)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		logf("loopback up: %v", err)
	}
}

// ---- child tracking / PID-1 reaping -----------------------------------------

// PID 1 receives every orphan's SIGCHLD, so a single wait4(-1) loop reaps
// everything. Children we care about register a channel; untracked pids
// (double-forked orphans from tool subprocesses) are silently reaped —
// that's the catatonit role in the podman runtime.
var (
	trackMu sync.Mutex
	tracked = map[int]chan unix.WaitStatus{}
)

func reaper() {
	for {
		var ws unix.WaitStatus
		pid, err := unix.Wait4(-1, &ws, 0, nil)
		if err == unix.ECHILD {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if err != nil || pid <= 0 {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		onReaped(pid, ws)
	}
}

// onReaped routes a reaped pid's status to its tracker and drops its
// turn-worker registry entry (workerreg.go) under the same lock that added it.
func onReaped(pid int, ws unix.WaitStatus) {
	trackMu.Lock()
	ch := tracked[pid]
	delete(tracked, pid)
	unregisterWorkerLocked(pid)
	trackMu.Unlock()
	if ch != nil {
		ch <- ws
	}
}

// startTracked launches a command and returns (pid, exit-status channel).
// The child gets its own process group so timeouts/cancellation can kill the
// whole tree, mirroring entrypoint.sh's `timeout -s KILL` group-kill.
//
// Skipped when the caller already asked for Setsid: setsid() already makes
// the child its own process group leader (pgid == pid) as a side effect, and
// POSIX forbids a session leader from changing its own process group —
// forcing Setpgid too makes the child's fork/exec fail outright with EPERM
// (found the hard way via handleShellAttach, which needs Setsid to detach
// the tmux client from fc-agent's own session). killGroup(pid, ...) still
// works identically either way, since the pgid already equals pid.
func startTracked(cmd *exec.Cmd) (int, chan unix.WaitStatus, error) {
	return startTrackedSession(cmd, "")
}

// startTrackedSession is startTracked that also registers the child as
// session sess's turn worker (workerreg.go) while trackMu is held, so the
// reaper cannot reap it before it is listed. sess "" registers nothing.
func startTrackedSession(cmd *exec.Cmd, sess string) (int, chan unix.WaitStatus, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if !cmd.SysProcAttr.Setsid {
		cmd.SysProcAttr.Setpgid = true
	}
	ch := make(chan unix.WaitStatus, 1)
	trackMu.Lock()
	if err := cmd.Start(); err != nil {
		trackMu.Unlock()
		return 0, nil, err
	}
	pid := cmd.Process.Pid
	tracked[pid] = ch
	registerWorkerLocked(pid, sess)
	trackMu.Unlock()
	// Release the Process so Go's runtime doesn't also try to wait it.
	_ = cmd.Process.Release()
	return pid, ch, nil
}

func killGroup(pid int, sig syscall.Signal) { _ = unix.Kill(-pid, sig) }

// ---- vsock helpers -----------------------------------------------------------

// vconn adapts a raw AF_VSOCK fd to io.ReadWriteCloser via os.File (the fd
// is pollable, so File read/write park goroutines properly). net.Conn niceties
// (deadlines) aren't needed in the guest.
type vconn struct{ *os.File }

func vsockDial(port uint32) (*vconn, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.Connect(fd, &unix.SockaddrVM{CID: hostCID, Port: port}); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return &vconn{os.NewFile(uintptr(fd), fmt.Sprintf("vsock:%d", port))}, nil
}

func vsockListen(port uint32) (int, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		unix.Close(fd)
		return -1, err
	}
	if err := unix.Listen(fd, 16); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func vsockAcceptLoop(port uint32, handle func(*vconn)) {
	lfd, err := vsockListen(port)
	if err != nil {
		logf("vsock listen %d: %v", port, err)
		return
	}
	for {
		nfd, sa, err := unix.Accept(lfd)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			logf("vsock accept %d: %v", port, err)
			return
		}
		// Every listener here is host-facing, and the agent RPC on 10000 is
		// unauthenticated and execs as guest root — so a peer that is not the
		// host is a worker reaching for root, which would defeat root=no.
		// Nothing in-guest can reach vsock today (the kernel build refuses
		// CONFIG_VSOCKETS_LOOPBACK, audit I1); this makes that a backstop
		// rather than the only defense, since the kernel is an asset an
		// operator can replace.
		if vm, ok := sa.(*unix.SockaddrVM); !ok || vm.CID != hostCID {
			logf("vsock %d: refusing non-host peer %v", port, sa)
			unix.Close(nfd)
			continue
		}
		go handle(&vconn{os.NewFile(uintptr(nfd), fmt.Sprintf("vsock-acc:%d", port))})
	}
}

func dialRetry(port uint32) *vconn {
	for {
		c, err := vsockDial(port)
		if err == nil {
			return c
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ---- bridges -----------------------------------------------------------------

// proxyBridge: in-guest TCP endpoint for the Anthropic/Venice client. Each
// accepted connection becomes one vsock connection to the daemon, which
// splices it into the group's credential-injecting proxy port.
func proxyBridge() { tcpBridge("proxy", guestProxyTCP, portProxy) }

// mcpBridge: in-guest endpoint for MCP clients (claude --mcp-config points at
// http://127.0.0.1:18889/mcp/<conn>). Each connection becomes one vsock
// connection to the daemon's per-group MCP gateway, which decides what this
// group may see and call; the upstream URL and credential stay on the host.
// When the daemon runs without the gateway there is no host listener and
// every connection is closed at once.
func mcpBridge() { tcpBridge("mcp", guestMcpTCP, portMcp) }

func tcpBridge(name string, tcpPort int, vport uint32) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", tcpPort))
	if err != nil {
		logf("%s bridge listen: %v", name, err)
		return
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			v, err := vsockDial(vport)
			if err != nil {
				c.Close()
				return
			}
			spliceRW(c, v)
		}()
	}
}

func spliceRW(a io.ReadWriteCloser, b io.ReadWriteCloser) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	<-done
	a.Close()
	b.Close()
	<-done
}

// ctlForward pumps ctl FIFO lines to host vsock 9002 and appends each
// response line to ctl.out — preserving the podman-era file interface for
// the agent inside (prompts/global.md documents ctl/ctl.out paths).
func ctlForward() {
	fd, err := unix.Open(filepath.Join(csDir, "ctl"), unix.O_RDWR, 0)
	if err != nil {
		logf("ctl fifo open: %v", err)
		return
	}
	ctlPump(os.NewFile(uintptr(fd), "ctl-fifo"), "")
}

// ctlPump forwards one ctl FIFO. endpoint is the chat session a per-session
// FIFO belongs to (ctl_endpoint.go), "" for the shared legacy ctl; it is
// stamped on every request, overwriting whatever the parse produced.
func ctlPump(fifo *os.File, endpoint string) {
	r := bufio.NewReaderSize(fifo, 64*1024)
	var conn *vconn
	var connR *bufio.Reader
	errs := 0
	for {
		line, over, rerr := readCtlLine(r)
		if over {
			// An oversized record USED to end the forwarder for good: the
			// scanner returned false with ErrTooLong, the loop exited without
			// checking sc.Err(), and the FIFO's only reader was gone — so every
			// later notification, job_done and report from this guest went
			// nowhere until the VM was restarted, and writers blocked on a pipe
			// nobody was draining. The worker owns this FIFO, so writing one
			// long line was the whole attack (audit 2026-09-11 L1).
			logf("ctl: discarding a control record over %d bytes", ctlLineMax)
			appendCtlOut(ctlErrorJSON(fmt.Errorf("control record exceeds %d bytes", ctlLineMax)))
			continue
		}
		if rerr != nil {
			// The FIFO is held open O_RDWR by this process, so there is no EOF
			// to reach: any error here is unexpected. Ride it out rather than
			// exiting — but not forever, since a spin on a broken descriptor
			// would be its own denial of service.
			if errs++; errs > ctlReadErrMax {
				logf("FATAL ctl fifo unreadable after %d attempts: %v", errs, rerr)
				return
			}
			logf("ctl fifo read: %v", rerr)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		errs = 0
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		// Validate in the guest: a line that doesn't fit the schema is
		// answered here and never framed — the daemon only ever decodes
		// well-formed CtlRequests off this port.
		req, err := ctlRequestFromJSON(line)
		if err != nil {
			// An ask's error still carries its nonce: cs-ask matches on it.
			appendCtlOut(withAskNonce(ctlErrorJSON(err), rawAskNonce(line)))
			continue
		}
		req.EndpointSession = endpoint
		if req.GetAsk() != nil {
			// A decision request blocks until the operator answers: its own
			// connection, so every other ctl verb keeps flowing (ctl.go).
			startCtlAsk(req)
			continue
		}
		// One retry on a stale connection: redial and resend.
		for attempt := 0; attempt < 2; attempt++ {
			if conn == nil {
				conn = ctlDial()
				connR = bufio.NewReader(conn)
			}
			if err := writeFrame(conn, req); err != nil {
				conn.Close()
				conn = nil
				continue
			}
			resp := &pb.CtlResponse{}
			if err := readFrame(connR, frameMaxHost, resp); err != nil {
				conn.Close()
				conn = nil
				continue
			}
			appendCtlOut(ctlResponseJSON(resp))
			break
		}
	}
}

// ctlLineMax bounds one control record, and ctlReadErrMax how many consecutive
// read failures the forwarder rides out before giving up (audit 2026-09-11 L1).
const (
	ctlLineMax    = 1 << 20
	ctlReadErrMax = 100
)

// readCtlLine reads one newline-terminated control record. An oversized record
// is DISCARDED through its terminator and reported as over=true, so the stream
// resynchronises on the next line instead of the forwarder dying — the previous
// reader was a bufio.Scanner, whose ErrTooLong ends the iteration permanently
// and leaves the rest of the record in the pipe either way.
func readCtlLine(r *bufio.Reader) (line []byte, over bool, err error) {
	for {
		chunk, rerr := r.ReadSlice('\n')
		if len(chunk) > 0 {
			if !over && len(line)+len(chunk) > ctlLineMax {
				over, line = true, nil // stop accumulating; keep draining
			}
			if !over {
				line = append(line, chunk...)
			}
		}
		if rerr == bufio.ErrBufferFull {
			continue // a long line arriving in buffer-sized pieces
		}
		if rerr != nil {
			return nil, over, rerr
		}
		return line, over, nil
	}
}

var ctlOutMu sync.Mutex

func appendCtlOut(line []byte) {
	ctlOutMu.Lock()
	defer ctlOutMu.Unlock()
	f, err := openCtlOut(ctlOutPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(line)
}

// openCtlOut opens the ctl response file, refusing anything that is not a
// plain regular file.
//
// .cs is chowned to the worker, so uid 1000 can unlink ctl.out and put a FIFO
// there. Opening an existing FIFO write-only BLOCKS until someone opens the
// read end — which at boot means setupCS never returns and the agent RPC and
// ctl forwarder never start, and at runtime means the single response loop
// stops answering (audit M120). O_NONBLOCK makes that open fail instead, and
// fstat on the resulting descriptor rejects a FIFO, device or directory that
// got there another way. The open goes through openFileNoFollow (nofollow.go):
// a symlink in ANY component is refused, not only the final one, so a worker
// that swaps .cs itself for a link cannot aim root's create/append elsewhere
// (VG-1). O_NONBLOCK is cleared afterwards: it affects subsequent writes on
// the descriptor, and a regular file should be written the ordinary blocking
// way.
func openCtlOut(path string, flag int) (*os.File, error) {
	return openFileNoFollow(path, flag, 0o644)
}

// ---- agent RPC server ----------------------------------------------------------

// Requests arrive as one framed protocol/guest.proto AgentRequest per
// connection (see agentServer); the response is one framed AgentResponse,
// or a per-op stream.
func reply(c *vconn, v *pb.AgentResponse) {
	_ = writeFrame(c, v)
}

func replyOK(c *vconn) { reply(c, &pb.AgentResponse{Ok: true}) }

func replyErr(c *vconn, err error) {
	reply(c, &pb.AgentResponse{Ok: false, Error: err.Error()})
}

func agentServer() { vsockAcceptLoop(portAgent, agentHandle) }

// agentHandle serves one agent connection: one request frame, then its op.
// Split out of agentServer so the ReadFile e2e (readfile_e2e_test.go) drives
// the real dispatch over a unix socket instead of vsock.
func agentHandle(c *vconn) {
	defer c.Close()
	r := bufio.NewReader(c)
	req := &pb.AgentRequest{}
	if err := readFrame(r, frameMaxHost, req); err != nil {
		return
	}
	switch op := req.Op.(type) {
	case *pb.AgentRequest_Init:
		handleInit(c, op.Init)
	case *pb.AgentRequest_Msg:
		handleMsg(c, op.Msg)
	case *pb.AgentRequest_Exec:
		handleExec(c, op.Exec.Script)
	case *pb.AgentRequest_ExecStream:
		handleExecStream(c, op.ExecStream.Script)
	case *pb.AgentRequest_RunScript:
		handleRunScript(c, op.RunScript.Script)
	case *pb.AgentRequest_ShellAttach:
		// Unlike every other op, the host keeps writing to this
		// connection after the request frame (stdin/resize frames for as
		// long as the session stays attached), so reads must continue
		// on the SAME bufio.Reader `r` used to read the request, not a
		// fresh read on `c`: `r` may already have buffered bytes past the
		// request frame, and reading `c` directly would drop them.
		handleShellAttach(c, r, op.ShellAttach)
	case *pb.AgentRequest_ReadFile:
		handleReadFile(c, op.ReadFile)
	case *pb.AgentRequest_ReadChunk:
		handleReadChunk(c, op.ReadChunk)
	case *pb.AgentRequest_PutFile:
		// The file follows the request: read on in r, as for ShellAttach.
		handlePutFile(c, r, op.PutFile, csDir)
	case *pb.AgentRequest_Shutdown:
		replyOK(c)
		c.Close()
		shutdown()
	default:
		replyErr(c, fmt.Errorf("unknown op %T", req.Op))
	}
}

// ---- init: ports + entrypoint -----------------------------------------------

var (
	initMu           sync.Mutex
	entrypointUp     bool
	netStarted       bool
	rootEnabled      bool
	provisionStarted bool
	portsUp          = map[int]bool{}
)

func handleInit(c *vconn, req *pb.InitReq) {
	initMu.Lock()
	defer initMu.Unlock()
	// Hostname carries the group identity (koto-vm-<group>) so shell
	// prompts, tmux status lines, and anything else showing \h identify
	// WHICH group's VM you're in — every guest otherwise looks like the
	// boot-time default "koto-vm" (earlyInit). The name is daemon-validated
	// ([a-z0-9][a-z0-9_-]{0,31}), so 8+32 bytes stays under the 64-byte
	// kernel limit; idempotent across re-inits.
	if req.Group != "" {
		_ = unix.Sethostname([]byte("koto-vm-" + req.Group))
	}
	// internet=full: bring up the L3 TAP once, before the entrypoint starts,
	// so the first turn already has a route.
	if req.Net == "l3" && !netStarted {
		if err := netUp(); err != nil {
			logf("l3 net up: %v", err)
		} else {
			netStarted = true
		}
	}
	// config root=yes: writable-persistent root dirs + passwordless sudo for
	// node. Idempotent (guarded), done before the entrypoint starts so the
	// first turn already has it.
	if req.Root && !rootEnabled {
		if err := enableRoot(); err != nil {
			logf("enable root: %v", err)
		} else {
			rootEnabled = true
		}
	}
	// image mode, root=no: the sys upper persists across boots, so a sudo
	// grant written while the group had root=yes would survive the downgrade.
	// Remove koto's own grant (exact content only; anything else is the
	// image's or the operator's).
	if !req.Root && imageMode != nil {
		revokeImageSudo(imageSudoers)
	}
	// Before provision.sh and anything else that can start a job: what is marked
	// running now is from an earlier boot.
	if !entrypointUp {
		entrypointUp = true
		reconcileOrphanJobs(filepath.Join(csDir, "jobs"))
	}
	// The package update (pkgupdate.go) comes first, provision.sh waits for it.
	// First boot of a base: provision.sh, after net + posture are settled.
	// An l3 request whose netUp failed waits for a later InitReq that brings
	// the route up (coderabbit r5): a route-less run would fail its installs
	// and, with provisionStarted already set, never be retried this boot.
	if shouldProvision(req.Net, netStarted, provisionStarted) {
		provisionStarted = true
		provisionOnce(req.Root, updatePackages(netStarted))
	}
	// config kvm=yes: the host left VMX/SVM in this vCPU's CPUID, so the
	// built-in KVM registered /dev/kvm — but devtmpfs creates it root-only and
	// there is no udev. 0666, as Fedora's udev rule has it, so node (the agent,
	// rootless podman --device, a nested firecracker) can open it. kvm=no
	// boots with the bits masked, so the node never appears. Idempotent.
	if req.Kvm {
		if err := os.Chmod("/dev/kvm", 0o666); err != nil {
			logf("kvm=yes: %v (host nested virtualization off?)", err)
		}
	}
	for _, p32 := range req.Ports {
		p := int(p32)
		if p < 1024 || p > 65535 || portsUp[p] {
			continue
		}
		portsUp[p] = true
		go portBridge(uint32(p))
	}
	// Apply the init env to the agent (PID 1) itself so exec/exec_stream
	// children inherit it too — not just entrypoint.sh. This is what makes a
	// full-internet group's HTTP_PROXY visible to daemon-driven tooling and
	// keeps `env` observable for debugging. Idempotent across re-inits.
	for k, v := range req.Env {
		_ = os.Setenv(k, v)
	}
	initEnvMu.Lock()
	initEnv = req.Env
	initEnvMu.Unlock()
	replyOK(c)
}

// enableRoot applies the root=yes profile: make root *useful*, not just
// reachable. The root drive is the shared golden rootfs, attached read-only, so
// instead of writing it we mount an overlayfs on each directory a package
// manager touches (/usr /etc /var /opt), with the upper layer on the per-group
// workspace disk (/workspace/.rootovl) — `sudo dnf install` (and npm -g, and
// anything else that writes those trees) works and PERSISTS across restarts,
// while the golden image stays pristine and shared. Then grant node
// passwordless sudo by writing /etc/sudoers.d/node through the now-writable
// /etc (falling back to the pre-overlay tmpfs trick if the overlay failed,
// e.g. a stale vmlinux without CONFIG_OVERLAY_FS). sudo's baked /etc/sudoers
// already @includedir's that dir, and sudo's timestamp dir lives under /run (a
// tmpfs). The grant file must be root-owned and not group/other writable —
// fc-agent runs as root and writes it 0440. The KVM boundary contains
// root-in-guest, so none of this widens the host blast radius.
//
// Caveats (documented in docs/firecracker-vsock.md → "Root / sudo profile"):
// installs consume workspace disk (the `size` preset), and upper-layer entries
// shadow the golden rootfs — after a `make rootfs` a previously-upgraded
// file keeps its old upper copy until the .rootovl tree is reset.
func enableRoot() error {
	if imageMode != nil {
		// The image root is already a writable overlay (sys upper); a second
		// overlay on the workspace would move installs off the base.
		_ = os.MkdirAll(filepath.Dir(imageSudoers), 0o750)
		return os.WriteFile(imageSudoers, []byte(imageSudoGrant), 0o440)
	}
	if err := overlayRootDirs(); err != nil {
		logf("root overlay: %v — sudo grant falls back to tmpfs", err)
		if merr := unix.Mount("tmpfs", "/etc/sudoers.d", "tmpfs", 0, "mode=755"); merr != nil {
			return fmt.Errorf("mount tmpfs /etc/sudoers.d: %w", merr)
		}
	}
	f := "/etc/sudoers.d/node"
	if err := os.WriteFile(f, []byte("node ALL=(ALL) NOPASSWD: ALL\n"), 0o440); err != nil {
		return fmt.Errorf("write %s: %w", f, err)
	}
	return nil
}

// overlayRootDirs mounts a persistent overlay on each package-manager-owned
// root directory. Upper/work live on the workspace ext4 (same fs, as overlayfs
// requires), root-owned 0700 at the top so the node user can't tamper with the
// layer except through sudo. lowerdir is resolved at mount time, so mounting
// *onto* the same path it names is the standard self-overlay idiom. On partial
// failure every overlay mounted so far is unwound — a retried or fallen-back
// init must never stack a second overlay on a half-applied set.
func overlayRootDirs() error {
	base := filepath.Join(wsDir, ".rootovl")
	// The workspace root is node-owned: the layer tree root must be root's,
	// and no component of it may be a link the worker left there (VG-1).
	if err := ensureDirNoFollow(base, 0o700, 0, 0, false); err != nil {
		return err
	}
	var mounted []string
	for _, d := range []string{"usr", "etc", "var", "opt"} {
		upper := filepath.Join(base, d, "upper")
		work := filepath.Join(base, d, "work")
		target := "/" + d
		var err error
		for _, p := range []string{filepath.Join(base, d), upper, work} {
			if err = ensureDirNoFollow(p, 0o755, 0, 0, false); err != nil {
				break
			}
		}
		if err == nil {
			opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", target, upper, work)
			err = unix.Mount("overlay", target, "overlay", 0, opts)
		}
		if err != nil {
			for _, m := range mounted {
				_ = unix.Unmount(m, unix.MNT_DETACH)
			}
			return fmt.Errorf("overlay %s: %w", target, err)
		}
		mounted = append(mounted, target)
	}
	return nil
}

// untarInto extracts a base64 tarball under dest. chownWorker hands the tree
// to the uid-1000 worker (uploads); false keeps it root-owned + a+rX.
//
// For a worker tree dest lives under the worker-owned .cs, so it is pinned as
// a real directory without following links, and tar itself runs AS the
// worker: root never resolves a path inside the tree, and the files are the
// worker's from the start (no recursive chown as root, VG-1).
func untarInto(raw []byte, dest string, chownWorker bool) error {
	cmd := exec.Command("tar", "-C", dest, "-xf", "-")
	if chownWorker {
		if err := ensureDirNoFollow(dest, 0o755, workerUID, workerGID, true); err != nil {
			return err
		}
		if os.Geteuid() == 0 {
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Credential: &syscall.Credential{Uid: workerUID, Gid: workerGID, Groups: []uint32{}},
			}
		}
	} else {
		_ = os.MkdirAll(dest, 0o755)
	}
	cmd.Stdin = bytes.NewReader(raw)
	_, ch, err := startTracked(cmd)
	if err != nil {
		return err
	}
	ws := <-ch
	if ws.ExitStatus() != 0 {
		return fmt.Errorf("tar exit %d", ws.ExitStatus())
	}
	return nil
}

// runReaped runs a short helper through the tracked-pid reaper (a bare
// cmd.Run would race the central wait4(-1) loop for the exit status).
func runReaped(name string, args ...string) error {
	_, _, err := runReapedOut(name, args...)
	return err
}

// runReapedOut is runReaped that also collects stdout, through the same
// explicit pipe handleExec uses — os/exec's own capture needs Cmd.Wait(),
// which this agent never calls (audit 2026-09-11 L110).
func runReapedOut(name string, args ...string) (string, int, error) {
	return runReapedCmd(exec.Command(name, args...))
}

// runReapedCmd is runReapedOut for a caller-built command (credentials, env).
func runReapedCmd(cmd *exec.Cmd) (string, int, error) {
	name := cmd.Path
	pr, pw, perr := os.Pipe()
	if perr != nil {
		return "", -1, perr
	}
	cmd.Stdout = pw
	_, ch, err := startTracked(cmd)
	pw.Close()
	if err != nil {
		pr.Close()
		return "", -1, err
	}
	var out bytes.Buffer
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(&out, io.LimitReader(pr, 1<<20))
		_, _ = io.Copy(io.Discard, pr)
		close(copied)
	}()
	ws := <-ch
	select {
	case <-copied:
	case <-time.After(execDrain):
		pr.Close()
		<-copied
	}
	pr.Close()
	rc := ws.ExitStatus()
	if rc != 0 {
		return out.String(), rc, fmt.Errorf("%s exit %d", name, rc)
	}
	return out.String(), rc, nil
}

// shellSessionMax bounds how many tmux sessions one guest will hold (audit
// 2026-09-11 L127). `tmux new-session -A -s <name>` is create-or-attach and
// detaching deliberately leaves the session (and everything running in it)
// alive — that persistence is the feature — so every previously unused name
// is a new shell, a new pty and permanent tmux state. The daemon pins the
// NAME's shape but a name is not a quota, and the group has as many names as
// it likes.
//
// A generous ceiling: one per chat session (groupSlots is 10) with room for
// the operator's own, well below anything that strains the VM. Attaching to a
// session that already exists is always allowed — the cap is on CREATING one,
// which is what accumulates.
const shellSessionMax = 24

// tmuxSessionAdmit reports whether a `new-session -A -s name` may run: yes if
// the session already exists (that is an attach), yes if the guest is under
// the cap, no otherwise. A tmux that is not running yet has no sessions, which
// is the first attach and must succeed.
//
// The query must reach the SAME tmux server the sessions live on. tmux picks
// its socket from the caller's uid (${TMUX_TMPDIR:-/tmp}/tmux-<uid>/default),
// so it runs through tmuxCmd exactly like the spawn: as the worker, with the
// worker env. Run as root it would ask an absent root server, error, and
// admit everything.
func tmuxSessionAdmit(name string) (bool, int) {
	out, _, err := runReapedCmd(tmuxCmd("list-sessions", "-F", "#{session_name}"))
	if err != nil {
		// No server yet (or tmux failed): nothing to be over the cap with.
		return true, 0
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == name {
			return true, n // already there: this is an attach
		}
		n++
	}
	return n < shellSessionMax, n
}

// tmuxCmd builds a tmux invocation as the worker with the worker env. Every
// tmux call (session spawn and admit query) goes through it so they all
// address one server socket.
func tmuxCmd(args ...string) *exec.Cmd {
	cmd := exec.Command("tmux", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: workerUID, Gid: workerGID},
	}
	cmd.Env = workerEnv("TERM=xterm-256color", "LANG=C.UTF-8")
	return cmd
}

// portBridge exposes an in-guest TCP service on a guest vsock port: the
// daemon CONNECTs to it per inbound host connection and splices.
func portBridge(port uint32) {
	vsockAcceptLoop(port, func(v *vconn) {
		t, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			v.Close()
			return
		}
		spliceRW(t, v)
	})
}

// noTelemetryEnv disables telemetry, error reporting, feedback surveys and
// update checks in every agent harness the guest runs (claude code, pi,
// codex, npm-installed tools). Every name was verified to exist in the
// pinned claude-code 2.1.355 binary (see the PR body). It is applied to the
// agent turn environment (entrypointEnviron, inherited by cs-subagent and
// cs-job) and to every other worker exec (exec, run_script, the shared shell
// harness). The image carries the same set system-wide in
// /etc/claude-code/managed-settings.json and /etc/profile.d, so a claude an
// operator starts by hand is covered as well. Keep the three in sync.
var noTelemetryEnv = []string{
	"DISABLE_TELEMETRY=1",
	"DISABLE_ERROR_REPORTING=1",
	"DISABLE_BUG_COMMAND=1",
	"DISABLE_FEEDBACK_COMMAND=1",
	"CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY=1",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	"DISABLE_AUTOUPDATER=1",
	"DISABLE_UPDATES=1",
	"DISABLE_GROWTHBOOK=1",
	"CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1",
	"CLAUDE_CODE_ENABLE_TELEMETRY=0",
	"DO_NOT_TRACK=1",
	"NO_UPDATE_NOTIFIER=1",
}

// noTelemetryFiles are the system-wide copies of noTelemetryEnv that
// guest.img ships under toolsDir and injectImage links into a group's /etc.
var noTelemetryFiles = []string{
	"/etc/claude-code/managed-settings.json",
	"/etc/profile.d/koto-no-telemetry.sh",
}

// workerEnv is the fc-agent environment plus the worker identity and the
// no-telemetry policy, for worker execs that inherit the agent's env.
func workerEnv(extra ...string) []string {
	env := append(os.Environ(), "HOME="+wsDir, "USER=node", "LOGNAME=node")
	env = append(env, noTelemetryEnv...)
	return append(env, extra...)
}

func entrypointEnviron(env map[string]string) []string {
	out := []string{
		"PATH=" + workerPATH,
		"HOME=" + wsDir,
		"SHELL=/bin/bash",
		"ANTHROPIC_API_KEY=proxied",
		// Fixed rootfs policy, shared by every provider. workerCmd supplies an
		// explicit environment rather than inheriting the image ENV, so keep
		// these in sync with Dockerfile.rootfs.
		"PI_OFFLINE=1",
		"PI_TELEMETRY=0",
		"PI_SKIP_VERSION_CHECK=1",
		"TERM=xterm-256color",
		// UTF-8 locale, or every tmux server spawned from this env (the agent
		// touching the shared shell first) treats clients as ASCII-only and
		// redraws non-ASCII cells as "_" (fc-agent boots with no locale at all).
		"LANG=C.UTF-8",
		"USER=node",
		"LOGNAME=node",
		"XDG_RUNTIME_DIR=/run/user/1000", // rootless podman runtime dir
		"TMPDIR=" + wsDir + "/.tmp",      // writable temp on disk (podman stages
		//                                     image blobs here; /var/tmp is read-only)
	}
	out = append(out, noTelemetryEnv...)
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// ---- msg: one turn -----------------------------------------------------------

func handleMsg(c *vconn, req *pb.MsgReq) {
	// nil unless the daemon sent a traceparent: tracing off costs nothing.
	tr := newGuestTracer(req.Traceparent, time.Now())
	cfgStart := time.Now()
	sp := req.SystemPrompt
	// The system prompt is PER SESSION on disk: it is composed per turn, and
	// with concurrent turns a single shared file lets the later delivery
	// overwrite a prompt the earlier turn has not read yet — that turn would
	// then run under the other conversation's prompt. entrypoint.sh reads the
	// per-session file (falling back to the legacy path).
	writeWorkerFile(filepath.Join(csDir, "system-prompt-"+sessionFileName(req.Session)+".md"), sp)
	if len(req.ConfigJson) > 0 {
		writeWorkerFile(filepath.Join(csDir, "config.json"), req.ConfigJson)
	}
	tr.timed("guest.config_write", cfgStart, map[string]string{
		"system_prompt_bytes": strconv.Itoa(len(sp)), "config_bytes": strconv.Itoa(len(req.ConfigJson))}, nil)
	// Attachments saved host-side by the daemon ride along per turn; the
	// message body references /workspace/.cs/uploads/<name>, so land them
	// there (worker-owned) before the FIFO write wakes entrypoint.sh.
	if len(req.UploadsTar) > 0 {
		up := filepath.Join(csDir, "uploads")
		untarStart := time.Now()
		err := untarInto(req.UploadsTar, up, true)
		if err != nil {
			logf("uploads untar: %v", err)
		}
		tr.timed("guest.uploads_untar", untarStart, map[string]string{"tar_bytes": strconv.Itoa(len(req.UploadsTar))}, err)
		// ...and prune, because nothing else does (audit 2026-09-11 L35). The
		// HOST bounds what is staged and undelivered (maxUploadsPending, plus a
		// 24h orphan sweep), but delivery only removes the host copy: every
		// image ever sent to this group stayed in its workspace under a fresh
		// timestamped name. A caller with `send` could fill the group's disk
		// one valid attachment at a time, at which point the guest's ext4 goes
		// read-only and the agent wedges.
		pruneUploads(up, uploadsKeepBytes)
	}
	go runTurn(req, tr)
	replyOK(c)
}

// writeWorkerFile writes atomically (tmp + rename) so a reader in the guest
// never observes the truncated middle of a rewrite — reachable now that two
// turns are delivered concurrently and both rewrite these files.
//
// fc-agent is PID 1, i.e. guest root, and every path it writes here lives
// under a worker-owned directory (.cs and its session dirs are chowned to uid
// 1000). The temporary name is predictable, so the worker could pre-create it
// as a symlink: os.WriteFile follows one, and so does os.Chown — which would
// let uid 1000 pick a root-owned file anywhere in the guest, have root
// truncate it, and then take ownership of it. O_EXCL|O_NOFOLLOW refuses to
// open anything that already exists (symlink or not), and fchown acts on the
// descriptor we just created rather than on a name that can change under us.
// The rename is safe as-is: it replaces `path` rather than following it.
func writeWorkerFile(path string, data []byte) {
	// A UNIQUE temporary name per write (audit 2026-09-11 L118). The daemon
	// delivers turns concurrently across sessions and every delivery
	// materialises the same config.json, so two writers shared one
	// "<path>.tmp": the second's `os.Remove` unlinked the first's inode
	// mid-write, its O_EXCL open then succeeded on a name the first still had
	// open, and the two renames raced — leaving a turn reading a truncated,
	// half-written or missing config and silently falling back to defaults.
	// The rename onto `path` is atomic; what was not atomic was getting there.
	//
	// The parent directory is worker-owned too (.cs can be swapped for a link
	// between turns), so the whole path is pinned without following symlinks
	// (writeFileNoFollow, audit vuln-guest VG-1).
	if err := writeFileNoFollow(path, data, 0o644, workerUID, workerGID); err != nil {
		logf("%v", err)
	}
}

// sessionFileName is the guest-side filename token for a session: the daemon's
// "" default becomes "default", matching entrypoint.sh's own $SESS and the
// sessions/<name>.id convention.
func sessionFileName(sess string) string {
	if sess == "" {
		return "default"
	}
	return sess
}

// ---- exec / exec_stream --------------------------------------------------------

const execCap = 60 * time.Second

// execAsWorker builds the child for the agent's `exec` and `exec_stream` ops.
//
// These used to run as guest ROOT, because fc-agent is PID 1 and nothing
// dropped privilege. Nothing needed it: every script the daemon sends reads or
// removes WORKER-OWNED data — the job dirs (jobs.go), the session/venice
// history files (clearCmd), a `tail -F` of a file claude code wrote as the
// worker, `stat -f /workspace` + /proc/meminfo (resources.go) — and the one
// that signals (interruptAgent) targets uid-1000 processes, which uid 1000 may
// signal. Meanwhile the worker owns the paths those scripts name, so it could
// replace `out` or `cmd` in a job dir with a symlink and have root's `cat`,
// `wc`, `head` or `tail` read a file the worker cannot (audit M23) — a
// worker→root disclosure inside a guest whose `root=no` profile says there is
// no path to root. Hardening every shell reader against symlinks is the wrong
// shape of fix; not being root is the right one, and `run_script` and
// `shell_attach` already worked this way. A symlink now buys the worker
// exactly what it could read anyway.
//
// If some future exec genuinely needs root, give it its own op rather than
// raising this one back: the privilege should be named at the call site.
func execAsWorker(script string) *exec.Cmd {
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = wsDir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: workerUID, Gid: workerGID},
	}
	cmd.Env = workerEnv()
	return cmd
}

// execOutMax bounds what one `exec` buffers before replying (audit M160).
//
// The output was accumulated whole and only then framed, so the channel's
// 16 MiB maximum was enforced on the HOST — after the guest had already read,
// allocated and held every byte, and after a frame too large to send made the
// call fail outright rather than return what it had. The guest's callers here
// are the daemon's own control execs: a jobs listing, /proc/meminfo, a `df`, an
// `rm`. All of them answer in kilobytes, and every one of them reads files the
// WORKER can write. 4 MiB is four orders of magnitude above the real answers
// and comfortably inside the frame limit.
const execOutMax = 4 << 20

// boundedBuf stops at cap and remembers that it did.
type boundedBuf struct {
	b         bytes.Buffer
	cap       int
	truncated bool
}

func (w *boundedBuf) Write(p []byte) (int, error) {
	n := len(p)
	if room := w.cap - w.b.Len(); room > 0 {
		if len(p) > room {
			p, w.truncated = p[:room], true
		}
		w.b.Write(p)
	} else if n > 0 {
		w.truncated = true
	}
	// Report the FULL length, not what was stored: a short write makes the
	// child see an I/O error on stdout, and the point is to stop storing the
	// bytes rather than to break the command producing them.
	return n, nil
}

// uploadsKeepBytes bounds what /workspace/.cs/uploads retains. Attachments are
// images referenced by the turn that delivered them, so what matters is the
// RECENT ones; a quarter of a gigabyte is far more than any conversation refers
// back to and far less than the smallest workspace preset.
const uploadsKeepBytes = 256 << 20

// pruneUploads deletes the oldest attachments until the directory fits the
// budget. Best effort: an unreadable directory or a file that will not unlink
// is logged by its absence, never fatal to the turn being delivered.
//
// The directory is worker-owned, so it is read and pruned through one
// descriptor pinned without following links: root never unlinks inside a
// directory the worker swapped in by name (VG-1).
func pruneUploads(dir string, max int64) {
	dfd, err := openDirNoFollow(dir)
	if err != nil {
		return
	}
	d := os.NewFile(uintptr(dfd), dir)
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return
	}
	type up struct {
		name string
		mod  time.Time
		size int64
	}
	var files []up
	var total int64
	for _, n := range names {
		var st unix.Stat_t
		if unix.Fstatat(dfd, n, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		if !strings.HasPrefix(n, putFileTmp) { // a video still arriving (putfile.go)
			files = append(files, up{n, time.Unix(st.Mtim.Unix()), st.Size})
		}
		total += st.Size
	}
	if total <= max {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if total <= max {
			return
		}
		if unix.Unlinkat(dfd, f.name, 0) == nil {
			total -= f.size
			logf("uploads: pruned %s (%d bytes) to stay under %d", f.name, f.size, max)
		}
	}
}

// execDrain is how long a finished command's output is still collected before
// the read end is closed. A DESCENDANT that inherited the write end keeps the
// pipe open after the direct child exits (audit 2026-09-11 L110), and this
// bounds that: output already written is drained, and a background process
// holding the pipe cannot keep a goroutine and two descriptors alive forever.
const execDrain = 2 * time.Second

func handleExec(c *vconn, script string) {
	cmd := execAsWorker(script)
	out := &boundedBuf{cap: execOutMax}
	// An explicit pipe, the way handleRunScript does it, rather than handing
	// os/exec a plain io.Writer (audit 2026-09-11 L110). A non-*os.File writer
	// makes os/exec create the pipe itself and copy on a goroutine that only
	// Cmd.Wait() synchronises with — and this agent never calls Wait: the
	// central wait4(-1) reaper owns exit statuses and the Process is Released.
	// So out.b.Bytes() was read while that goroutine might still be writing to
	// it (a data race, and a reply that can be missing the tail), and nothing
	// ever closed the parent's pipe ends, so a descendant holding the write
	// end leaked the goroutine and both descriptors for the life of the agent.
	pr, pw, perr := os.Pipe()
	if perr != nil {
		replyErr(c, perr)
		return
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	pid, ch, err := startTracked(cmd)
	pw.Close() // the child holds the only write end now
	if err != nil {
		pr.Close()
		replyErr(c, err)
		return
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(out, pr)
		close(copied)
	}()
	timer := time.AfterFunc(execCap, func() { killGroup(pid, syscall.SIGKILL) })
	ws := <-ch
	timer.Stop()
	// Wait for the copier, but not forever: closing the read end makes it
	// return whatever a lingering descendant is still holding open.
	select {
	case <-copied:
	case <-time.After(execDrain):
		pr.Close()
		<-copied
	}
	pr.Close()
	// Safe now, and only now: the copier has returned, so nothing else is
	// writing to out.
	body := out.b.Bytes()
	if out.truncated {
		logf("exec: output exceeded %d bytes — truncated", execOutMax)
		body = append(body, []byte("\n[koto] exec output truncated at "+
			strconv.Itoa(execOutMax)+" bytes\n")...)
	}
	reply(c, &pb.AgentResponse{Ok: true, Rc: int32(ws.ExitStatus()), Out: body})
}

// handleExecStream pipes the child's combined output straight down the
// connection. When the daemon closes its end (timeout / cancel), the read
// below returns and the child's process group is killed — matching the
// `podman exec` + context-cancel lifecycle. Termination is always
// daemon-driven (the sole caller is the bg-tailer's `tail -F`, which never
// exits on its own), so there is no guest→host end signal here — see
// handleRunScript for the framed variant that needs one.
func handleExecStream(c *vconn, script string) {
	cmd := execAsWorker(script)
	// Same explicit pipe as handleExec and handleRunScript (audit 2026-09-11
	// L110): a *vconn is not an *os.File as far as os/exec is concerned, so
	// handing it over directly created an unsynchronised copy goroutine that
	// outlived this function — still writing into a connection the caller was
	// about to close — and that a descendant could hold open indefinitely.
	pr, pw, perr := os.Pipe()
	if perr != nil {
		replyErr(c, perr)
		return
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	pid, ch, err := startTracked(cmd)
	pw.Close()
	if err != nil {
		pr.Close()
		replyErr(c, err)
		return
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(c, pr)
		close(copied)
	}()
	go func() {
		one := make([]byte, 1)
		_, _ = c.Read(one) // returns on peer close
		killGroup(pid, syscall.SIGKILL)
		pr.Close() // unblock the copier even if a descendant holds the pipe
	}()
	<-ch
	select {
	case <-copied:
	case <-time.After(execDrain):
		pr.Close()
		<-copied
	}
	pr.Close()
}

// ---- run_script: framed streaming exec as the worker user ----------------------
//
// RunScript (admin-only gRPC verb) needs a guest→host end-of-stream signal so
// the daemon can close the client's stream when the script finishes. FC's
// hybrid vsock does NOT propagate a guest-side close/shutdown to a host read
// (verified: the host read blocks forever after the guest closes), so we
// can't rely on connection close the way a normal socket would. Instead this
// op frames the connection explicitly:
//
//	AgentFrame{data}   one chunk of combined stdout+stderr
//	AgentFrame{end}    the script exited; stream is done
//	AgentFrame{error}  couldn't start (pipe/spawn failure)
//
// The child runs as the worker user (node/uid 1000, HOME=/workspace) — the
// same world the agent's own bash sees — and writes to a PIPE, never the
// vsock fd directly, so a backgrounded grandchild can't hold the connection
// open and the frame loop owns termination.
func handleRunScript(c *vconn, script string) {
	pr, pw, err := os.Pipe()
	if err != nil {
		frameError(c, err.Error())
		return
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = wsDir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: workerUID, Gid: workerGID},
	}
	cmd.Env = workerEnv()
	cmd.Stdout = pw
	cmd.Stderr = pw
	pid, ch, err := startTracked(cmd)
	pw.Close() // child holds the only write end; pr hits EOF when it (and any grandchild) exits
	if err != nil {
		pr.Close()
		frameError(c, err.Error())
		return
	}
	go func() {
		one := make([]byte, 1)
		_, _ = c.Read(one) // daemon closed its end (client cancel/timeout)
		killGroup(pid, syscall.SIGKILL)
		pr.Close() // unblock the copy loop so we stop framing
	}()
	buf := make([]byte, 32*1024)
	for {
		n, rerr := pr.Read(buf)
		if n > 0 {
			if werr := frameData(c, buf[:n]); werr != nil {
				break // daemon gone; peer-close goroutine will reap
			}
		}
		if rerr != nil {
			break
		}
	}
	<-ch        // reap the child
	frameEnd(c) // signal end (best-effort; conn may be gone)
}

// Guest→host stream frames (run_script and shell_attach share the type).
func frameData(w io.Writer, b []byte) error {
	return writeFrame(w, &pb.AgentFrame{Kind: &pb.AgentFrame_Data{Data: b}})
}
func frameEnd(w io.Writer) { _ = writeFrame(w, &pb.AgentFrame{Kind: &pb.AgentFrame_End{End: true}}) }
func frameError(w io.Writer, msg string) {
	_ = writeFrame(w, &pb.AgentFrame{Kind: &pb.AgentFrame_Error{Error: msg}})
}

// ---- shell_attach: persistent pty attached to a tmux session -------------------
//
// Backs the AttachShell gRPC RPC (protocol/koto.proto): a human (and, via its
// own Bash tool, the group's agent) share one real terminal. Framing on this
// connection is bidirectional, unlike every other agent-RPC op:
//
//	guest -> host  (pty output / teardown / spawn failure — same meaning as
//	                run_script's frames)
//	  'D' data   <uint32 len> <bytes>   one chunk of raw pty output
//	  'E' end    <uint32 0>             this connection's pty/tmux-client
//	                                    plumbing tore down (the tmux SESSION
//	                                    may still be alive and reattachable —
//	                                    see below)
//	  'X' error  <uint32 len> <bytes>   couldn't allocate a pty / start tmux
//
//	host -> guest  (new for this op — no prior op ever wrote payload data
//	                into a connection after the request line)
//	  'I' input  <uint32 len> <bytes>   raw bytes to write to the pty master
//	                                    (keystrokes, pastes)
//	  'R' resize <uint32 4>   <cols u16 BE><rows u16 BE>   TIOCSWINSZ
//
// tmux (`new-session -A -s <session>`, create-or-attach) owns session
// persistence and multi-client mirroring — fc-agent keeps no session
// registry of its own. This is deliberate: killing this connection's local
// "tmux attach" client process must NEVER kill the tmux SERVER (the session
// and everything running in it). It's safe because startTracked always sets
// Setpgid, so this client starts as its own process-group leader, and
// tmux's first client to a not-yet-running server double-forks a detached
// server process (its own session id) *before* attaching — that detached
// server is never a member of this client's pgid, so a
// killGroup(pid, SIGHUP) here can only ever reach the local client. The
// orphaned server reparents to fc-agent (PID 1) and is reaped by the
// existing catch-all reaper() (untracked pids are silently reaped) whenever
// it eventually exits.
func handleShellAttach(c *vconn, r *bufio.Reader, req *pb.ShellAttachReq) {
	session := req.Session
	if session == "" {
		session = "koto-shell"
	}

	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		frameError(c, err.Error())
		return
	}
	if err := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		frameError(c, "unlock pty: "+err.Error())
		ptmx.Close()
		return
	}
	ptn, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	if err != nil {
		frameError(c, "pty number: "+err.Error())
		ptmx.Close()
		return
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", ptn), os.O_RDWR, 0)
	if err != nil {
		frameError(c, "open slave: "+err.Error())
		ptmx.Close()
		return
	}
	if req.Cols > 0 && req.Rows > 0 {
		_ = unix.IoctlSetWinsize(int(ptmx.Fd()), unix.TIOCSWINSZ,
			&unix.Winsize{Row: uint16(req.Rows), Col: uint16(req.Cols)})
	}

	// The trailing `; set-option -g mouse on` runs after create-or-attach and
	// makes tmux request mouse reporting from its client terminal (DECSET
	// 1000/1002/1006), which the TUI's shell pane answers by forwarding wheel/
	// click events (tui/shell_view.go forwardShellMouse) — that's what makes
	// wheel-scroll enter copy-mode and move the scrollback. Set here rather
	// than in a baked /etc/tmux.conf so the behavior lives next to the session
	// spawn; -g + idempotent, so re-running it on every attach is harmless.
	// -u declares this client's terminal UTF-8-capable. Without it (and with
	// no locale in fc-agent's env) tmux redrew every non-ASCII cell as "_" —
	// the pane content was stored correctly (tmux is UTF-8 internally since
	// 2.2, which is why capture-pane always looked right), but the client
	// redraw leg checks LC_ALL/LC_CTYPE/LANG and fell back to ASCII. LANG
	// below covers the same for the server env this client may spawn (pane
	// shells inherit it).
	if ok, n := tmuxSessionAdmit(session); !ok {
		frameError(c, fmt.Sprintf("this VM already holds %d shell sessions (max %d) — "+
			"close one with `tmux kill-session -t <name>` before opening another", n, shellSessionMax))
		ptmx.Close()
		slave.Close()
		return
	}
	// tmuxCmd: worker uid + worker env, the same server the admit query asked.
	cmd := tmuxCmd("-u", "new-session", "-A", "-s", session, ";", "set-option", "-g", "mouse", "on")
	cmd.Dir = wsDir
	cmd.SysProcAttr.Setsid = true
	// Setctty IS needed, despite the tmux-manages-its-own-ptys reasoning
	// this comment used to make: without it, this pty never becomes a
	// session's controlling terminal, so it has no foreground process
	// group — and TIOCSWINSZ only delivers SIGWINCH to a foreground
	// process group. Verified: without Setctty, sending a resize updated
	// the kernel's winsize struct fine, but tmux never re-queried and
	// stayed at its original size (confirmed via `tmux list-clients`
	// still reporting the old geometry seconds after a resize).
	//
	// The EPERM this was originally pulled to avoid was a false lead:
	// it was actually startTracked's unconditional Setpgid conflicting
	// with Setsid (POSIX forbids a session leader changing its own
	// process group) — fixed there instead (see startTracked's doc
	// comment). With that fixed, TIOCSCTTY's forced-steal ioctl (arg=1,
	// which Go's runtime issues unconditionally) only needs CAP_SYS_ADMIN
	// when the target pty already belongs to another session — never
	// true here, since this is a freshly allocated /dev/ptmx pty every
	// time — so it succeeds even after Credential drops to uid 1000.
	cmd.SysProcAttr.Setctty = true
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	pid, ch, err := startTracked(cmd)
	slave.Close() // child holds the controlling reference now
	if err != nil {
		frameError(c, err.Error())
		ptmx.Close()
		return
	}

	// host frames -> pty master (stdin bytes / resize). Runs until the host
	// closes its end (client cancel/detach) or the connection errors, then
	// detaches (SIGHUP) this client only — never the tmux session, see above.
	go func() {
		for {
			f := &pb.AgentFrame{}
			if ferr := readFrame(r, frameMaxHost, f); ferr != nil {
				break
			}
			switch k := f.Kind.(type) {
			case *pb.AgentFrame_Input:
				_, _ = ptmx.Write(k.Input)
			case *pb.AgentFrame_Resize:
				_ = unix.IoctlSetWinsize(int(ptmx.Fd()), unix.TIOCSWINSZ,
					&unix.Winsize{Row: uint16(k.Resize.Rows), Col: uint16(k.Resize.Cols)})
			}
		}
		killGroup(pid, syscall.SIGHUP)
		ptmx.Close()
	}()

	// pty master -> host frames (raw terminal output).
	buf := make([]byte, 32*1024)
	for {
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			if werr := frameData(c, buf[:n]); werr != nil {
				break // daemon gone; the frame-in goroutine will reap on its own read error
			}
		}
		if rerr != nil {
			break // client detached or tmux session itself ended (EIO once no one holds the slave)
		}
	}
	<-ch        // reap this attach client
	frameEnd(c) // best-effort; the tmux session itself lives on
}

// ---- shutdown -------------------------------------------------------------------

func shutdown() {
	logf("shutdown: sync + umount + reset")
	stopUpdate(2 * time.Second) // of the host's fcStopGraceWait, 5 s
	unix.Sync()
	// Lazy detach: entrypoint children may still hold cwd/fds in /workspace.
	_ = unix.Unmount(wsDir, unix.MNT_DETACH)
	unix.Sync()
	// Firecracker has no ACPI: POWER_OFF is a no-op in the guest. The exit
	// path on x86 is RESTART — with `reboot=k` in boot_args the reset lands
	// on the i8042, which FC catches and exits cleanly (this is what makes
	// fcStop's graceful window work instead of always hitting the SIGKILL
	// fallback, which would risk a dirty workspace ext4).
	_ = unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART)
}

// shouldProvision: provision.sh starts once per boot, and for an l3 group
// only once the network is actually up.
func shouldProvision(net string, netUp, started bool) bool {
	return !started && (net != "l3" || netUp)
}
