package main

// video.go: the host half of the SendVideo RPC (protocol/koto.proto): one
// video with a prompt. The bytes go client -> spool file -> guest and are
// never all in memory.
//
// The spool file is unlinked as soon as it is open, so however an upload, a
// queued turn or the daemon itself ends, the kernel frees it. Its room on
// the disk is taken at the announced size before the first byte.
//
// The queue carries text, as for pictures (attachments.go): the message names
// the file as "[video: .cs/uploads/vid-..]". When its turn starts, sendNow
// hands every video the text names and the daemon still holds to the guest
// (op put_file, fcguest/putfile.go). The spool is held until the job's done
// channel answers, which every end of a job does, and a turn that runs again
// after a mode change needs the file again.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"koto-protocol/pb"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	videoPieceMax   = 1 << 20   // bytes in one message
	videoGroupMax   = 200 << 20 // bytes waiting per group
	videoTotalMax   = 1 << 30   // and for all groups
	videoGroupFiles = 16        // videos waiting per group: each is an open file
	videoTotalFiles = 64        // and for all groups
	videoFrameMax   = 64 << 10  // the guest's answers to put_file
	videoReasonMax  = 200       // of an error told to the agent
)

// Variables for tests.
var (
	videoHostFree   uint64 = 2 << 30          // stays free on the host's disk
	videoIdle              = 60 * time.Second // without a piece ends the upload
	videoUploadTime        = time.Hour        // the whole upload
	videoPutTime           = 5 * time.Minute  // into the guest
)

const videoOldGuest = "videos need a newer guest image; update the image and restart the group"

// videoSpool is one video on its way to the guest.
type videoSpool struct {
	group, name string
	size        int64
	f           *os.File // has no name on the disk
	once        sync.Once
}

var (
	videoMu     sync.Mutex
	videoSpools = map[string]*videoSpool{} // by slot of group and name (sessKey)
	videoHeld   = map[string]int64{}       // group -> bytes
	videoTotal  int64
)

// videoRoomLocked says whether size more bytes may wait. Caller holds videoMu.
func videoRoomLocked(g string, size int64) error {
	n := 0
	for _, v := range videoSpools {
		if v.group == g {
			n++
		}
	}
	if n >= videoGroupFiles {
		return fmt.Errorf("too many videos are waiting in %s (max %d); try again when they are delivered", g, videoGroupFiles)
	}
	if videoHeld[g]+size > videoGroupMax {
		return fmt.Errorf("too many videos are waiting in %s (max %d MiB); try again when they are delivered", g, videoGroupMax>>20)
	}
	if videoTotal+size > videoTotalMax || len(videoSpools) >= videoTotalFiles {
		return errors.New("too many videos are waiting on this host; try again later")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(vol(g), &fs); err != nil {
		return fmt.Errorf("host disk: %w", err)
	}
	if fs.Bavail*uint64(fs.Bsize) < videoHostFree+uint64(size) {
		return errors.New("the host's disk is too full for this video")
	}
	return nil
}

// openVideoSpool makes the file and takes its room. close gives both back.
func openVideoSpool(g, ext string, size int64) (*videoSpool, error) {
	dir, err := uploadsDir(g)
	if err != nil {
		return nil, err
	}
	videoMu.Lock()
	defer videoMu.Unlock()
	if err := videoRoomLocked(g, size); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("vid-%d-%s%s", time.Now().UnixNano(), randHex(8), ext)
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil {
		f.Close()
		return nil, err
	}
	// So that the next look at the disk sees what this one will use. Not
	// every filesystem can.
	if err := syscall.Fallocate(int(f.Fd()), 0, 0, size); errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		f.Close()
		return nil, errors.New("the host's disk is too full for this video")
	}
	v := &videoSpool{group: g, name: name, size: size, f: f}
	videoSpools[sessKey(g, name)] = v
	videoHeld[g] += size
	videoTotal += size
	return v, nil
}

func (v *videoSpool) close() {
	v.once.Do(func() {
		videoMu.Lock()
		defer videoMu.Unlock()
		delete(videoSpools, sessKey(v.group, v.name))
		if videoHeld[v.group] -= v.size; videoHeld[v.group] == 0 {
			delete(videoHeld, v.group)
		}
		videoTotal -= v.size
		v.f.Close()
	})
}

