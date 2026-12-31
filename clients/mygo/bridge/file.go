package main

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

// maxFile is the GET /file cap, the same 10 MiB the daemon enforces; the
// bridge re-checks what the daemon returns.
const maxFile = 10 << 20

// fileTimeout bounds one ReadFile RPC.
const fileTimeout = 30 * time.Second

// fileRecvMax is what one ReadFile answer may weigh: maxFile and room for
// its framing. gRPC's own default, 4 MiB, holds for every other call.
const fileRecvMax = 16 << 20

// fileReader is the daemon's ReadFile RPC (pb.KotoClient satisfies it).
type fileReader interface {
	ReadFile(ctx context.Context, in *pb.ReadFileReq, opts ...grpc.CallOption) (*pb.ReadFileResp, error)
}

// fileMimes are the types /file serves (contract v0, ReadFile's list).
var fileMimes = map[string]string{
	"image/png":     "image/png",
	"image/jpeg":    "image/jpeg",
	"image/gif":     "image/gif",
	"image/webp":    "image/webp",
	"text/plain":    "text/plain; charset=utf-8",
	"text/markdown": "text/markdown; charset=utf-8",
}

// fileStatus maps a ReadFile error to an HTTP status.
func fileStatus(err error) int {
	switch status.Code(err) {
	case codes.NotFound:
		return http.StatusNotFound
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.InvalidArgument:
		return http.StatusBadRequest
	case codes.FailedPrecondition:
		return refusedStatus(status.Convert(err).Message())
	case codes.ResourceExhausted:
		if strings.Contains(err.Error(), "message larger than max") { // fileRecvMax
			return http.StatusRequestEntityTooLarge
		}
		return http.StatusTooManyRequests // the daemon's limit on reads at once
	case codes.Unavailable:
		return http.StatusServiceUnavailable
	case codes.Unimplemented:
		return http.StatusNotImplemented
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

// refusedStatus is the status for a file that is there but is not served.
// The daemon has one code for all of these, so its words decide
// (fcguest/readfile_check.go); they only pick between statuses that mean no.
func refusedStatus(msg string) int {
	switch {
	case strings.Contains(msg, "file is larger than"):
		return http.StatusRequestEntityTooLarge
	case strings.Contains(msg, "image is ") && strings.Contains(msg, "larger than"):
		return http.StatusUnprocessableEntity
	case strings.Contains(msg, "file type not allowed"), strings.Contains(msg, "not a regular file"),
		strings.Contains(msg, " header: "), strings.Contains(msg, "empty dimensions"):
		return http.StatusUnsupportedMediaType
	}
	return http.StatusBadGateway
}

// handleFile serves GET /file?group=G&path=P[&session=S][&preview=1]: a guest
// /workspace file through the daemon's ReadFile RPC, with preview a small copy
// of a large picture, made in the guest. The body is the
// file, typed by the daemon's sniffed mime (re-checked against the list),
// never sniffed by the browser, never cached, and sandboxed by CSP.
func (s *server) handleFile(w http.ResponseWriter, r *http.Request) {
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
	if s.files == nil {
		http.Error(w, "no ReadFile RPC behind this bridge", http.StatusNotImplemented)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), fileTimeout)
	defer cancel()
	resp, err := s.files.ReadFile(ctx, &pb.ReadFileReq{Group: group, Session: q.Get("session"), Path: path, Preview: q.Get("preview") == "1"},
		grpc.MaxCallRecvMsgSize(fileRecvMax))
	if err != nil {
		code := fileStatus(err)
		if code == http.StatusBadGateway {
			log.Printf("file %s/%s: %v", group, path, err)
		}
		http.Error(w, http.StatusText(code)+": "+status.Convert(err).Message(), code)
		return
	}
	ct, ok := fileMimes[resp.GetMime()]
	if !ok || len(resp.GetData()) > maxFile {
		log.Printf("file %s/%s: daemon returned %q, %d bytes: refused", group, path, resp.GetMime(), len(resp.GetData()))
		http.Error(w, "daemon returned a file outside the allowed types or size", http.StatusBadGateway)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Length", strconv.Itoa(len(resp.GetData())))
	if r.Method == http.MethodHead {
		return
	}
	w.Write(resp.GetData())
}
