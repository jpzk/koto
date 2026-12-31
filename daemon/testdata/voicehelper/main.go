// A stand-in for koto-voice in the tests of the jail (voice_test.go). It reads
// a "recording" as the real one does, and the recording says what to do.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func init() { runtime.LockOSThread() } // main stays on the thread that was exec'd

func main() {
	in, err := io.ReadAll(os.Stdin)
	if err != nil || len(in) == 0 {
		os.Exit(4)
	}
	format := in[0]
	in = in[1:]
	what, arg, _ := strings.Cut(strings.TrimRight(string(in), "\x00"), " ")
	switch what {
	case "say":
		fmt.Print(arg)
	case "format":
		fmt.Print(format)
	case "size":
		fmt.Print(len(in))
	case "flood":
		for {
			if _, err := fmt.Print(strings.Repeat("x", 4096)); err != nil {
				os.Exit(1)
			}
		}
	case "hang":
		fmt.Print("half a text")
		time.Sleep(time.Hour)
	case "burn":
		for i := 0; ; i++ {
			_ = i
		}
	case "exit":
		fmt.Print("half a text")
		os.Exit(9)
	case "fault": // a real SIGSEGV, not a Go panic
		signalDefault(syscall.SIGSEGV)
		*(*int)(nil) = 1
	case "mem": // 64 MB at a time until the kernel says no
		n := 0
		for ; n < 64; n++ {
			if _, err := syscall.Mmap(-1, 0, 64<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE); err != nil {
				break
			}
		}
		fmt.Print(n * 64)
	case "fork":
		n := 0
		for ; n < 32; n++ {
			c := exec.Command("/helper")
			c.Stdout, c.Stderr = os.Stdout, os.Stderr // there is no /dev/null
			if _, err := c.StdinPipe(); err != nil {  // keeps it waiting
				break
			}
			if err := c.Start(); err != nil {
				break
			}
		}
		fmt.Print(n)
	case "probe":
		_ = json.NewEncoder(os.Stdout).Encode(probe())
	default:
		os.Exit(2)
	}
}

func signalDefault(s syscall.Signal) {
	var sa [4]uint64 // SIG_DFL, no flags, no mask
	_, _, _ = syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(s), addr(&sa), 0, 8, 0, 0)
}

// probe reports what the jail shows and what it allows.
func probe() map[string]any {
	r := map[string]any{"args": os.Args, "env": os.Environ(), "uid": os.Getuid(), "gid": os.Getgid(), "pid": os.Getpid()}
	groups, _ := os.Getgroups()
	r["groups"] = len(groups)
	host, _ := os.Hostname()
	r["host"] = host
	var files, open, allowed []string
	_ = filepath.WalkDir("/", func(p string, _ os.DirEntry, _ error) error {
		files = append(files, p)
		return nil
	})
	r["files"] = files
	for fd := 3; fd < 1024; fd++ {
		// The Go runtime opens its own poller, always close-on-exec.
		if fl, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil && fl&unix.FD_CLOEXEC == 0 {
			open = append(open, fmt.Sprint(fd))
		}
	}
	r["open"] = open
	try := func(name string, err error) {
		if err == nil {
			allowed = append(allowed, name)
		}
	}
	for _, f := range []string{"/helper", "/model"} {
		fd, err := syscall.Open(f, syscall.O_WRONLY, 0)
		if err == nil {
			syscall.Close(fd)
		}
		try("write "+f, err)
		try("remove "+f, syscall.Unlink(f))
	}
	try("create", os.WriteFile("/new", nil, 0o600))
	for name, dom := range map[string]int{"inet": syscall.AF_INET, "inet6": syscall.AF_INET6, "unix": syscall.AF_UNIX, "netlink": syscall.AF_NETLINK} {
		_, err := syscall.Socket(dom, syscall.SOCK_DGRAM, 0)
		try("socket "+name, err)
	}
	try("setuid 0", syscall.Setuid(0))
	try("user namespace", unix.Unshare(unix.CLONE_NEWUSER))
	try("mount", syscall.Mount("tmpfs", "/", "tmpfs", 0, ""))
	_, err := unix.MemfdCreate("x", 0)
	try("memfd", err)
	try("raise a limit", syscall.Setrlimit(syscall.RLIMIT_CPU, &syscall.Rlimit{Cur: 1 << 30, Max: 1 << 30}))
	r["allowed"] = allowed
	var sig int32
	_ = unix.Prctl(unix.PR_GET_PDEATHSIG, addr(&sig), 0, 0, 0)
	r["deathsig"] = sig
	return r
}
