package main

// voice.go: voice messages, the daemon's half (docs/voice.md). koto-web sends a
// recording over a unix socket, the daemon starts the speech helper for it in a
// jail (voicejail.go) and sends the text back. Optional: without the helper and
// the model, or with other files than the pinned ones, the answer is "not
// installed" and nothing is ever started.
//
// The recording and the text are never logged and never written to disk. The
// helper's stderr is dropped for the same reason.

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/cpu"
	"golang.org/x/sys/unix"
)

// voicePins is the only helper and the only model this koto runs, in the
// format of sha256sum. voice/build.sh builds against the same file.
//
//go:embed voice.sha256
var voicePins string

const (
	voiceHelperName = "koto-voice"
	voiceModelName  = "ggml-base.en-q5_1.bin"
	voiceDefaultDir = webLibDir + "/voice"

	voiceMaxBytes = 960000  // 30 s of 16 kHz mono, 16 bit
	voiceOpusBit  = 1 << 31 // in the byte count of a request: Opus packets
	voiceMaxText  = 16384
	voiceMaxConns = 8 // each may hold one recording in memory
)

// The first byte that the helper reads says what follows (voice/decode.h).
const (
	voiceSamples byte = 1
	voiceOpus    byte = 2
)

// The status byte of a reply.
const (
	voiceOK byte = iota
	voiceBusy
	voiceTooLong
	voiceFailed
	voiceAbsent
)

var errVoiceAbsent = errors.New("not installed")

type voiceServer struct {
	helper, model voiceFile
	sock          string // the socket koto-web talks to
	root          string // empty directory the jail is mounted on
	limits        voiceLimits
	wall          time.Duration // for one recording
	readWait      time.Duration // for a request to arrive

	ctx    context.Context // done = the daemon stops
	cancel context.CancelFunc
	ln     net.Listener
	conns  chan struct{}
	turn   chan struct{} // held by the one helper that runs
	wg     sync.WaitGroup

	mu  sync.Mutex
	was map[string]voiceSeen // by path
}

// voiceSeen is the identity a file had when it was hashed.
type voiceSeen struct {
	dev, ino     uint64
	size         int64
	mtime, ctime syscall.Timespec
	sha          string
}

func voicePin(name string) string {
	for _, l := range strings.Split(voicePins, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[1] == name {
			return f[0]
		}
	}
	return ""
}

// voiceDir is where the helper and the model are. KOTO_VOICE_DIR is for a
// daemon that runs from a clone; the files have to be the pinned ones anyway.
func voiceDir() string {
	if d := os.Getenv("KOTO_VOICE_DIR"); filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	return voiceDefaultDir
}

func newVoiceServer(stateDir, dir string) *voiceServer {
	ctx, cancel := context.WithCancel(context.Background())
	return &voiceServer{
		helper: voiceFile{filepath.Join(dir, voiceHelperName), voicePin(voiceHelperName)},
		model:  voiceFile{filepath.Join(dir, voiceModelName), voicePin(voiceModelName)},
		sock:   filepath.Join(stateDir, "run", "voice.sock"),
		root:   filepath.Join(stateDir, "run", "voice-root"),
		// Measured (docs/voice.md): about 150 MB of memory, 8 to 25 s of CPU.
		limits: voiceLimits{MemBytes: 768 << 20, CPUSecs: 120, Procs: 8},
		// koto-web waits 90 s, so it still hears that it took too long.
		wall:     80 * time.Second,
		readWait: 10 * time.Second,
		ctx:      ctx, cancel: cancel,
		conns: make(chan struct{}, voiceMaxConns),
		turn:  make(chan struct{}, 1),
		was:   map[string]voiceSeen{},
	}
}

// installed says why voice messages do not work, or nil. The hashes are
// remembered for as long as the files stay the same, so asking is cheap. The
// jail checks them again for every recording, without remembering anything.
func (v *voiceServer) installed() error {
	if err := voiceCPU(); err != nil {
		return err
	}
	for _, f := range []struct {
		voiceFile
		mode os.FileMode
	}{{v.helper, 0o005}, {v.model, 0o004}} {
		if err := v.check(f.voiceFile, f.mode); err != nil {
			return fmt.Errorf("%w: %v", errVoiceAbsent, err)
		}
	}
	return nil
}

