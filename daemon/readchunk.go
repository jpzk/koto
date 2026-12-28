package main

// readchunk.go: the host half of the ReadFileChunk RPC (protocol/koto.proto):
// part of one video in a group's guest /workspace, at most readChunkMaxBytes
// per answer. One call is one agent op (read_chunk, fcguest/readchunk.go) on
// a connection of its own, and nothing is remembered between calls: the guest
// applies every path rule to every chunk and ties the chunks together with an
// identity that changes when the file does.
//
// The guest is untrusted. The path is cleaned before it leaves the host, the
// response frame may be no larger than a chunk, and offset, length, total,
// identity and type of each answer are checked here (readChunkVerify). What a
// lying guest can still do is invent the bytes of its own file.
//
// Never boots a VM. Authorized as read_file (auth.go fileVerb).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"koto-protocol/pb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Chunk reads have slots of their own, so a playing video never takes one
// from ReadFile. The per-group limit is below the global one: a guest that
// stalls its answers uses up its own slots only.
const (
	readChunkMaxGlobal = 8
	readChunkMaxGroup  = 2
	readChunkFrameMax  = readChunkMaxBytes + 4<<10 // data, head and the small fields
)

// Variables for tests.
var (
	readChunkTimeout  = 15 * time.Second // one guest round trip
	readChunkSlotWait = 5 * time.Second  // queueing for a slot
	readChunkCall     = func(ctx context.Context, g string, r *pb.AgentRequest) (*pb.AgentResponse, error) {
		return fcAgentCallCtx(ctx, g, r, readChunkTimeout, readChunkFrameMax)
	}
)

var (
	readChunkGlobal = make(chan struct{}, readChunkMaxGlobal)
	readChunkGroups sync.Map // group -> chan struct{}; only groups seen running
)

// readChunkSlot takes the group's slot, then a global one, waiting at most
// readChunkSlotWait for both.
func readChunkSlot(ctx context.Context, g string) (release func(), err error) {
	v, _ := readChunkGroups.LoadOrStore(g, make(chan struct{}, readChunkMaxGroup))
	group := v.(chan struct{})
	t := time.NewTimer(readChunkSlotWait)
	defer t.Stop()
	take := func(sem chan struct{}) error {
		select {
		case sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case <-t.C:
			return status.Error(codes.ResourceExhausted, "too many concurrent video reads; retry shortly")
		}
	}
	if err := take(group); err != nil {
		return nil, err
	}
	if err := take(readChunkGlobal); err != nil {
		<-group
		return nil, err
	}
	return func() { <-readChunkGlobal; <-group }, nil
}

func (s *kotoServer) ReadFileChunk(ctx context.Context, r *pb.ReadFileChunkReq) (*pb.ReadFileChunkResp, error) {
	return readChunkRPC(ctx, r)
}

func readChunkRPC(ctx context.Context, r *pb.ReadFileChunkReq) (*pb.ReadFileChunkResp, error) {
	if !validGroupName(r.GetGroup()) {
		return nil, status.Error(codes.InvalidArgument, "invalid group name")
	}
	if _, err := normalizeSession(r.GetSession()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	rel, err := readFileCleanPath(r.GetPath())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if r.GetOffset() < 0 || r.GetLength() < 0 {
		return nil, status.Error(codes.InvalidArgument, "negative offset or length")
	}
	if r.GetIdentity() != "" && !readChunkIDValid(r.GetIdentity()) {
		return nil, status.Error(codes.InvalidArgument, "invalid identity")
	}
	if !readFileRunning(r.GetGroup()) {
		return nil, status.Error(codes.Unavailable, "group not running")
	}
	release, err := readChunkSlot(ctx, r.GetGroup())
	if err != nil {
		return nil, err
	}
	defer release()
	q := &pb.GuestReadChunkReq{
		Path: rel, Offset: r.GetOffset(), Length: min(r.GetLength(), readChunkMaxBytes), Identity: r.GetIdentity(),
	}
	resp, err := readChunkCall(ctx, r.GetGroup(), &pb.AgentRequest{Op: &pb.AgentRequest_ReadChunk{ReadChunk: q}})
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		if resp == nil {
			// Dial/transport failure: the VM went away or is not answering.
			return nil, status.Error(codes.Unavailable, flattenInline(sanitize(err.Error())))
		}
		// The guest refused (already sanitized + flattened by fcAgentCallCtx).
		return nil, readChunkGuestErr(err.Error())
	}
	c := resp.GetChunk()
	mime, err := readChunkVerify(q, c)
	if err != nil {
		return nil, status.Error(codes.Internal, "guest answer refused: "+err.Error())
	}
	return &pb.ReadFileChunkResp{
		Mime: mime, Data: c.GetData(), Offset: c.GetOffset(), Total: c.GetTotal(),
		Mtime: c.GetMtime(), Identity: c.GetIdentity(),
	}, nil
}

// readChunkVerify holds a guest answer against what was asked and returns the
// type sniffed from it.
func readChunkVerify(q *pb.GuestReadChunkReq, c *pb.GuestChunk) (string, error) {
	total, data, head := c.GetTotal(), c.GetData(), c.GetHead()
	switch {
	case c == nil:
		return "", errors.New("no chunk")
	case total < 1 || total > readVideoMaxSize:
		return "", fmt.Errorf("total size %d is out of bounds", total)
	case c.GetOffset() != q.GetOffset():
		return "", errors.New("wrong offset")
	case int64(len(data)) != readChunkSpan(q.GetOffset(), q.GetLength(), total):
		return "", errors.New("wrong length")
	case !readChunkIDValid(c.GetIdentity()):
		return "", errors.New("malformed identity")
	case q.GetIdentity() != "" && c.GetIdentity() != q.GetIdentity():
		return "", errors.New("wrong identity")
	case int64(len(head)) != min(total, readChunkHeadSize):
		return "", errors.New("wrong head length")
	}
	// Where the chunk covers the head, both must hold the same bytes, or the
	// type would be decided on something the client never gets.
	if q.GetOffset() < int64(len(head)) {
		h := head[q.GetOffset():]
		n := min(len(h), len(data))
		if !bytes.Equal(h[:n], data[:n]) {
			return "", errors.New("head disagrees with data")
		}
	}
	mime, err := readChunkSniff(head)
	if err != nil {
		return "", err
	}
	if mime != c.GetMime() {
		return "", errors.New("mime disagrees with content")
	}
	return mime, nil
}

// readChunkGuestErr maps a guest refusal onto a gRPC error. As in
// readFileGuestCode, the text is untrusted and only picks a kind of "no".
func readChunkGuestErr(msg string) error {
	switch {
	case strings.HasPrefix(msg, "unknown op"): // fcguest/main.go before read_chunk
		return status.Error(codes.FailedPrecondition, "video reads need a newer guest image; update the image and restart the group")
	case strings.Contains(msg, "file changed while it was being read"):
		return status.Error(codes.Aborted, msg)
	}
	return status.Error(readFileGuestCode(msg), msg)
}
