package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

const (
	maxVideo      = 512 << 20 // the daemon's cap for one video, re-checked here
	maxVideoChunk = 2 << 20   // the daemon's cap for one answer
	// firstVideoChunk is what the first read after a seek asks for. Players
	// probe (Safari: bytes=0-1) and seek a lot; later reads ask for maxVideoChunk.
	firstVideoChunk = 256 << 10
)

// Variables for tests.
var (
	videoRPCTimeout = 30 * time.Second // one ReadFileChunk RPC
	// videoStall is how long the browser may take for one chunk. A paused
	// player stops reading; past this the connection is dropped and the
	// player asks for the rest with a new Range request.
	videoStall = 10 * time.Minute
	// A chunk that fails for the moment is asked for again, this often.
	videoRetries   = 3
	videoRetryWait = 2 * time.Second
)

// videoReader is the daemon's ReadFileChunk RPC (pb.KotoClient satisfies it).
type videoReader interface {
	ReadFileChunk(ctx context.Context, in *pb.ReadFileChunkReq, opts ...grpc.CallOption) (*pb.ReadFileChunkResp, error)
}

// videoStatus maps a ReadFileChunk error to an HTTP status.
func videoStatus(err error) int {
	switch status.Code(err) {
	case codes.FailedPrecondition, codes.Aborted: // not a video, too large, old guest image; changed
		return http.StatusConflict
	case codes.ResourceExhausted: // every video slot is taken
		return http.StatusServiceUnavailable
	}
	return fileStatus(err)
}

// videoFile reads one version of one guest video as an io.ReadSeeker, holding
// at most one chunk. The first chunk call (stat) fixes identity, size and
// type; every later answer must match them.
type videoFile struct {
	ctx    context.Context
	rpc    videoReader
	req    *pb.ReadFileChunkReq // group, session, path
	id     string
	mime   string
	size   int64
	pos    int64
	buf    []byte // unread bytes at pos
	next   int64  // length of the next chunk
	before func() // called ahead of every chunk
	err    error  // first failure, sticky
}

// retried is chunk, asked again when a file already being read hits a busy or
// slow guest for a moment: one late answer must not end a whole video. The
// identity ties the repeat to the same version of the file.
func (v *videoFile) retried(off, n int64) (*pb.ReadFileChunkResp, error) {
	for try := 0; ; try++ {
		c, err := v.chunk(off, n)
		if code := status.Code(err); err == nil || try == videoRetries || v.ctx.Err() != nil || code != codes.Unavailable && code != codes.ResourceExhausted {
			return c, err
		}
		select {
		case <-v.ctx.Done():
			return nil, err
		case <-time.After(videoRetryWait):
		}
	}
}

// chunk does one RPC and checks the answer against what was asked.
func (v *videoFile) chunk(off, n int64) (*pb.ReadFileChunkResp, error) {
	ctx, cancel := context.WithTimeout(v.ctx, videoRPCTimeout)
	defer cancel()
	c, err := v.rpc.ReadFileChunk(ctx, &pb.ReadFileChunkReq{
		Group: v.req.Group, Session: v.req.Session, Path: v.req.Path, Offset: off, Length: n, Identity: v.id,
	})
	if err != nil {
		return nil, err
	}
	switch total := c.GetTotal(); {
	case total < 1 || total > maxVideo || (v.id != "" && total != v.size):
		return nil, fmt.Errorf("daemon returned a total of %d bytes", total)
	case c.GetOffset() != off || int64(len(c.GetData())) != max(0, min(n, total-off)):
		return nil, fmt.Errorf("daemon returned %d bytes at %d, asked for %d at %d", len(c.GetData()), c.GetOffset(), n, off)
	case !videoIDValid(c.GetIdentity()) || (v.id != "" && c.GetIdentity() != v.id):
		return nil, fmt.Errorf("daemon returned identity %q", c.GetIdentity())
	case c.GetMime() != "video/mp4" && c.GetMime() != "video/webm", v.mime != "" && c.GetMime() != v.mime:
		return nil, fmt.Errorf("daemon returned type %q", c.GetMime())
	}
	return c, nil
}