func (v *voiceServer) check(f voiceFile, mode os.FileMode) error {
	if len(f.SHA256) != 64 {
		return fmt.Errorf("no pinned hash for %s", f.Path)
	}
	fi, err := os.Lstat(f.Path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", f.Path)
	}
	if fi.Mode().Perm()&mode != mode { // the helper's uid owns neither file
		return fmt.Errorf("%s has mode %v, others need %v", f.Path, fi.Mode().Perm(), mode)
	}
	now := voiceSeen{dev: uint64(st.Dev), ino: st.Ino, size: st.Size, mtime: st.Mtim, ctime: st.Ctim}
	v.mu.Lock()
	defer v.mu.Unlock()
	seen := v.was[f.Path]
	now.sha = seen.sha
	if seen.sha == "" || seen != now {
		if now.sha, err = voiceHash(f.Path); err != nil {
			return err
		}
		v.was[f.Path] = now
	}
	if now.sha != f.SHA256 {
		return fmt.Errorf("%s has sha256 %s, want %s", f.Path, now.sha, f.SHA256)
	}
	return nil
}

// voiceCPU: the helper is built for x86-64 with AVX2 and would die on others.
func voiceCPU() error {
	if runtime.GOARCH != "amd64" || !cpu.X86.HasAVX2 || !cpu.X86.HasFMA || !cpu.X86.HasBMI2 {
		return fmt.Errorf("%w: this CPU has no AVX2", errVoiceAbsent)
	}
	return nil
}

// ---- the socket ------------------------------------------------------------

// start listens on the socket, 0600 in a 0700 directory as the pair socket.
func (v *voiceServer) start() error {
	if err := os.MkdirAll(v.root, 0o700); err != nil {
		return err
	}
	_ = os.Remove(v.sock)
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", v.sock)
	syscall.Umask(old)
	if err != nil {
		return err
	}
	v.ln = l
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				if v.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
					return
				}
				time.Sleep(100 * time.Millisecond) // out of descriptors, say
				continue
			}
			v.wg.Add(1)
			go func() {
				defer v.wg.Done()
				v.handle(c.(*net.UnixConn))
			}()
		}
	}()
	return nil
}

// stop ends a running helper and waits for it, but not for long.
func (v *voiceServer) stop() {
	v.cancel()
	if v.ln != nil {
		v.ln.Close()
	}
	done := make(chan struct{})
	go func() { v.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	_ = os.Remove(v.sock)
}

// handle serves one connection, which is one request:
//
//	request  uint32 byte count, samples; with voiceOpusBit in the count, Opus
//	reply    status byte, uint32 byte count, text
//
// little endian. A request without sound asks only whether voice messages are
// installed, and never waits for the helper. Nothing here looks into the sound:
// Opus is decoded by the helper, in its jail, and never to more than 30 s.
func (v *voiceServer) handle(c *net.UnixConn) {
	defer c.Close()
	if uid, err := webPeerUID(c); err != nil || uid != os.Getuid() {
		emitLogf("voice", "error", "voice socket: refused peer uid %d (not the daemon's)", uid)
		return
	}
	defer context.AfterFunc(v.ctx, func() { c.Close() })()
	select {
	case v.conns <- struct{}{}:
		defer func() { <-v.conns }()
	default:
		v.reply(c, voiceBusy, "")
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(v.readWait))
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return
	}
	n, format := binary.LittleEndian.Uint32(head[:]), voiceSamples
	if n&voiceOpusBit != 0 {
		n, format = n&^voiceOpusBit, voiceOpus
	}
	if n > voiceMaxBytes {
		v.reply(c, voiceTooLong, "")
		return
	}
	sound := make([]byte, 1+n)
	sound[0] = format
	if _, err := io.ReadFull(c, sound[1:]); err != nil {
		return // gone, or too slow: nobody to answer
	}
	st, text := v.answer(c, sound)
	v.reply(c, st, text)
}

