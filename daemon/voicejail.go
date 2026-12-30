package main

// voicejail.go: the jail of the speech helper (voice.go, docs/voice.md). The
// same construction as fcjail.go: the daemon re-execs itself as `koto voicejail
// <spec>` in new user, mount, pid, network, ipc, uts and cgroup namespaces, and
// that shim builds the jail, drops every privilege and execs the helper.
//
// The helper is C++ that chews on whatever a browser recorded, and it needs
// almost nothing, so it gets less than Firecracker does:
//   - the root is an empty, read-only tmpfs with two files in it, the helper
//     and the model, both read-only binds. pivot_root, not chroot: the host's
//     tree is not hidden, it is not mounted at all. No /proc, /dev or /sys.
//   - the shim hashes both files THROUGH those binds, right before the exec. So
//     what was checked is what runs, whatever happened to the paths meanwhile.
//   - an unprivileged uid of its own, no groups, no capabilities (bounding set
//     included), no_new_privs, a network namespace without a route or an
//     interface that is up, an empty environment, no inherited descriptor
//     but stdin, stdout and stderr.
//   - a seccomp filter (voiceseccomp.go).
//   - rlimits for memory, CPU time, processes and files. The daemon adds the
//     limit on wall time, and killing the helper, which is pid 1 in its pid
//     namespace, ends everything it may have started.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// voiceJailUID is just below the per-VM band (fcJailBaseUID), so it is mapped
// on every host that can run a VM and belongs to none of them.
const voiceJailUID = fcJailBaseUID - 1

type voiceLimits struct {
	MemBytes uint64 `json:"mem"`   // address space
	CPUSecs  uint64 `json:"cpu"`   // CPU time of all threads together
	Procs    uint64 `json:"procs"` // processes and threads
}

type voiceFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// voiceJailSpec is what the shim gets on argv. Written by the daemon alone, and
// there is nothing secret in it.
type voiceJailSpec struct {
	Root   string      `json:"root"` // an existing directory to mount the jail on
	UID    int         `json:"uid"`
	Nice   int         `json:"nice"`
	Helper voiceFile   `json:"helper"`
	Model  voiceFile   `json:"model"`
	Limits voiceLimits `json:"limits"`
}

// The shim reports on descriptor 3, which closes when the helper starts:
// nothing read from it means that the helper runs in a finished jail.
const voiceStatusFD = 3

// voiceHashMark starts the report of a file that is not the pinned one.
const voiceHashMark = "wrong hash: "

// voiceJailCommand is the command that runs the helper in its jail. status is
// the write end of the pipe behind voiceStatusFD.
func voiceJailCommand(spec voiceJailSpec, status *os.File) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve self: %w", err)
	}
	blob, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(self, "voicejail", string(blob))
	cmd.Env = []string{}
	cmd.ExtraFiles = []*os.File{status}
	ids := []syscall.SysProcIDMap{
		{ContainerID: 0, HostID: 0, Size: 1},
		{ContainerID: spec.UID, HostID: spec.UID, Size: 1},
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS |
			syscall.CLONE_NEWPID | syscall.CLONE_NEWNET |
			syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS |
			syscall.CLONE_NEWCGROUP,
		UidMappings: ids,
		GidMappings: ids,
		// So that the shim can drop the daemon's supplementary groups.
		GidMappingsEnableSetgroups: true,
	}
	return cmd, nil
}

// voicejailMain is the shim, dispatched from main(). It never returns: it
// becomes the helper, or it reports why not and exits.
func voicejailMain() {
	// no_new_privs, the bounding set and the parent-death signal belong to a
	// thread, and the thread that execs is the one that has to have them.
	runtime.LockOSThread()
	syscall.CloseOnExec(voiceStatusFD)
	status := os.NewFile(voiceStatusFD, "status")
	if err := voiceJailEnter(); err != nil && status != nil {
		fmt.Fprint(status, err)
	}
	os.Exit(125)
}