// videoIDValid: 32 lower case hex digits; it becomes the ETag header.
func videoIDValid(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

// stat pins the version. No file bytes are read.
func (v *videoFile) stat() error {
	c, err := v.chunk(0, 0)
	if err != nil {
		return err
	}
	v.id, v.mime, v.size, v.next = c.Identity, c.Mime, c.Total, firstVideoChunk
	return nil
}

func (v *videoFile) Read(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(v.buf) == 0 {
		if v.pos >= v.size {
			return 0, io.EOF
		}
		v.before()
		if v.err = v.ctx.Err(); v.err != nil { // cut: before may have undone the deadline of cutAnswer
			return 0, v.err
		}
		c, err := v.retried(v.pos, v.next)
		if err != nil {
			v.err = err
			return 0, err
		}
		v.buf, v.next = c.Data, maxVideoChunk
	}
	n := copy(p, v.buf)
	v.buf = v.buf[n:]
	v.pos += int64(n)
	return n, nil
}

func (v *videoFile) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		off += v.pos
	case io.SeekEnd:
		off += v.size
	}
	if off < 0 {
		return 0, errors.New("seek before the start")
	}
	if off != v.pos {
		v.pos, v.buf, v.next = off, nil, firstVideoChunk
	}
	return off, nil
}

// handleVideo serves GET /video?group=G&path=P[&session=S]: a guest
// /workspace video (mp4, webm) for a video element, streamed through the
// daemon's ReadFileChunk RPC with single Range support. The browser's reading
// speed paces the RPCs and a closed connection ends them. The ETag is the
// file's identity: if the file changes while it is sent, the connection is cut
// short of its Content-Length, never continued with other bytes.
func (s *server) handleVideo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	group, path := q.Get("group"), q.Get("path")
	if group == "" || path == "" {
		http.Error(w, "group and path are required", http.StatusBadRequest)
		return
	}
	if s.videos == nil {
		http.Error(w, "no ReadFileChunk RPC behind this bridge", http.StatusNotImplemented)
		return
	}
	release, ok := s.takeVideo(r)
	if !ok {
		w.Header().Set("Retry-After", "2")
		http.Error(w, fmt.Sprintf("%d videos are open in this login, close one", maxSessionVideos), http.StatusTooManyRequests)
		return
	}
	defer release()
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	rc := http.NewResponseController(w)
	v := &videoFile{
		ctx: r.Context(), rpc: s.videos,
		req:    &pb.ReadFileChunkReq{Group: group, Session: q.Get("session"), Path: path},
		before: func() { _ = rc.SetWriteDeadline(time.Now().Add(videoStall)) },
	}
	if err := v.stat(); err != nil {
		code, msg := videoStatus(err), status.Convert(err).Message()
		switch code {
		case http.StatusBadGateway:
			log.Printf("video %s/%s: %v", group, path, err)
		case http.StatusNotImplemented:
			msg = "this koto daemon cannot stream video, update it"
		case http.StatusServiceUnavailable:
			h.Set("Retry-After", "2")
		}
		http.Error(w, http.StatusText(code)+": "+msg, code)
		return
	}
	h.Set("Content-Type", v.mime)
	h.Set("ETag", `"`+v.id+`"`)
	// A server may ignore Range. Do so for several ranges in one request (no
	// player sends them, and each would cost the guest a chunk) and for units
	// other than bytes; both get the whole file.
	if rg := r.Header.Get("Range"); strings.Contains(rg, ",") || !strings.HasPrefix(rg, "bytes=") || len(r.Header.Values("Range")) > 1 {
		r.Header.Del("Range")
	}
	// No modification time: it has one-second resolution, so an If-Range date
	// could join two versions. Only the ETag resumes.
	http.ServeContent(w, r, "", time.Time{}, v)
	if v.err != nil {
		if r.Context().Err() == nil {
			log.Printf("video %s/%s: stopped at byte %d of %d: %v", group, path, v.pos, v.size, v.err)
		}
		panic(http.ErrAbortHandler) // headers are out: only a broken connection says "incomplete"
	}
	if r.Context().Err() != nil {
		return // keep the deadline of cutAnswer
	}
	_ = rc.SetWriteDeadline(time.Time{}) // the connection may serve another request
}
