package main

// readfile.go: the ReadFile RPC (protocol/koto.proto). Lets a client show an
// image or a text file the agent wrote in a group's guest /workspace.
//
// The workspace lives inside the guest VM, so the read is one agent op
// (read_file, fcguest/readfile.go) over the host->guest agent port: one
// framed request, one framed response bounded by fcFrameMaxGuest. The guest
// enforces the path, nofollow, regular-file, size, mime and dimension rules
// (readfile_check.go); this side cleans the path before it leaves the host
// and re-applies the size, mime and dimension rules to the bytes that come
// back, since the guest is untrusted. A preview (ReadFileReq.preview) is made
// in the guest and is one more image to these rules: the host reads the header
// of what comes back and decodes no picture.
//
// Never boots a VM: a stopped (or unknown) group answers codes.Unavailable,
// like every other observability verb (Jobs, JobLogs). Authorization is the
// ACL interceptor's (acl.go targetOf: read_file, group-scoped like history
// and job_logs); session is validated and otherwise informational, the
// workspace is per group.

import (
	"context"
	"strings"
	"time"

	"koto-protocol/pb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// readFileMaxGlobal bounds concurrent ReadFile calls: each one can hold a
// 10 MiB response twice over (frame + proto) on the daemon heap.
const readFileMaxGlobal = 4

const readFileTimeout = 15 * time.Second

var readFileSem = make(chan struct{}, readFileMaxGlobal)

// Seams for tests: whether the group's VM is up, and the agent round trip.
var (
	readFileRunning = fcRunning
	readFileCall    = fcAgentCall
)

func (s *kotoServer) ReadFile(_ context.Context, r *pb.ReadFileReq) (*pb.ReadFileResp, error) {
	return readFileRPC(r)
}

func readFileRPC(r *pb.ReadFileReq) (*pb.ReadFileResp, error) {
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
	if !readFileRunning(r.GetGroup()) {
		return nil, status.Error(codes.Unavailable, "group not running")
	}
	select {
	case readFileSem <- struct{}{}:
		defer func() { <-readFileSem }()
	default:
		return nil, status.Error(codes.ResourceExhausted, "too many concurrent file reads; retry shortly")
	}
	resp, err := readFileCall(r.GetGroup(), &pb.AgentRequest{Op: &pb.AgentRequest_ReadFile{
		ReadFile: &pb.GuestReadFileReq{Path: rel, Preview: r.GetPreview()},
	}}, readFileTimeout)
	if err != nil {
		if resp == nil {
			// Dial/transport failure: the VM went away or is not answering.
			return nil, status.Error(codes.Unavailable, flattenInline(sanitize(err.Error())))
		}
		// The guest refused (already sanitized + flattened by fcAgentCall).
		return nil, status.Error(readFileGuestCode(err.Error()), err.Error())
	}
	f := resp.GetFile()
	if f == nil {
		return nil, status.Error(codes.Internal, "guest returned no file")
	}
	mime, err := readFileSniff(rel, f.GetData())
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	if mime != f.GetMime() {
		return nil, status.Error(codes.Internal, "guest mime disagrees with content")
	}
	return &pb.ReadFileResp{
		Mime:  mime,
		Data:  f.GetData(),
		Size:  int64(len(f.GetData())),
		Mtime: f.GetMtime(),
	}, nil
}

// readFileGuestCode maps a guest refusal onto a gRPC code. The text is the
// guest's (untrusted) and only picks between codes that all mean "no".
func readFileGuestCode(msg string) codes.Code {
	switch {
	case strings.Contains(msg, "no such file"):
		return codes.NotFound
	case strings.Contains(msg, "symlinks are not followed"), strings.Contains(msg, "leaves /workspace"),
		strings.Contains(msg, "path may not"), strings.Contains(msg, "outside /workspace"), strings.Contains(msg, "hidden path"):
		return codes.PermissionDenied
	}
	return codes.FailedPrecondition
}
