package main

// upload.go: POST /upload, a prompt with one video. The bytes go from the
// browser's request into the daemon's SendVideo stream through one buffer:
// nothing is kept, neither in memory nor on the disk. The daemon queues the
// prompt only after the last byte, so whatever ends an upload early (cancel,
// a lost connection, a logout) ends the stream and nothing was sent.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

const (
	maxUpload         = 100 << 20              // the daemon's cap for a video that is sent
	maxUploadHead     = 2<<20 + 64<<10         // the text, at most 1 MiB, as JSON
	maxUploadExtra    = maxUploadHead + 64<<10 // all of a request but the video
	uploadPiece       = 256 << 10
	maxSessionUploads = 2
	uploadTime        = time.Hour
)

// Variables for tests.
var (
	uploadStall     = 30 * time.Second // the browser may take this long for one piece
	uploadCheckTime = 15 * time.Second
	uploadDoneTime  = 30 * time.Second // the daemon's answer after the last byte
)

// videoSender is the daemon's SendVideo RPC (pb.KotoClient satisfies it).
type videoSender interface {
	SendVideo(ctx context.Context, opts ...grpc.CallOption) (grpc.ClientStreamingClient[pb.VideoPiece, pb.BaseResp], error)
}

// uploadHead is the JSON before the video.
type uploadHead struct {
	Group   string `json:"group"`
	Session string `json:"session"`
	Text    string `json:"text"`
	Mime    string `json:"mime"`
	Size    int64  `json:"size"`
}

// refusal is an answer to the browser: a status and a plain sentence.
type refusal struct {
	code int
	msg  string
}

func (e *refusal) Error() string { return e.msg }

func refuse(code int, format string, a ...any) error {
	return &refusal{code, fmt.Sprintf(format, a...)}
}

// handleUpload serves POST /upload. As application/json the body is the head
// alone and asks whether the video would be taken: a refusal in the middle of
// an upload reaches a browser as a broken connection without a reason. As
// multipart/form-data it is "head" and then "video", and sends. 204 for yes.
func (s *server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	if s.sender == nil {
		http.Error(w, "no SendVideo RPC behind this bridge", http.StatusNotImplemented)
		return
	}
	release, ok := s.takeUpload(r)
	if !ok {
		h.Set("Retry-After", "2")
		http.Error(w, "other uploads are running in this login, wait for one to end", http.StatusTooManyRequests)
		return
	}
	defer release()
	err := s.upload(w, r)
	if r.Context().Err() != nil {
		return // nobody listens, or cutAnswer cuts
	}
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var no *refusal
	if !errors.As(err, &no) {
		log.Printf("upload: %v", err)
		no = &refusal{http.StatusBadGateway, "the koto daemon did not take the video"}
	}
	// What is left of the body is not wanted, and cannot be told from the
	// next request.
	h.Set("Connection", "close")
	http.Error(w, no.msg, no.code)
}