func voiceJailEnter() error {
	if len(os.Args) != 3 {
		return fmt.Errorf("usage: internal")
	}
	var spec voiceJailSpec
	if err := json.Unmarshal([]byte(os.Args[2]), &spec); err != nil {
		return fmt.Errorf("spec: %w", err)
	}
	if spec.UID <= 0 {
		return fmt.Errorf("spec: uid %d", spec.UID)
	}
	if err := voiceCloseOnExecAll(); err != nil {
		return err
	}
	// Under memory pressure this process goes first, not the daemon or a VM.
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)

	if err := syscall.Mount("none", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make-rprivate: %w", err)
	}
	const hard = syscall.MS_NOSUID | syscall.MS_NODEV
	if err := syscall.Mount("tmpfs", spec.Root, "tmpfs", hard, "size=64k,mode=0755"); err != nil {
		return fmt.Errorf("mount root: %w", err)
	}
	for _, f := range []struct {
		voiceFile
		dst   string
		flags uintptr
	}{
		{spec.Helper, "helper", hard},
		{spec.Model, "model", hard | syscall.MS_NOEXEC},
	} {
		if err := voiceJailBind(f.voiceFile, filepath.Join(spec.Root, f.dst), f.flags); err != nil {
			return err
		}
	}
	if err := syscall.Mount("", spec.Root, "", syscall.MS_REMOUNT|syscall.MS_RDONLY|hard, ""); err != nil {
		return fmt.Errorf("remount root: %w", err)
	}
	// The new root is stacked on the old one, then the old one is detached.
	if err := syscall.Chdir(spec.Root); err != nil {
		return fmt.Errorf("chdir: %w", err)
	}
	if err := syscall.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := syscall.Unmount(".", syscall.MNT_DETACH); err != nil {
		return fmt.Errorf("detach the old root: %w", err)
	}
	if err := syscall.Chdir("/"); err != nil {
		return fmt.Errorf("chdir /: %w", err)
	}
	// Hides the host's name. The installed unit forbids it (ProtectHostname=).
	_ = syscall.Sethostname([]byte("voice"))
	return voiceJailDrop(spec)
}

// voiceJailBind puts one host file into the jail and checks it there.
func voiceJailBind(f voiceFile, dst string, flags uintptr) error {
	t, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return err
	}
	t.Close()
	if err := syscall.Mount(f.Path, dst, "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind %s: %w", f.Path, err)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dst, &st); err != nil {
		return fmt.Errorf("statfs %s: %w", dst, err)
	}
	if err := syscall.Mount("", dst, "", fcRemountROFlags(int64(st.Flags))|flags, ""); err != nil {
		return fmt.Errorf("remount %s: %w", f.Path, err)
	}
	got, err := voiceHash(dst)
	if err != nil {
		return err
	}
	if got != f.SHA256 {
		return fmt.Errorf("%s%s is %s, want %s", voiceHashMark, f.Path, got, f.SHA256)
	}
	return nil
}

func voiceHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// voiceCloseOnExecAll marks every descriptor but the three standard ones, in
// case the daemon itself was started with some that are inheritable.
func voiceCloseOnExecAll() error {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, e := range ents {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			syscall.CloseOnExec(fd)
		}
	}
	return nil
}

// voiceJailDrop gives up all rights, sets the limits and becomes the helper.
func voiceJailDrop(spec voiceJailSpec) error {
	if err := syscall.Setpriority(syscall.PRIO_PROCESS, 0, spec.Nice); err != nil {
		return fmt.Errorf("nice: %w", err)
	}
	for c := uintptr(0); c < 64; c++ {
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, c, 0, 0, 0); err == unix.EINVAL {
			break // past the last one this kernel knows
		} else if err != nil {
			return fmt.Errorf("drop capability %d: %w", c, err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if err := syscall.Setgroups(nil); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setresgid(spec.UID, spec.UID, spec.UID); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setresuid(spec.UID, spec.UID, spec.UID); err != nil {
		return fmt.Errorf("setuid: %w", err)
	}
	// After the uid change, which clears it. A daemon killed the hard way
	// takes the helper with it.
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(syscall.SIGKILL), 0, 0, 0); err != nil {
		return fmt.Errorf("pdeathsig: %w", err)
	}
	if err := voiceSeccomp(); err != nil {
		return fmt.Errorf("seccomp: %w", err)
	}
	argv := []string{"/helper"}
	// The address space last: this Go process is itself above the limit, so
	// from there on it only has to reach the exec.
	for _, l := range []struct {
		name string
		res  int
		max  uint64
	}{
		{"core", unix.RLIMIT_CORE, 0},
		{"fsize", unix.RLIMIT_FSIZE, 0}, // also the size of a memfd
		{"memlock", unix.RLIMIT_MEMLOCK, 0},
		{"msgqueue", unix.RLIMIT_MSGQUEUE, 0},
		{"stack", unix.RLIMIT_STACK, 8 << 20},
		{"nofile", unix.RLIMIT_NOFILE, 16},
		{"nproc", unix.RLIMIT_NPROC, spec.Limits.Procs},
		{"cpu", unix.RLIMIT_CPU, spec.Limits.CPUSecs},
		{"as", unix.RLIMIT_AS, spec.Limits.MemBytes},
	} {
		if err := syscall.Setrlimit(l.res, &syscall.Rlimit{Cur: l.max, Max: l.max}); err != nil {
			return fmt.Errorf("limit %s: %w", l.name, err)
		}
	}
	return fmt.Errorf("exec: %w", syscall.Exec(argv[0], argv, []string{}))
}

// voiceIsHashError: did the shim refuse a file because of its content?
func voiceIsHashError(report string) bool { return strings.HasPrefix(report, voiceHashMark) }