// answer has the helper work on sound: the format byte, then the recording.
func (v *voiceServer) answer(c *net.UnixConn, sound []byte) (byte, string) {
	size := len(sound) - 1
	if err := v.installed(); err != nil {
		if size > 0 {
			emitLogf("voice", "warn", "voice message refused: %v", err)
		}
		return voiceAbsent, ""
	}
	if size == 0 {
		return voiceOK, ""
	}
	if sound[0] == voiceSamples && size%2 != 0 {
		return voiceFailed, ""
	}
	select {
	case v.turn <- struct{}{}:
		defer func() { <-v.turn }()
	default:
		return voiceBusy, ""
	}
	ctx, cancel := context.WithTimeout(v.ctx, v.wall)
	defer cancel()
	go voiceWatchPeer(ctx, c, cancel)
	began := time.Now()
	text, err := v.run(ctx, sound)
	took, what := time.Since(began).Round(10*time.Millisecond), fmt.Sprintf("%.1f s", float64(size)/32000)
	if sound[0] == voiceOpus { // how long it is only the helper knows
		what = fmt.Sprintf("%.1f kB", float64(size)/1000)
	}
	switch {
	case errors.Is(err, errVoiceAbsent):
		emitLogf("voice", "error", "voice message refused: %v", err)
		return voiceAbsent, ""
	case err != nil:
		emitLogf("voice", "warn", "voice message of %s failed after %s: %v", what, took, err)
		return voiceFailed, ""
	}
	emitLogf("voice", "info", "voice message of %s transcribed in %s", what, took)
	return voiceOK, text
}

// reply writes the answer. What the client still wants to send is read and
// dropped for a moment: closing on top of it could cost it the answer.
func (v *voiceServer) reply(c *net.UnixConn, st byte, text string) {
	b := binary.LittleEndian.AppendUint32([]byte{st}, uint32(len(text)))
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write(append(b, text...)); err != nil {
		return
	}
	_ = c.CloseWrite()
	_, _ = io.Copy(io.Discard, io.LimitReader(c, 4*voiceMaxBytes))
}

// voiceWatchPeer cancels when the client has gone: nobody wants the text any
// more, and the next recording should not wait for it. A client that only shut
// down its sending side is still there.
func voiceWatchPeer(ctx context.Context, c *net.UnixConn, cancel context.CancelFunc) {
	raw, err := c.SyscallConn()
	if err != nil {
		return
	}
	for {
		gone := false
		err := raw.Control(func(fd uintptr) {
			p := []unix.PollFd{{Fd: int32(fd)}} // POLLHUP is always reported
			if n, err := unix.Poll(p, 0); err == nil && n > 0 {
				gone = p[0].Revents&(unix.POLLHUP|unix.POLLERR) != 0
			}
		})
		if gone || err != nil {
			cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// ---- one recording ---------------------------------------------------------

// voiceOutput keeps what the helper prints and gives up at the first byte too
// many. The buffer is a field, not embedded: io.Copy would find its ReadFrom and
// go around the limit.
type voiceOutput struct {
	buf  bytes.Buffer
	over context.CancelFunc
}

func (o *voiceOutput) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > voiceMaxText {
		o.over()
		return 0, errors.New("too much text")
	}
	return o.buf.Write(p)
}

// run starts the helper in its jail, gives it the recording and returns the
// text. When it returns, the helper is gone.
func (v *voiceServer) run(ctx context.Context, sound []byte) (string, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	pr, pw, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer pr.Close()
	cmd, err := voiceJailCommand(voiceJailSpec{Root: v.root, UID: voiceJailUID, Nice: fcVMNice,
		Helper: v.helper, Model: v.model, Limits: v.limits}, pw)
	if err != nil {
		pw.Close()
		return "", err
	}
	out := &voiceOutput{over: func() { cancel(errors.New("the helper printed too much")) }}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(sound), out
	cmd.WaitDelay = 2 * time.Second

	// The helper dies with the thread that started it (PR_SET_PDEATHSIG).
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = cmd.Start()
	pw.Close()
	if err != nil {
		return "", err
	}
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	report, _ := io.ReadAll(io.LimitReader(pr, 1024))
	err = cmd.Wait()
	switch {
	case voiceIsHashError(string(report)):
		return "", fmt.Errorf("%w: %s", errVoiceAbsent, report)
	case len(report) > 0:
		return "", fmt.Errorf("jail: %s", report)
	case ctx.Err() != nil:
		return "", context.Cause(ctx)
	case err != nil:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("helper: %v", ee.ProcessState)
		}
		return "", err
	}
	return voiceClean(out.buf.Bytes()), nil
}

// voiceClean makes one line of plain text of what the helper printed.
func voiceClean(b []byte) string {
	s := strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError:
			return -1
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r): // controls, and the marks that reorder text
			return -1
		}
		return r
	}, string(b))
	return strings.Join(strings.Fields(s), " ")
}