func (s *kotoServer) SendVideo(st grpc.ClientStreamingServer[pb.VideoPiece, pb.BaseResp]) error {
	err := receiveVideo(st)
	if _, isStatus := status.FromError(err); err != nil && isStatus {
		return err // the stream broke, or the ACL said no
	}
	if err != nil {
		return st.SendAndClose(&pb.BaseResp{Error: flattenInline(err.Error())})
	}
	return st.SendAndClose(&pb.BaseResp{Ok: true})
}

// videoWanted holds the head of an upload against everything that can be
// known before the bytes, and returns the session and the file's ending.
func videoWanted(ctx context.Context, g string, h *pb.VideoHead) (session, ext string, err error) {
	if !validGroupName(g) {
		return "", "", errors.New("invalid group name")
	}
	if h == nil {
		return "", "", errors.New("the first message must carry the head")
	}
	if session, err = normalizeSession(h.GetSession()); err != nil {
		return "", "", err
	}
	if isReservedSession(session) {
		return "", "", errors.New("session " + session + " is reserved for the goal loop")
	}
	if !registeredGroup(g) {
		return "", "", errors.New("no such group " + g + " — spawn it first")
	}
	if _, _, ok := parseCompactCommand(h.GetMsg()); ok {
		return "", "", errors.New("/compact takes no attachments")
	}
	if len(h.GetMsg()) > sendMsgMax-256 { // room for the line that names the file
		return "", "", fmt.Errorf("message is %d bytes; the limit is %d", len(h.GetMsg()), sendMsgMax-256)
	}
	switch h.GetMime() {
	case "video/mp4":
		ext = ".mp4"
	case "video/webm":
		ext = ".webm"
	default:
		return "", "", errReadChunkType
	}
	if h.GetSize() <= 0 {
		return "", "", errors.New("the video is empty")
	}
	if h.GetSize() > sentVideoMaxSize {
		return "", "", fmt.Errorf("the video is larger than %d MiB", sentVideoMaxSize>>20)
	}
	if _, err := uploadsDir(g); err != nil {
		return "", "", err
	}
	videoMu.Lock()
	err = videoRoomLocked(g, h.GetSize())
	videoMu.Unlock()
	if err != nil {
		return "", "", err
	}
	// An old guest image is better known now than when the turn starts. A
	// guest that is down or does not answer is no reason to refuse.
	if readFileRunning(g) {
		resp, err := fcAgentCallCtx(ctx, g, putFileReq("", 0), 5*time.Second, videoFrameMax)
		if err != nil && resp != nil && strings.HasPrefix(err.Error(), "unknown op") {
			return "", "", errors.New(videoOldGuest)
		}
	}
	return session, ext, nil
}

func putFileReq(name string, size int64) *pb.AgentRequest {
	return &pb.AgentRequest{Op: &pb.AgentRequest_PutFile{PutFile: &pb.GuestPutFileReq{Name: name, Size: size}}}
}

