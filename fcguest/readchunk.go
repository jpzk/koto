package main

// readchunk.go: the guest half of the ReadFileChunk RPC (agent op read_chunk,
// protocol/guest.proto GuestReadChunkReq): part of one video, at most
// readChunkMaxBytes per answer, so a file far over the ReadFile cap never
// sits in this process's memory.
//
// Nothing is kept open between calls. Every chunk opens the path again with
// openWorkspaceFile (readfile.go: openat2 beneath /workspace, no symlinks,
// regular files only), so a link swapped in between two chunks is refused
// like one that was there from the start. What ties the chunks together is
// the identity: a hash of device, inode, size, mtime and ctime. ctime is in
// it because the worker can set mtime back but not ctime. The caller sends
// the identity it started with, and the fstat is repeated after the read, so
// a file replaced, truncated or written before OR during a chunk ends the
// read instead of mixing two versions.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"golang.org/x/sys/unix"

	"koto-protocol/pb"
)

// errReadChunkChanged: the daemon maps this text to codes.Aborted.
var errReadChunkChanged = errors.New("file changed while it was being read")

// readChunkMidHook runs between the first fstat and the read (tests only).
var readChunkMidHook func()

func readChunkIdentity(st *unix.Stat_t) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%d %d %d %d.%d %d.%d", st.Dev, st.Ino, st.Size,
		st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec))
	return hex.EncodeToString(h[:])[:readChunkIDLen]
}

// readWorkspaceChunk reads one chunk of a file below root (readFileRoot in
// production, a temp dir in tests).
func readWorkspaceChunk(root string, req *pb.GuestReadChunkReq) (*pb.GuestChunk, error) {
	off := req.GetOffset()
	if off < 0 || req.GetLength() < 0 {
		return nil, errors.New("negative offset or length")
	}
	f, st, err := openWorkspaceFile(root, req.GetPath())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st.Size > readVideoMaxSize {
		return nil, fmt.Errorf("video is larger than %d bytes", readVideoMaxSize)
	}
	id := readChunkIdentity(st)
	if req.GetIdentity() != "" && req.GetIdentity() != id {
		return nil, errReadChunkChanged
	}
	if readChunkMidHook != nil {
		readChunkMidHook()
	}
	readAt := func(n, at int64) ([]byte, error) {
		if n == 0 {
			return nil, nil
		}
		b := make([]byte, n)
		if _, err := f.ReadAt(b, at); errors.Is(err, io.EOF) {
			return nil, errReadChunkChanged // shorter than fstat said
		} else if err != nil {
			return nil, fmt.Errorf("read: %w", err)
		}
		return b, nil
	}
	head, err := readAt(min(st.Size, readChunkHeadSize), 0)
	if err != nil {
		return nil, err
	}
	mime, err := readChunkSniff(head)
	if err != nil {
		return nil, err
	}
	data, err := readAt(readChunkSpan(off, req.GetLength(), st.Size), off)
	if err != nil {
		return nil, err
	}
	var after unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &after); err != nil {
		return nil, fmt.Errorf("fstat: %w", err)
	}
	if readChunkIdentity(&after) != id {
		return nil, errReadChunkChanged
	}
	return &pb.GuestChunk{
		Mime: mime, Data: data, Offset: off, Total: st.Size,
		Mtime: st.Mtim.Sec, Identity: id, Head: head,
	}, nil
}

func handleReadChunk(c *vconn, req *pb.GuestReadChunkReq) {
	ch, err := readWorkspaceChunk(readFileRoot, req)
	if err != nil {
		replyErr(c, err)
		return
	}
	reply(c, &pb.AgentResponse{Ok: true, Chunk: ch})
}
