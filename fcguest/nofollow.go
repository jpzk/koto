package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// No-follow filesystem helpers for root-side work under /workspace.
//
// fc-agent is PID 1 (guest root) and /workspace is owned by the uid-1000
// worker and persists across boots. Any path under it can be a symlink the
// worker planted, in the final component or in any directory on the way.
// Path-based calls (MkdirAll, Chown, WriteFile, Chmod) follow such links, so
// root ends up acting on a target of the worker's choosing. Every root-side
// create/chown/chmod/write of a worker-reachable path goes through the helpers
// below instead. They resolve with openat2(RESOLVE_NO_SYMLINKS), which refuses
// a symlink in ANY component, and then operate on the descriptor (fchown,
// fstat, mkdirat, renameat) so the name cannot change under them. This is the
// same rule injectImage applies to the image's /workspace (Lstat, refuse a
// non-directory) extended to every component.

const noFollowResolve = unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

// openNoFollow opens path with openat2, refusing symlinks in every component.
func openNoFollow(path string, flags int, mode uint32) (int, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW),
		Mode:    uint64(mode),
		Resolve: noFollowResolve,
	})
	if err != nil {
		return -1, &os.PathError{Op: "openat2", Path: path, Err: err}
	}
	return fd, nil
}

// openDirNoFollow opens an existing directory without following any symlink.
func openDirNoFollow(path string) (int, error) {
	return openNoFollow(path, unix.O_RDONLY|unix.O_DIRECTORY, 0)
}

// openFileNoFollow is os.OpenFile without following any symlink. O_NONBLOCK
// is added so a FIFO cannot hang PID 1; the result must be a regular file.
func openFileNoFollow(path string, flags int, perm uint32) (*os.File, error) {
	fd, err := openNoFollow(path, flags|unix.O_NONBLOCK, perm)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if fl, e := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); e == nil {
		_, _ = unix.FcntlInt(uintptr(fd), unix.F_SETFL, fl&^unix.O_NONBLOCK)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// chownNoFollow chowns path itself, refusing a symlink in any component.
// O_PATH means a FIFO or device is never actually opened.
func chownNoFollow(path string, uid, gid int) error {
	fd, err := openNoFollow(path, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// O_PATH|O_NOFOLLOW on a final symlink yields a handle to the link
	// itself; refuse it rather than chown the link.
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return &os.PathError{Op: "chown", Path: path, Err: unix.ELOOP}
	}
	if err := unix.Fchownat(fd, "", uid, gid, unix.AT_EMPTY_PATH); err != nil {
		return &os.PathError{Op: "fchownat", Path: path, Err: err}
	}
	return nil
}

// ensureDirNoFollow makes path a real directory owned by uid:gid (the chown
// is skipped off root, i.e. in unit tests). The parent is pinned with
// openat2; the final component is created with mkdirat and opened O_NOFOLLOW,
// then fchown'd through that descriptor. mode applies only when the directory
// is created. A non-directory in the way (a planted symlink, a file) is an
// error, unless replace is set: then the entry itself (never its target) is
// unlinked and the directory made once more.
func ensureDirNoFollow(path string, mode uint32, uid, gid int, replace bool) error {
	pfd, err := openDirNoFollow(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	name := filepath.Base(path)
	var st unix.Stat_t
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && st.Mode&unix.S_IFMT != unix.S_IFDIR {
		if !replace {
			return fmt.Errorf("%s exists and is not a directory", path)
		}
		logf("%s is not a directory (mode %o) — replacing it", path, st.Mode&unix.S_IFMT)
		if err := unix.Unlinkat(pfd, name, 0); err != nil {
			return &os.PathError{Op: "unlinkat", Path: path, Err: err}
		}
	}
	created := false
	if err := unix.Mkdirat(pfd, name, mode); err == nil {
		created = true
	} else if !errors.Is(err, unix.EEXIST) {
		return &os.PathError{Op: "mkdirat", Path: path, Err: err}
	}
	fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s exists and is not a directory: %w", path, err)
	}
	defer unix.Close(fd)
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("%s is not a directory", path)
	}
	if created {
		// mkdirat honours the umask; set the requested mode exactly.
		_ = unix.Fchmod(fd, mode)
	}
	if os.Geteuid() != 0 {
		return nil
	}
	if int(st.Uid) == uid && int(st.Gid) == gid {
		return nil
	}
	if err := unix.Fchown(fd, uid, gid); err != nil {
		return &os.PathError{Op: "fchown", Path: path, Err: err}
	}
	return nil
}

// writeFileNoFollow atomically replaces path with data (perm, uid:gid; the
// chown is skipped off root). The parent directory is pinned with openat2,
// the temporary is created O_EXCL|O_NOFOLLOW under a random name inside it,
// fchmod/fchown act on that descriptor, and renameat swaps it in (rename
// replaces a symlink at path rather than following it).
func writeFileNoFollow(path string, data []byte, perm uint32, uid, gid int) error {
	pfd, err := openDirNoFollow(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := "." + filepath.Base(path) + ".tmp" + hex.EncodeToString(rnd[:])
	fd, err := unix.Openat(pfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return &os.PathError{Op: "openat", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(os.FileMode(perm))
	}
	if werr == nil && os.Geteuid() == 0 {
		werr = f.Chown(uid, gid)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = unix.Renameat(pfd, tmp, pfd, filepath.Base(path))
	}
	if werr != nil {
		_ = unix.Unlinkat(pfd, tmp, 0)
		return fmt.Errorf("write %s: %w", path, werr)
	}
	return nil
}
