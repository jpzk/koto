package main

// readfile.go: the guest half of the ReadFile RPC (agent op read_file,
// protocol/guest.proto GuestReadFileReq). Strictly read-only: the file is
// opened O_RDONLY and nothing is created, chmod'ed or written.
//
// fc-agent runs as guest root and /workspace belongs to the uid-1000
// worker, so every name under it is worker-controlled. The open pins
// /workspace with openDirNoFollow (nofollow.go) and resolves the rest from
// that descriptor with openat2 RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS|
// RESOLVE_NO_MAGICLINKS|RESOLVE_NO_XDEV plus O_NOFOLLOW: a symlink in ANY
// component (a planted link to /etc, a link swapped in for a directory) is
// refused, ".." can never climb out of /workspace even if a cleaning bug let
// one through, and a mount point inside /workspace is not crossed. O_NONBLOCK
// keeps a FIFO from hanging the agent; fstat on the descriptor then refuses
// anything but a regular file, and the size cap is checked on that fstat
// BEFORE a byte is read. The read itself is bounded too (LimitReader), so a
// file growing between fstat and read is refused rather than read past the
// cap. The content rules (mime, dimensions) are readfile_check.go.

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"

	"koto-protocol/pb"
)

const readFileResolve = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV

// openWorkspaceFile opens one regular file below root (readFileRoot in
// production, a temp dir in tests) under the ReadFile path rules. Shared with
// the chunk reads (readchunk.go), which open the file again for every chunk.
func openWorkspaceFile(root, p string) (*os.File, *unix.Stat_t, error) {
	rel, err := readFileCleanPath(p)
	if err != nil {
		return nil, nil, err
	}
	dfd, err := openDirNoFollow(root)
	if err != nil {
		return nil, nil, fmt.Errorf("workspace: %w", err)
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat2(dfd, rel, &unix.OpenHow{
		Flags:   uint64(unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY),
		Resolve: readFileResolve,
	})
	if err != nil {
		switch {
		case errors.Is(err, unix.ENOENT):
			return nil, nil, errors.New("no such file")
		case errors.Is(err, unix.ELOOP):
			return nil, nil, errors.New("symlinks are not followed")
		case errors.Is(err, unix.EXDEV):
			return nil, nil, errors.New("path leaves /workspace")
		}
		return nil, nil, fmt.Errorf("open: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, nil, fmt.Errorf("fstat: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, nil, errors.New("not a regular file")
	}
	if fl, e := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); e == nil {
		_, _ = unix.FcntlInt(uintptr(fd), unix.F_SETFL, fl&^unix.O_NONBLOCK)
	}
	return os.NewFile(uintptr(fd), rel), &st, nil
}

// readWorkspaceFile reads one file below root under the ReadFile rules.
func readWorkspaceFile(root, p string) (*pb.GuestFile, error) {
	f, st, err := openWorkspaceFile(root, p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st.Size > readFileMaxSize {
		return nil, fmt.Errorf("file is larger than %d bytes", readFileMaxSize)
	}
	data, err := io.ReadAll(io.LimitReader(f, readFileMaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if len(data) > readFileMaxSize {
		return nil, fmt.Errorf("file is larger than %d bytes", readFileMaxSize)
	}
	mime, err := readFileSniff(f.Name(), data)
	if err != nil {
		return nil, err
	}
	return &pb.GuestFile{Mime: mime, Data: data, Mtime: st.Mtim.Sec}, nil
}

// answerReadFile is the file req asks for, or its preview.
func answerReadFile(root string, req *pb.GuestReadFileReq) (*pb.GuestFile, error) {
	f, err := readWorkspaceFile(root, req.GetPath())
	if err == nil && req.GetPreview() {
		f.Data, f.Mime = previewer.make(f.Data, f.Mime)
	}
	return f, err
}

func handleReadFile(c *vconn, req *pb.GuestReadFileReq) {
	f, err := answerReadFile(readFileRoot, req)
	if err != nil {
		replyErr(c, err)
		return
	}
	reply(c, &pb.AgentResponse{Ok: true, File: f})
}