func (s *server) upload(w http.ResponseWriter, r *http.Request) error {
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	check := kind == "application/json"
	switch {
	case err != nil, !check && (kind != "multipart/form-data" || params["boundary"] == ""):
		return refuse(http.StatusUnsupportedMediaType, "want multipart/form-data or application/json")
	case r.ContentLength < 0:
		return refuse(http.StatusLengthRequired, "the length of the upload is required")
	case r.ContentLength > maxUpload+maxUploadExtra, check && r.ContentLength > maxUploadHead:
		return tooLarge()
	}
	limit := uploadTime
	if check {
		limit = uploadCheckTime
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	body := &pacedBody{r: r.Body, ctx: ctx, rc: http.NewResponseController(w)}
	stop := context.AfterFunc(ctx, body.cut)
	defer stop()

	if check {
		hd, err := readUploadHead(body)
		if err != nil {
			return err
		}
		body.done()
		return s.askVideo(ctx, hd)
	}
	parts := multipart.NewReader(body, params["boundary"])
	p, err := parts.NextRawPart()
	if err != nil || p.FormName() != "head" {
		return errBrokenUpload
	}
	hd, err := readUploadHead(p)
	if err != nil {
		return err
	}
	if p, err = parts.NextRawPart(); err != nil || p.FormName() != "video" {
		return errBrokenUpload
	}
	return s.passVideo(ctx, hd, p, body)
}

var errBrokenUpload = &refusal{http.StatusBadRequest, "the upload is broken or ended early; nothing was sent"}

func tooLarge() error {
	return refuse(http.StatusRequestEntityTooLarge, "the video is larger than %d MiB", maxUpload>>20)
}

func readUploadHead(r io.Reader) (hd uploadHead, err error) {
	b, err := io.ReadAll(io.LimitReader(r, maxUploadHead+1))
	switch {
	case err != nil:
		return hd, errBrokenUpload
	case len(b) > maxUploadHead:
		return hd, refuse(http.StatusRequestEntityTooLarge, "the text is too long")
	case json.Unmarshal(b, &hd) != nil || hd.Group == "":
		return hd, errBrokenUpload
	case hd.Mime != "video/mp4" && hd.Mime != "video/webm":
		return hd, refuse(http.StatusUnsupportedMediaType, "not an mp4 or webm video")
	case hd.Size < 1:
		return hd, refuse(http.StatusBadRequest, "the video is empty")
	case hd.Size > maxUpload:
		return hd, tooLarge()
	}
	return hd, nil
}

func (hd uploadHead) piece(check bool) *pb.VideoPiece {
	return &pb.VideoPiece{Group: hd.Group, Head: &pb.VideoHead{
		Session: normSession(hd.Session), Msg: hd.Text, Mime: hd.Mime, Size: hd.Size, Check: check}}
}

// askVideo asks the daemon whether it would take the video.
func (s *server) askVideo(ctx context.Context, hd uploadHead) error {
	st, err := s.sender.SendVideo(ctx)
	if err != nil {
		return uploadError(err, false)
	}
	_ = st.Send(hd.piece(true)) // the answer says why, if not
	return uploadAnswer(st, false)
}

// passVideo hands video on, piece by piece. A stream that is left without
// CloseSend is cancelled with ctx: the daemon drops what it has.
func (s *server) passVideo(ctx context.Context, hd uploadHead, video io.Reader, body *pacedBody) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := s.sender.SendVideo(ctx)
	if err != nil {
		return uploadError(err, false)
	}
	if st.Send(hd.piece(false)) != nil {
		return uploadAnswer(st, false)
	}
	buf := make([]byte, uploadPiece)
	for left := hd.Size; left > 0; {
		n, err := io.ReadFull(video, buf[:min(left, uploadPiece)])
		if err != nil {
			return errBrokenUpload
		}
		if st.Send(&pb.VideoPiece{Group: hd.Group, Data: buf[:n]}) != nil {
			return uploadAnswer(st, false) // the daemon stopped listening, and says why
		}
		left -= int64(n)
	}
	// The end of the part proves that the request is whole.
	if n, err := video.Read(buf[:1]); n > 0 {
		return refuse(http.StatusBadRequest, "the video is larger than announced; nothing was sent")
	} else if err != io.EOF {
		return errBrokenUpload
	}
	body.done()
	late := time.AfterFunc(uploadDoneTime, cancel)
	defer late.Stop()
	return uploadAnswer(st, true)
}

// uploadAnswer ends the stream and reads the daemon's answer. whole says that
// it had all of the video, and so may have queued the prompt.
func uploadAnswer(st grpc.ClientStreamingClient[pb.VideoPiece, pb.BaseResp], whole bool) error {
	resp, err := st.CloseAndRecv()
	if err != nil {
		return uploadError(err, whole)
	}
	if !resp.GetOk() {
		return refuse(http.StatusConflict, "%s", resp.GetError())
	}
	return nil
}

func uploadError(err error, whole bool) error {
	switch status.Code(err) {
	case codes.Unimplemented:
		return refuse(http.StatusNotImplemented, "this koto daemon cannot take videos, update it")
	case codes.PermissionDenied:
		return refuse(http.StatusForbidden, "sending to this group is not allowed")
	}
	log.Printf("upload: %v", err)
	if whole {
		return refuse(http.StatusBadGateway, "the video arrived, but koto did not confirm it; look at the chat before you send it again")
	}
	return refuse(http.StatusBadGateway, "the koto daemon did not take the video; nothing was sent")
}

// pacedBody gives every read of the body uploadStall, in place of the time
// limitBody has for a whole one.
type pacedBody struct {
	r   io.Reader
	ctx context.Context
	rc  *http.ResponseController
}

func (b *pacedBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(uploadStall))
	// After the deadline, not before: this may just have undone the one of cut.
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.r.Read(p)
}

// cut ends a read that waits.
func (b *pacedBody) cut() { _ = b.rc.SetReadDeadline(time.Now()) }

// done takes the deadline away once the body is read: net/http goes on
// reading to see whether the browser leaves, and a timeout looks like that.
func (b *pacedBody) done() {
	_, _ = io.Copy(io.Discard, io.LimitReader(b, 1<<10)) // what follows the last boundary
	_ = b.rc.SetReadDeadline(time.Time{})
}

// takeUpload counts one running upload of the request's session, false at
// the cap.
func (s *server) takeUpload(r *http.Request) (release func(), ok bool) {
	return s.take(s.uploads, maxSessionUploads, r)
}

// sentVideoLine says whether a line of a prompt is the one the daemon adds for
// a video (daemon/video.go), or the one that says that it did not arrive.
func sentVideoLine(line string) bool {
	if strings.HasPrefix(line, "[video not delivered: ") {
		return strings.HasSuffix(line, "]")
	}
	name, ok := strings.CutPrefix(line, "[video: .cs/uploads/vid-")
	num, rest, cut := strings.Cut(name, "-")
	id, ext, dot := strings.Cut(rest, ".")
	return ok && cut && dot && num != "" && strings.Trim(num, "0123456789") == "" &&
		len(id) == 16 && strings.Trim(id, "0123456789abcdef") == "" && (ext == "mp4]" || ext == "webm]")
}
