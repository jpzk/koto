package main

// putfile.go: the guest half of the SendVideo RPC (agent op put_file,
// protocol/guest.proto GuestPutFileReq): one video into .cs/uploads, straight
// from the connection to the disk.
//
// .cs belongs to the worker, so the directory is pinned without following
// links and everything below it goes through that descriptor (VG-1). The file
// has a temporary name until all of it is there. A host that goes away in the
// middle leaves nothing; what a VM leaves that was killed in the middle, the
// next call removes.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"koto-protocol/pb"
)

const putFileTmp = ".put-"

var (
	putFileDiskFree uint64 = 256 << 20 // stays free on the group's disk; variable for tests
	// One at a time: whatever has a temporary name when a call starts is old.
	putFileMu sync.Mutex
)

func handlePutFile(c io.Writer, r io.Reader, req *pb.GuestPutFileReq, cs string) {
	answer := func(err error) {
		resp := &pb.AgentResponse{Ok: err == nil}
		if err != nil {
			resp.Error = err.Error()
		}
		if err := writeFrame(c, resp); err != nil {
			logf("put_file: %v", err)
		}
	}
	size := req.GetSize()
	if size == 0 { // only asked whether the op is known
		answer(nil)
		return
	}
	if !sentVideoName(req.GetName()) || size < 0 || size > sentVideoMaxSize {
		answer(errors.New("put_file: a name or size that is not a video's"))
		return
	}
	putFileMu.Lock()
	defer putFileMu.Unlock()
	f, err := openPutFile(filepath.Join(cs, "uploads"), req.GetName(), size)
	if err != nil {
		answer(err)
		return
	}
	defer f.drop()
	answer(nil) // ready
	in := &io.LimitedReader{R: r, N: size}
	_, err = io.Copy(f.File, in)
	if err != nil {
		// The host reads an answer only after its last byte.
		_, _ = io.Copy(io.Discard, in)
		err = fmt.Errorf("write: %w", err)
	}
	if in.N > 0 {
		return // the host went away
	}
	if err == nil {
		err = f.keep()
	}
	answer(err)
}

// putFile is a file without its final name yet.
type putFile struct {
	*os.File
	dir       *os.File
	tmp, name string
}

func openPutFile(up, name string, size int64) (*putFile, error) {
	if err := ensureDirNoFollow(up, 0o755, workerUID, workerGID, true); err != nil {
		return nil, err
	}
	dfd, err := openDirNoFollow(up)
	if err != nil {
		return nil, err
	}
	p := &putFile{dir: os.NewFile(uintptr(dfd), up), tmp: putFileTmp + name, name: name}
	names, err := p.dir.Readdirnames(-1)
	if err != nil {
		p.dir.Close()
		return nil, err
	}
	for _, n := range names {
		if strings.HasPrefix(n, putFileTmp) {
			_ = unix.Unlinkat(dfd, n, 0)
		}
	}
	pruneUploads(up, uploadsKeepBytes-size)
	var fs unix.Statfs_t
	if err := unix.Fstatfs(dfd, &fs); err != nil {
		p.dir.Close()
		return nil, err
	}
	if fs.Bavail*uint64(fs.Bsize) < putFileDiskFree+uint64(size) {
		p.dir.Close()
		return nil, errors.New("the group's disk is too full for this video")
	}
	fd, err := unix.Openat(dfd, p.tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		p.dir.Close()
		return nil, fmt.Errorf("create: %w", err)
	}
	p.File = os.NewFile(uintptr(fd), p.tmp)
	if os.Geteuid() == 0 {
		if err := p.Chown(workerUID, workerGID); err != nil {
			p.drop()
			return nil, err
		}
	}
	return p, nil
}

// keep gives the file its name.
func (p *putFile) keep() error {
	if err := p.File.Close(); err != nil {
		return err
	}
	return unix.Renameat(int(p.dir.Fd()), p.tmp, int(p.dir.Fd()), p.name)
}

// drop removes the file unless keep gave it its name.
func (p *putFile) drop() {
	p.File.Close()
	_ = unix.Unlinkat(int(p.dir.Fd()), p.tmp, 0)
	p.dir.Close()
}