// receiveVideo takes one upload and queues its turn. An error that is a gRPC
// status ends the stream, any other is an answer to the client.
func receiveVideo(st grpc.ClientStreamingServer[pb.VideoPiece, pb.BaseResp]) error {
	type got struct {
		p   *pb.VideoPiece
		err error
	}
	// Recv has no deadline of its own. The goroutine holds one piece at most
	// and ends with the stream, which ends when this handler returns.
	pieces, stop := make(chan got), make(chan struct{})
	defer close(stop)
	go func() {
		for {
			p, err := st.Recv()
			select {
			case pieces <- got{p, err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	end := time.NewTimer(videoUploadTime)
	defer end.Stop()
	next := func() (*pb.VideoPiece, error) {
		idle := time.NewTimer(videoIdle)
		defer idle.Stop()
		select {
		case g := <-pieces:
			return g.p, g.err
		case <-idle.C:
			return nil, status.Error(codes.DeadlineExceeded, "the upload stalled")
		case <-end.C:
			return nil, status.Error(codes.DeadlineExceeded, "the upload took too long")
		}
	}

	ctx := st.Context()
	first, err := next()
	if err == io.EOF {
		return errors.New("no video in the request")
	} else if err != nil {
		return err
	}
	g, h := first.GetGroup(), first.GetHead()
	session, ext, err := videoWanted(ctx, g, h)
	if err != nil || h.GetCheck() {
		return err
	}
	v, err := openVideoSpool(g, ext, h.GetSize())
	if err != nil {
		return err
	}
	queued := false
	defer func() {
		if !queued {
			v.close()
		}
	}()

	// Whoever loses the login or the grant while it runs is cut off within
	// seconds, and never gets to queue the turn.
	allowed := func() error { return stillAllowed(ctx, identityOf(ctx).Name, "send", g, true) }
	at, known, asked := int64(0), false, time.Now()

	for {
		p, err := next()
		if err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if time.Since(asked) >= aclStreamRecheck {
			if err := allowed(); err != nil {
				return err
			}
			asked = time.Now()
		}
		n := int64(len(p.GetData()))
		switch {
		case p.GetGroup() != g || p.GetHead() != nil || n == 0 || n > videoPieceMax:
			return errors.New("a broken piece of the video")
		case n > v.size-at:
			return errors.New("the video is larger than announced")
		}
		if _, err := v.f.WriteAt(p.GetData(), at); err != nil {
			emitLogfG("attach", g, "error", "[%s] video spool: %v", g, err)
			return errors.New("the host could not store the video")
		}
		at += n
		if !known && at >= min(v.size, readChunkHeadSize) {
			if err := v.sniff(h.GetMime()); err != nil {
				return err
			}
			known = true
		}
	}
	if at != v.size {
		return fmt.Errorf("the video ended early, after %d of %d bytes", at, v.size)
	}
	if err := ctx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}
	if err := allowed(); err != nil {
		return err
	}
	msg := h.GetMsg() + "\n[video: " + sentVideoDir + "/" + v.name + "]"
	done, err := enqueueSendFrom(g, session, msg, identityOf(ctx).Name, true)
	if err != nil {
		return err
	}
	queued = true
	go func() { <-done; v.close() }()
	registerSession(g, session)
	emitLogfG("attach", g, "info", "video group=%s bytes=%d -> %s/%s", g, v.size, sentVideoDir, v.name)
	return nil
}

// sniff holds the first bytes against the type the client named.
func (v *videoSpool) sniff(want string) error {
	head := make([]byte, min(v.size, readChunkHeadSize))
	if _, err := v.f.ReadAt(head, 0); err != nil {
		return err
	}
	mime, err := readChunkSniff(head)
	if err == nil && mime != want {
		err = errors.New("the video is not of the type it says")
	}
	return err
}

var videoRefRE = regexp.MustCompile(`\[video: \.cs/uploads/(vid-[0-9]+-[0-9a-f]{16}\.(?:mp4|webm))\]`)

// deliverVideos puts the videos msg names into the guest. One that cannot be
// delivered is named as such in the text that comes back, so the turn still
// runs and the agent can say what is missing. This happens before the message
// is sent: unlike an error of fcSendMsg it leaves no turn running in doubt.
func deliverVideos(g, msg string, cancel <-chan struct{}) string {
	seen := map[string]string{}
	return videoRefRE.ReplaceAllStringFunc(msg, func(ref string) string {
		name := videoRefRE.FindStringSubmatch(ref)[1]
		if out, ok := seen[name]; ok {
			return out
		}
		seen[name] = ref
		videoMu.Lock()
		v := videoSpools[sessKey(g, name)]
		videoMu.Unlock()
		if v == nil {
			return ref // delivered earlier, or only text that looks like one
		}
		if err := v.deliver(cancel); err != nil {
			emitLogfG("attach", g, "warn", "[%s] video %s not delivered: %v", g, name, err)
			why := strings.ToValidUTF8(truncateBytes(flattenInline(err.Error()), videoReasonMax), "")
			seen[name] = "[video not delivered: " + why + "]"
		}
		return seen[name]
	})
}

func (v *videoSpool) deliver(cancel <-chan struct{}) error {
	c, err := fcAgentOpen(v.group, putFileReq(v.name, v.size), 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-cancel:
			c.Close()
		case <-stop:
		}
	}()
	_ = c.SetDeadline(time.Now().Add(videoPutTime))
	answer := func() error {
		resp := &pb.AgentResponse{}
		if err := fcReadFrame(c, videoFrameMax, resp); err != nil {
			return fmt.Errorf("agent response: %w", err)
		}
		if why := flattenInline(sanitize(resp.Error)); !resp.Ok {
			if strings.HasPrefix(why, "unknown op") {
				why = videoOldGuest
			}
			return errors.New(why)
		}
		return nil
	}
	if err := answer(); err != nil { // ready
		return err
	}
	if _, err := io.Copy(c, io.NewSectionReader(v.f, 0, v.size)); err != nil {
		return err
	}
	return answer() // done
}
