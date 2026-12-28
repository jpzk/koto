package main

// turn.go — the guest runs each chat turn itself.
//
// This is what sidecar/entrypoint.sh's FIFO loop used to do in shell, with
// stream_filter.js turning claude's stream-json into [[marker]] text that a
// FIFO forwarder pushed raw to the host. Now fc-agent spawns the worker
// directly, decodes its machine interface (claude: `--output-format
// stream-json`; venice: venice_stream.js's KOTO_EVENTS JSON lines) and sends
// typed TurnFrames (protocol/guest.proto) on vsock 9004 — one connection per
// turn: TurnOpen{slot}, the events, TurnEnd. The host renders the marker
// text (daemon/fcturn.go), so the guest never authors a marker and the
// on-disk transcript format is unchanged.
//
// Everything entrypoint.sh did per turn lives here: per-session claude
// conversation pinning (sessions/<name>.id, --resume; the one-shot
// --continue migration for pre-session workspaces), provider/model/effort
// from config.json, KOTO_SESSION/KOTO_SHELL_SESSION in the worker's env (so
// the agent's bash lands in its conversation's tmux shell, and so the
// daemon's interrupt can find the worker by env), the wall-clock watchdog
// (SIGKILL the worker's process group after turnTimeout, then still end the
// turn with an [[err]]), and the unconditional TurnEnd.

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"koto-protocol/pb"

	"golang.org/x/sys/unix"
)

// turnTimeout bounds one worker run. Generous: long claude reasoning and
// venice's uncapped tool loop (each bash call ≤30s) runs until this fires;
// the daemon's send() wait sits above it.
const turnTimeout = 1200 * time.Second

// initEnv is the environment handleInit received (proxy base URL, default
// models, NO_PROXY…), applied to every worker.
var (
	initEnvMu sync.Mutex
	initEnv   = map[string]string{}
)

// turnConn is the per-turn 9004 connection. Frames are queued and written
// by ONE goroutine (writer) so a producer never sits in a vsock write:
// the stdout parser runs inline on the worker's stdout pipe, so before
// this a stalled host reader (fcturn.go's log sink under host disk
// pressure) filled the vsock buffer, blocked send() under its lock, stopped
// the parser draining claude's 64 KiB stdout pipe, and claude blocked on
// write(1) — the LLM stream itself stalled behind a slow LOG FILE, and an
// upstream idle timeout turned a host hiccup into a dead turn. Now the
// producer blocks only once turnQueueFrames are pending, and never for
// longer than turnStallTimeout: past that the host is gone for this
// turn's purposes, so the worker is killed (onStall) rather than frozen,
// and every later frame is dropped — TurnEnd can't reach the host either;
// the daemon's turn wait times out and self-heals as it always did.
//
// A zero turnConn (no queue) writes synchronously — the tests' buffer
// path. runTurn always builds one with newTurnConn.
type turnConn struct {
	c io.Writer

	q       chan *pb.TurnFrame
	done    chan struct{}
	stalled atomic.Bool
	onStall atomic.Pointer[func()]

	// queued is the byte weight of the frames currently in q, so the queue is
	// bounded by size as well as by count (audit 2026-09-11 L10). Signalled
	// through room so a producer waiting on space wakes when the writer makes
	// some, rather than polling.
	qmu    sync.Mutex
	queued int
	room   chan struct{}

	// rd is the reverse direction of the turn connection (host -> guest
	// TurnReply frames, mode=confirm only); nil = no reader, which a confirm
	// turn treats as a dropped connection (every approval denied).
	rd io.Reader

	// tr is the turn's span recorder (span.go); nil when tracing is off.
	tr *guestTracer
}

// turnQueueFrames bounds the pending frames per turn. Frames are one
// stream-json event each (a token batch, a tool line, a stderr line), so
// this is a few seconds of the fastest output — enough to ride out the
// host's per-chunk log append jitter, small enough that a genuinely stuck
// host trips the stall timeout instead of eating the guest's memory.
const turnQueueFrames = 4096

// turnQueueBytes bounds the same queue by SIZE, because a frame count is not a
// memory bound (audit 2026-09-11 L10). One frame may approach the channel's
// 16 MiB maximum, so 4096 of them is ~64 GiB on paper — and the guest has
// between 1 and 8 GiB depending on the size preset, so it is OOM-killed long
// before the frame cap is reached. The host sink deliberately throttles to
// 1 MiB/s, so a producer filling this queue faster than the writer drains it is
// the ORDINARY case rather than a contrived one; a blocked vsock or a host disk
// under pressure is the clearer one.
//
// 64 MiB is far above what any real turn has pending (kilobyte frames, drained
// continuously) and far below what a guest can lose. Reaching it blocks the
// producer exactly as a full frame count does, so the existing stall timeout
// and worker-kill path handle it with no new failure mode.
const turnQueueBytes = 64 << 20

// turnStallTimeout is how long a producer waits on a full queue before the
// turn is declared stalled. Longer than any healthy host pause (the sink
// rate limiter's sleeps are milliseconds; a `/clear` rewrite is a rename),
// far shorter than the daemon's 25-minute turn wait.
const turnStallTimeout = 60 * time.Second

// turnStallTimeoutOverride shortens the stall wait under test; zero = default.
var turnStallTimeoutOverride time.Duration

func stallTimeout() time.Duration {
	if turnStallTimeoutOverride > 0 {
		return turnStallTimeoutOverride
	}
	return turnStallTimeout
}

func newTurnConn(c io.Writer) *turnConn {
	t := &turnConn{
		c:    c,
		q:    make(chan *pb.TurnFrame, turnQueueFrames),
		done: make(chan struct{}),
		room: make(chan struct{}, 1),
	}
	go t.writer()
	return t
}

// frameBytes is a frame's weight for the queue budget: the payload fields a
// guest can grow. The fixed scalars are noise beside a multi-megabyte body.
func frameBytes(f *pb.TurnFrame) int {
	switch k := f.Kind.(type) {
	case *pb.TurnFrame_Text:
		return len(k.Text)
	case *pb.TurnFrame_Tool:
		if k.Tool == nil {
			return 0
		}
		return len(k.Tool.Name) + len(k.Tool.Input)
	case *pb.TurnFrame_Err:
		return len(k.Err)
	case *pb.TurnFrame_Span:
		if k.Span == nil {
			return 0
		}
		n := len(k.Span.Name) + len(k.Span.StatusMsg) + 32
		for a, v := range k.Span.Attrs {
			n += len(a) + len(v)
		}
		return n
	}
	return 0
}

// reserve accounts n bytes against the queue budget, reporting whether they
// fit. charged is released by the writer as each frame goes out.
func (t *turnConn) reserve(n int) bool {
	t.qmu.Lock()
	defer t.qmu.Unlock()
	if t.queued > 0 && t.queued+n > turnQueueBytes {
		return false // never refuse the FIRST frame: it has to go somewhere
	}
	t.queued += n
	return true
}

func (t *turnConn) release(n int) {
	t.qmu.Lock()
	t.queued -= n
	if t.queued < 0 {
		t.queued = 0
	}
	t.qmu.Unlock()
	select {
	case t.room <- struct{}{}:
	default:
	}
}

func (t *turnConn) writer() {
	defer close(t.done)
	failed := false
	for f := range t.q {
		t.release(frameBytes(f)) // the budget is freed as the frame leaves the queue
		if failed {
			continue // drain so producers never block on a dead conn
		}
		if err := writeFrame(t.c, f); err != nil {
			failed = true
			logf("turn stream: write: %v (dropping the rest of the turn)", err)
		}
	}
}

func (t *turnConn) send(f *pb.TurnFrame) {
	if t.tr != nil {
		t.tr.observe(f)
	}
	if t.q == nil {
		_ = writeFrame(t.c, f)
		return
	}
	if t.stalled.Load() {
		return
	}
	n := frameBytes(f)
	timer := time.NewTimer(stallTimeout())
	defer timer.Stop()
	// Wait for BOTH bounds: a slot in the channel and room in the byte budget.
	// Whichever is short blocks the producer the same way, so the stall timeout
	// and the worker kill behind it need no new case (audit 2026-09-11 L10).
	for {
		if t.reserve(n) {
			select {
			case t.q <- f:
				return
			case <-timer.C:
				t.release(n)
				t.stall()
				return
			}
		}
		select {
		case <-t.room:
		case <-timer.C:
			t.stall()
			return
		}
	}
}

// stall flips the turn into dropped mode exactly once and fires onStall
// (runWorker installs the worker kill there).
func (t *turnConn) stall() {
	if !t.stalled.CompareAndSwap(false, true) {
		return
	}
	logf("turn stream: host did not drain %d frames in %s — stalled, killing the worker", turnQueueFrames, stallTimeout())
	if fn := t.onStall.Load(); fn != nil {
		(*fn)()
	}
}

// close ends the queue and waits for the writer to drain it — every frame
// sent before close is on the wire (or the conn is dead) when it returns.
// A stalled turn's writer is stuck in a vsock write that only the conn's
// close can unblock, so there it closes first and bounds the wait.
func (t *turnConn) close() {
	if t.q == nil {
		return
	}
	close(t.q)
	if t.stalled.Load() {
		if c, ok := t.c.(io.Closer); ok {
			c.Close()
		}
	}
	select {
	case <-t.done:
	case <-time.After(5 * time.Second):
	}
}

func (t *turnConn) text(b []byte) {
	if len(b) > 0 {
		t.send(&pb.TurnFrame{Kind: &pb.TurnFrame_Text{Text: b}})
	}
}
func (t *turnConn) errf(format string, a ...any) {
	t.send(&pb.TurnFrame{Kind: &pb.TurnFrame_Err{Err: fmt.Sprintf(format, a...)}})
}
func (t *turnConn) toolOut(body string) {
	t.send(&pb.TurnFrame{Kind: &pb.TurnFrame_ToolOutBegin{ToolOutBegin: true}})
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	t.text([]byte(body))
	t.send(&pb.TurnFrame{Kind: &pb.TurnFrame_ToolOutEnd{ToolOutEnd: int64(len(body))}})
}

type groupConfig struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
}

func readGroupConfig() groupConfig {
	var cfg groupConfig
	if b, err := os.ReadFile(filepath.Join(csDir, "config.json")); err == nil {
		_ = json.Unmarshal(b, &cfg)
	}
	if cfg.Provider == "" {
		cfg.Provider = "claudesdk"
	}
	return cfg
}

// runTurn executes one delivered turn to completion. Called on its own
// goroutine per delivery: concurrency is the daemon's to bound (it allocates
// the slot), and a turn blocking the agent would freeze the whole group.
func runTurn(req *pb.MsgReq, tr *guestTracer) {
	sess := sessionFileName(req.Session)
	slot := int(req.Slot)
	if slot < 0 || slot >= guestSlots {
		slot = 0
	}
	conn := dialRetry(portLogSlot)
	tw := newTurnConn(conn)
	tw.rd = conn
	defer conn.Close()
	defer tw.close()
	tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_Open{Open: &pb.TurnOpen{Slot: int32(slot)}}})
	// Strict-ordering completion marker: the daemon's turn wait keys off
	// this frame arriving on THIS slot's stream.
	defer tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_TurnEnd{TurnEnd: true}})
	// guest.turn goes out BEFORE TurnEnd (defers run last-in first-out): the
	// daemon drops span frames that arrive after the turn closed.
	tr.attach(tw)
	defer tr.turnEnd()

	// Each session pins its own claude conversation via an id file. A
	// workspace from before sessions existed has no sessions/ dir at all:
	// resume its ongoing thread via --continue exactly once (the id gets
	// captured and pins it from then on). The dir's existence is the shim's
	// off-switch, which is why a per-session clear removes id files but
	// never the dir (daemon clearSession).
	sessDir := filepath.Join(csDir, "sessions")
	_, derr := os.Stat(sessDir)
	migrateContinue := os.IsNotExist(derr) && sess == "default"
	if err := prepareSessDir(sessDir); err != nil {
		// Never read or write id files through a path we could not pin
		// down as a real directory: every id-file helper runs as root.
		tw.errf("sessions dir: %v", err)
		return
	}
	idf := filepath.Join(sessDir, sess+".id")

	shellSess := "koto-shell"
	if sess != "default" {
		shellSess = "koto-shell-" + sess
	}
	initEnvMu.Lock()
	env := entrypointEnviron(initEnv)
	initEnvMu.Unlock()
	env = append(env, "KOTO_SESSION="+sess, "KOTO_SHELL_SESSION="+shellSess)
	// Per-session ctl endpoint (ctl_endpoint.go): the tools write here, so the
	// daemon learns the session from the FIFO rather than from the line.
	if p := ensureCtlEndpoint(sess); p != "" {
		env = append(env, "KOTO_CTL="+p)
	}

	cfg := readGroupConfig()
	tr.workerStart(cfg.Provider, cfg.Model)
	env = withTraceHeaders(env, tr.workerTraceparent())
	defer func() { tr.workerEnd(tw.stalled.Load(), "") }()
	// The permission mode gates every worker launch, compaction included: a
	// harness that cannot honour it refuses the turn (never a silent yolo).
	mode, merr := normTurnMode(req.GetMode())
	if merr == nil {
		merr = harnessModeErr(cfg.Provider, mode)
	}
	if merr != nil {
		tw.errf("%v", merr)
		return
	}
	tr.workerAttr("permission.mode", mode)
	if cw, ok := parseCompactMsg(req.Msg); ok {
		runCompact(tw, req, cfg, sess, cw, env)
		return
	}
	switch cfg.Provider {
	case "venice":
		runVenice(tw, req, cfg, sess, env)
	case "openai":
		runCodex(tw, req, cfg, sess, env)
	case "minimax":
		runPi(tw, req, cfg, sess, env)
	default:
		runClaude(tw, req, cfg, idf, migrateContinue, env)
	}
}

// workerCmd builds a worker process: uid 1000, cwd + HOME = /workspace, the
// turn env, stdout and stderr on pipes we own (never cmd.StdoutPipe — the
// reaper waits the child, so nothing would close the parent's write ends).
func workerCmd(name string, args []string, env []string, stdin []byte) (*worker, error) {
	return startWorker(name, args, env, bytes.NewReader(stdin))
}

// workerCmdPipe is workerCmd with a LIVE stdin: the caller writes requests as
// the worker's replies arrive (the JSON-RPC compaction drivers, compact.go)
// and closes it to let the worker exit. Both pi --mode rpc and codex
// app-server shut down on stdin EOF, so a fixed buffer would end them before
// the compaction they were asked for completes.
func workerCmdPipe(name string, args []string, env []string) (*worker, *os.File, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	w, err := startWorker(name, args, env, inR)
	inR.Close() // the child holds its own copy
	if err != nil {
		inW.Close()
		return nil, nil, err
	}
	return w, inW, nil
}

func startWorker(name string, args []string, env []string, stdin io.Reader) (*worker, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = workerDir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: workerUID, Gid: workerGID},
	}
	cmd.Stdin = stdin
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	// Registered under its session for interrupt/steer (workerreg.go): this is
	// the one place every harness starts a turn worker.
	pid, ch, err := startTrackedSession(cmd, envSession(env))
	outW.Close()
	errW.Close()
	if err != nil {
		outR.Close()
		errR.Close()
		return nil, err
	}
	return &worker{pid: pid, done: ch, out: outR, err: errR}, nil
}

type worker struct {
	pid      int
	done     chan unix.WaitStatus
	out, err *os.File
	// errLine, when set, takes each stderr line instead of a text frame
	// (codex app-server: its stderr is a tracing log, codex_live.go).
	errLine func([]byte)
	// softStop, when set, is how the turn clock stops the worker: it asks
	// first (codex turn/interrupt), and the process group is SIGKILLed only
	// if the worker outlives codexLiveStopGrace. nil = SIGKILL at once.
	softStop func()
}

// runWorker drives a started worker: pumps stderr into text frames, hands
// stdout to parse line by line, enforces turnTimeout on the process group,
// and reports a kill as an [[err]].
// workerDrainGrace is how long the pumps get to finish AFTER the worker has
// exited. They are draining bytes already written, which takes microseconds; the
// window exists only so a descendant still holding the pipe cannot hold the turn
// (audit M161).
var workerDrainGrace = 2 * time.Second

func runWorker(tw *turnConn, w *worker, parse func(line []byte)) {
	runWorkerClock(tw, w, parse, newWorkerClock(turnTimeout, 0))
}

// runWorkerClock is runWorker with a caller-owned turn clock (confirm turns
// pause it while an approval is pending; approval.go).
func runWorkerClock(tw *turnConn, w *worker, parse func(line []byte), clk *workerClock) {
	pid, ch, outR, errR := w.pid, w.done, w.out, w.err
	timedOut := false
	var tmu sync.Mutex
	// A stalled turn stream kills the worker (its output has nowhere to go
	// and blocking it would wedge the LLM stream); the pumps below then see
	// EOF and the turn ends normally, minus the frames the host never took.
	kill := func() { killGroup(pid, syscall.SIGKILL) }
	tw.onStall.Store(&kill)
	defer tw.onStall.Store(nil)
	// A pending ctl ask pauses this clock too (ctl.go pauseLiveClocks).
	defer registerLiveClock(clk)()
	// softKill: the SIGKILL a soft stop arms; stopped once the worker is
	// reaped, so it can never hit a reused pid.
	var softKill *time.Timer
	clk.start(func() {
		tmu.Lock()
		timedOut = true
		if w.softStop != nil {
			softKill = time.AfterFunc(codexLiveStopGrace, func() { killGroup(pid, syscall.SIGKILL) })
			tmu.Unlock()
			w.softStop()
			return
		}
		tmu.Unlock()
		killGroup(pid, syscall.SIGKILL)
	})
	// Both pumps run on their own goroutine, and the turn's completion is the
	// WORKER's exit, not EOF on its pipes (audit M161).
	//
	// EOF was the wrong signal. The worker's stdout and stderr are
	// parent-owned pipes and every descendant inherits the write ends;
	// startTracked puts the worker in its own process group and the timeout
	// and stall paths kill that group, but a descendant that calls setsid
	// leaves it — while still holding the pipes. The scanner then never
	// reached EOF, so runWorker sat in wg.Wait() and never emitted its
	// deferred TurnEnd: the host waited out the full turnWaitTimeout (25
	// minutes), declared the group STALLED, and self-healed it. One slot
	// quarantined per occurrence, three inside the breaker window and the
	// group needs a manual restart — all from a tool call that backgrounded
	// something, which agents do routinely.
	pump := func(r *os.File, maxLine int, fn func([]byte)) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			sc := bufio.NewScanner(r)
			sc.Buffer(make([]byte, 64*1024), maxLine)
			for sc.Scan() {
				fn(sc.Bytes())
			}
		}()
		return done
	}
	outDone := pump(outR, 16<<20, parse)
	errFn := func(b []byte) { tw.text(append(b, '\n')) }
	if w.errLine != nil {
		errFn = w.errLine
	}
	errDone := pump(errR, 1<<20, errFn)

	ws := <-ch // the worker itself has exited; whatever still holds the pipes is not it
	tw.tr.workerAttr("exit_code", strconv.Itoa(ws.ExitStatus()))
	clk.stop()
	tmu.Lock()
	if softKill != nil {
		softKill.Stop()
	}
	tmu.Unlock()

	// Drain what is already in flight, then take the pipes away. Closing the
	// READ end is what unblocks a scanner parked on a descendant that will
	// never write again — os.Pipe files are registered with the runtime
	// poller, so a concurrent Close makes the pending Read return.
	for _, d := range []struct {
		done <-chan struct{}
		r    *os.File
		what string
	}{{outDone, outR, "stdout"}, {errDone, errR, "stderr"}} {
		select {
		case <-d.done:
		case <-time.After(workerDrainGrace):
			logf("turn: %s still held after the worker exited (a detached descendant) — closing it", d.what)
			d.r.Close()
			<-d.done
		}
		d.r.Close()
	}
	tmu.Lock()
	defer tmu.Unlock()
	if timedOut {
		tw.tr.workerAttr("timed_out", "true")
		if clk.firedBy() == "hard cap" {
			tw.errf("turn exceeded its %ds hard cap (approval waits included) — killed", int(clk.hardCap/time.Second))
		} else {
			tw.errf("turn exceeded %ds budget — killed", int(turnTimeout/time.Second))
		}
	}
}

// ---- claude -----------------------------------------------------------------

// prepareSessDir establishes /workspace/.cs/sessions as a real,
// worker-owned directory without ever following a link planted there.
//
// .cs is worker-owned, so uid 1000 can replace sessions/ with a symlink
// between turns. The old MkdirAll+Chown pair resolved that link as PID 1 and
// handed its target (/run, say) to the worker — audit 1.7.1
// guest/sessdir-chown-follows-symlink. ensureDirNoFollow (nofollow.go) pins
// the parent with openat2 and fchowns the new directory's descriptor: no
// component is dereferenced through a link (VG-1). A non-directory in
// the way is removed (the link itself, never its target) and the dir made
// once more, the same repair setupCS applies to .cs.
func prepareSessDir(dir string) error {
	// replace=true: a non-directory in the way is unlinked through the pinned
	// parent descriptor, so a swapped .cs can never aim the unlink elsewhere.
	return ensureDirNoFollow(dir, 0o700, workerUID, workerGID, true)
}

// startClaudeWorker starts the claude worker: startWorker (a test seam).
var startClaudeWorker = startWorker

func runClaude(tw *turnConn, req *pb.MsgReq, cfg groupConfig, idf string, migrateContinue bool, env []string) {
	mode, err := normTurnMode(req.GetMode())
	if err != nil {
		tw.errf("%v", err)
		return
	}
	// A compaction runs no tools; under confirm it launches read-only (plan)
	// rather than with an approval channel nobody would be asked on.
	launch := mode
	if mode == modeConfirm && isClaudeCompactPrompt(req.Msg) {
		launch = modePlan
	}
	args, err := claudeBaseArgs(launch)
	if err != nil {
		tw.errf("%v", err)
		return
	}
	// Session selection: a captured id resumes that exact conversation; no
	// id + migration shim continues the pre-sessions thread once; otherwise
	// this is the session's first turn and starts fresh.
	resumeID := ""
	if id, err := os.ReadFile(idf); err == nil && len(bytes.TrimSpace(id)) > 0 {
		resumeID = string(bytes.TrimSpace(id))
		args = append(args, "--resume", resumeID)
		tw.tr.workerAttr("session.resumed", "true")
	} else if migrateContinue {
		args = append(args, "--continue")
	}
	if len(req.SystemPrompt) > 0 {
		args = append(args, "--append-system-prompt", string(req.SystemPrompt))
	}
	model := cfg.Model
	if model == "" {
		model = envValue(env, "KOTO_DEFAULT_CLAUDE_MODEL")
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if cfg.Effort != "" {
		args = append(args, "--effort", cfg.Effort)
	}
	// MCP connections granted by the host registry (names only; the gateway
	// behind 127.0.0.1:18889 enforces the per-group tool set on every call).
	args = append(args, claudeMcpArgs(req.GetMcpServers())...)
	// A resumed /compact must outlive claude's async transcript write
	// (claude_compact.go); everything else is the one-shot prompt path.
	if resumeID != "" && validSessionID(resumeID) && isClaudeCompactPrompt(req.Msg) {
		runClaudeCompact(tw, req, args, env, idf, resumeID)
		return
	}
	if launch == modeConfirm {
		runClaudeConfirm(tw, req, args, env, idf)
		return
	}
	if req.GetLiveInput() {
		// Goal work turn: the same live stream-json stdin as confirm (no
		// approval channel), so live steer notes reach the running turn.
		runClaudeConfirm(tw, req, withLiveInput(args), env, idf)
		return
	}
	w, err := startClaudeWorker("claude", args, env, bytes.NewReader(req.Msg))
	if err != nil {
		tw.errf("claude: start: %v", err)
		return
	}
	p := newClaudeParser(tw, idf)
	runWorker(tw, w, p.line)
}

// The stream parser's retained state is bounded three ways (audit M150). The
// provider can emit any number of valid stream events, for any number of
// content-block indices, with no stop event ever arriving — and the scanner's
// 16 MiB limit bounds one JSON RECORD, not the accumulation across records.
// Nothing downstream constrains it either: the turn queue is bounded but a tool
// input is not framed until its stop event, and the host's frame-size and
// transcript checks happen after the guest has already allocated the value.
const (
	// claudeToolInputMax bounds ONE tool call's accumulated input JSON.
	// Deliberately far above what survives the trip: the daemon truncates a
	// [[tool]] marker's body to fcMarkerMaxBody (64 KiB) for display, which is
	// the only thing this value is ever used for, so a megabyte is already
	// sixteen times more than can be seen. Past it the block is marked
	// truncated and further deltas cost nothing.
	claudeToolInputMax = 1 << 20
	// claudeToolInputBudget bounds every OPEN tool block of one turn together,
	// since the per-block cap alone still multiplies by the block count.
	claudeToolInputBudget = 8 << 20
	// claudeMaxOpenBlocks bounds how many content blocks may be open at once.
	// A real stream has a handful; this is the map's ceiling, so an index
	// sequence with no stop events cannot grow it without limit.
	claudeMaxOpenBlocks = 64
)

type toolState struct {
	name      string
	input     strings.Builder
	truncated bool
}

// thinkState counts words WITHOUT retaining the text (audit M150). The thinking
// body is streamed straight through to the host as it arrives (p.tw.text); the
// only thing the block itself needs at stop time is the word COUNT, so the old
// strings.Builder was accumulating a whole reasoning trace to call
// strings.Fields on it once. Counting incrementally is exact — Fields splits on
// runs of unicode space, which is the same as counting space→non-space
// transitions with the boundary state carried between chunks — and retains
// nothing at all, which is a better answer than a cap.
type thinkState struct {
	words  int
	inWord bool
}

func (t *thinkState) count(s string) {
	for _, r := range s {
		if unicode.IsSpace(r) {
			t.inWord = false
			continue
		}
		if !t.inWord {
			t.words++
			t.inWord = true
		}
	}
}

// validSessionID accepts the provider's opaque conversation id: a UUID in
// practice, so hex and dashes. Deliberately narrow — this value becomes a path
// component on the host's clear path, and nothing legitimate needs more.
func validSessionID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func newClaudeParser(tw *turnConn, idf string) *claudeParser {
	return &claudeParser{tw: tw, idf: idf, tools: map[int]*toolState{}, thinking: map[int]*thinkState{}}
}

// claudeParser mirrors what stream_filter.js did, onto frames.
type claudeParser struct {
	tw       *turnConn
	idf      string
	wroteID  bool
	tools    map[int]*toolState
	thinking map[int]*thinkState

	// held is the total tool-input bytes currently retained across open
	// blocks, and warnedBlocks keeps the open-block notice to one per turn
	// (audit M150).
	held int
	// compact, when set, owns the compaction verdict: a stdout boundary is
	// only reported once it is verified in the transcript (claude_compact.go).
	compact      *claudeCompactor
	warnedBlocks bool
}

// charge appends as much of a tool-input delta as both bounds allow — the
// block's own cap and the turn-wide budget — and marks the block truncated once
// either bites. Silently dropping the overflow is right: the value exists only
// to be displayed, and the daemon cuts it to 64 KiB before it is.
func (p *claudeParser) charge(t *toolState, s string) {
	if s == "" || t.truncated {
		return
	}
	room := claudeToolInputMax - t.input.Len()
	if left := claudeToolInputBudget - p.held; left < room {
		room = left
	}
	if room <= 0 {
		t.truncated = true
		return
	}
	if len(s) > room {
		s, t.truncated = s[:room], true
	}
	t.input.WriteString(s)
	p.held += len(s)
}

func (p *claudeParser) line(b []byte) {
	var ev struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
		// compact_boundary (system/compact_boundary): claude's own
		// compaction finished — /compact or auto-compact.
		CompactMetadata *struct {
			Trigger   string `json:"trigger"`
			PreTokens int64  `json:"pre_tokens"`
		} `json:"compact_metadata"`
		Message *struct {
			Content []struct {
				Type    string          `json:"type"`
				Content json.RawMessage `json:"content"`
			} `json:"content"`
		} `json:"message"`
		Event *struct {
			Type  string `json:"type"`
			Index int    `json:"index"`
			// message_start: the call's usage (input side final, output so far).
			Message *struct {
				Usage *claudeUsage `json:"usage"`
			} `json:"message"`
			ContentBlock *struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		} `json:"event"`
	}
	if json.Unmarshal(b, &ev) != nil {
		return
	}
	// Session pinning: every record carries the run's session_id; capture
	// the first so the next turn can --resume the same conversation.
	//
	// Validated, because this value is not ours: it comes off the provider's
	// stream and lands in a file the worker can also rewrite, and the daemon's
	// clear path substitutes it into a path
	// (/workspace/.claude/projects/*/<id>.jsonl). An id of "../other/x" walks
	// out of the session's own project directory (audit M33). Claude's ids are
	// UUIDs; anything outside that charset is not one.
	if p.idf != "" && !p.wroteID && validSessionID(ev.SessionID) {
		writeWorkerFile(p.idf, []byte(ev.SessionID))
		p.wroteID = true
	}
	// Claude Code's headless /compact (and auto-compact) answer with a
	// system/compact_boundary record and no assistant text
	// (agent-sdk_slash-commands.md:174-208). Without this the turn rendered
	// empty; it also writes the per-session compact status the daemon reads
	// to tell "compacted" from "/compact was taken as a prompt".
	if ev.Type == "system" && ev.Subtype == "compact_boundary" {
		trig, pre := "manual", int64(0)
		if m := ev.CompactMetadata; m != nil {
			if m.Trigger != "" {
				trig = m.Trigger
			}
			pre = m.PreTokens
		}
		detail := fmt.Sprintf("claude compacted the conversation (%s, %s tokens before)", compactSafe(trig), compactTokens(pre))
		if p.compact != nil {
			p.compact.sawBoundary(detail)
			return
		}
		p.tw.text([]byte("[koto] " + detail + "\n"))
		if p.idf != "" {
			writeCompactStatus(strings.TrimSuffix(p.idf, ".id")+compactStatusExt, true, detail)
		}
		return
	}
	// Tool results are injected by the harness as a top-level `user` record
	// of tool_result blocks — not inside the assistant's stream_event
	// partials.
	if ev.Type == "user" && ev.Message != nil {
		for _, blk := range ev.Message.Content {
			if blk.Type == "tool_result" {
				p.tw.toolOut(toolResultText(blk.Content))
			}
		}
		return
	}
	if ev.Type != "stream_event" || ev.Event == nil {
		return
	}
	e := ev.Event
	switch e.Type {
	case "content_block_start":
		if e.ContentBlock == nil {
			return
		}
		// One ceiling over both maps: a stream that opens blocks and never
		// stops them must not be able to grow them without limit (M150).
		// Re-opening an index already held is not a new block.
		if len(p.tools)+len(p.thinking) >= claudeMaxOpenBlocks &&
			p.tools[e.Index] == nil && p.thinking[e.Index] == nil {
			if !p.warnedBlocks {
				p.warnedBlocks = true
				logf("stream: %d content blocks open with no stop events — ignoring further blocks this turn", claudeMaxOpenBlocks)
			}
			return
		}
		switch e.ContentBlock.Type {
		case "tool_use":
			name := e.ContentBlock.Name
			if name == "" {
				name = "tool"
			}
			p.tools[e.Index] = &toolState{name: name}
		case "thinking":
			p.thinking[e.Index] = &thinkState{}
			p.tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_ThinkBegin{ThinkBegin: true}})
		}
	case "content_block_delta":
		if e.Delta == nil {
			return
		}
		switch e.Delta.Type {
		case "text_delta":
			p.tw.text([]byte(e.Delta.Text))
		case "thinking_delta":
			if t := p.thinking[e.Index]; t != nil && e.Delta.Thinking != "" {
				p.tw.text([]byte(e.Delta.Thinking))
				t.count(e.Delta.Thinking) // counts, retains nothing (M150)
			}
		case "input_json_delta":
			if t := p.tools[e.Index]; t != nil {
				p.charge(t, e.Delta.PartialJSON)
			}
		}
	case "content_block_stop":
		if t := p.tools[e.Index]; t != nil {
			delete(p.tools, e.Index)
			p.held -= t.input.Len() // the block's bytes go back to the budget
			in := t.input.String()
			if t.truncated {
				in += "…[truncated]"
			}
			if in == "" {
				in = "{}"
			}
			p.tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_Tool{Tool: &pb.ToolUse{Name: t.name, Input: in}}})
		} else if t := p.thinking[e.Index]; t != nil {
			delete(p.thinking, e.Index)
			p.tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_ThinkEnd{ThinkEnd: int32(t.words)}})
		}
	case "message_start":
		if e.Message != nil && e.Message.Usage != nil {
			p.tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_Usage{Usage: e.Message.Usage.frame()}})
		}
	case "message_stop":
		p.tw.text([]byte("\n"))
	}
}

// claudeUsage is the Anthropic usage object of one Messages API call. Its
// message_start copy already has the final input side (fresh input, cache
// read, cache write), which is what the call's context fill is; output_tokens
// there is only the first few. The frame is how the daemon learns usage PER
// SESSION: the proxy sees every call too, but not which session made it.
type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func (u *claudeUsage) frame() *pb.TurnUsage {
	return &pb.TurnUsage{
		InputTokens:              u.InputTokens,
		OutputTokens:             u.OutputTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
	}
}

// toolResultText flattens a tool_result content (string, or array of parts
// of which only text parts count).
func toolResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

// ---- venice -------------------------------------------------------------------

// runVenice runs venice_stream.js (the whole Venice agent loop: history
// replay, tool execution, budget) in KOTO_EVENTS mode, where it emits one
// JSON event per line on stdout instead of marker text.
func runVenice(tw *turnConn, req *pb.MsgReq, cfg groupConfig, sess string, env []string) {
	model := cfg.Model
	if model == "" {
		model = envValue(env, "KOTO_DEFAULT_VENICE_MODEL")
	}
	if model == "" {
		model = "kimi-k2.5"
	}
	vh := filepath.Join(csDir, "venice-history.json")
	if sess != "default" {
		vh = filepath.Join(csDir, "venice-history-"+sess+".json")
	}
	env = append(env,
		"MSG_B64="+base64.StdEncoding.EncodeToString(req.Msg),
		"SP_B64="+base64.StdEncoding.EncodeToString(req.SystemPrompt),
		"VENICE_MODEL="+model,
		"KOTO_VH_FILE="+vh,
		"KOTO_EVENTS=1",
	)
	w, err := workerCmd("node", []string{"/sidecar/venice_stream.js"}, env, nil)
	if err != nil {
		tw.errf("venice: start: %v", err)
		return
	}
	runWorker(tw, w, veniceEvent(tw))
}

// veniceEvent decodes one KOTO_EVENTS line into frames.
func veniceEvent(tw *turnConn) func(line []byte) {
	return func(line []byte) {
		var ev struct {
			Ev    string `json:"ev"`
			Text  string `json:"text"`
			Name  string `json:"name"`
			Input string `json:"input"`
		}
		if json.Unmarshal(line, &ev) != nil {
			return
		}
		switch ev.Ev {
		case "text":
			tw.text([]byte(ev.Text))
		case "tool":
			tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_Tool{Tool: &pb.ToolUse{Name: ev.Name, Input: ev.Input}}})
		case "tool_out":
			tw.toolOut(ev.Text)
		case "err":
			tw.errf("%s", ev.Text)
		}
	}
}

func envValue(env []string, key string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return kv[len(key)+1:]
		}
	}
	return ""
}

// reconcileOrphanJobs: a job killed by a VM restart leaves status=running.
// At init nothing from a prior boot is alive, so any surviving `running`
// marker is stale (entrypoint.sh did this once before its read loop).
func reconcileOrphanJobs(jobs string) {
	dirs, _ := filepath.Glob(filepath.Join(jobs, "*"))
	for _, d := range dirs {
		st := filepath.Join(d, "status")
		if !jobStatusIsRunning(st) {
			continue
		}
		// No symlink in ANY component (jobs/ and <id>/ are worker-owned too),
		// and only a regular file (VG-1).
		// Mode 0: openat2 refuses one without O_CREAT.
		f, err := openFileNoFollow(st, os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			logf("job %q: still marked running: %v", filepath.Base(d), err)
			continue
		}
		_, _ = f.WriteString("orphaned\n")
		if os.Geteuid() == 0 {
			_ = f.Chown(workerUID, workerGID)
		}
		f.Close()
	}
}

// jobStatusIsRunning reads one job's status marker, defensively.
//
// The job tree belongs to the WORKER (uid 1000) and this runs as PID 1 inside
// handleInit, holding initMu — so a poisoned entry does not merely mislead the
// reconciliation, it wedges the guest's initialization, and it survives in the
// workspace to do it again on every later boot (audit M109). os.ReadFile on a
// worker-controlled path gives three ways to do that: a FIFO with no writer
// blocks forever, a symlink to /dev/zero buffers until the agent is killed,
// and a huge regular file does the same more slowly.
//
// O_NOFOLLOW|O_NONBLOCK opens without following a link and without blocking on
// a FIFO; fstat then requires a regular file; and the read is bounded. A
// status marker is one short word, so the bound can be tiny.
func jobStatusIsRunning(path string) bool {
	f, err := openFileNoFollow(path, os.O_RDONLY, 0) // regular file, no link in any component
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [64]byte
	n, _ := io.ReadFull(io.LimitReader(f, int64(len(buf))), buf[:])
	return strings.TrimSpace(string(buf[:n])) == "running"
}

// withLiveInput makes a claude launch read stream-json user records from a
// live stdin (idempotent: the confirm launch already does).
func withLiveInput(args []string) []string {
	if slices.Contains(args, "--input-format") {
		return args
	}
	return append(append([]string(nil), args...), "--input-format", "stream-json")
}

// runClaudeConfirm drives a mode=confirm turn: the message goes in as one
// stream-json user record on a live stdin, every can_use_tool control request
// is put to the host (approval.go), and stdin closes once the result is out.
func runClaudeConfirm(tw *turnConn, req *pb.MsgReq, args []string, env []string, idf string) {
	inR, inW, err := os.Pipe()
	if err != nil {
		tw.errf("claude: stdin pipe: %v", err)
		return
	}
	w, err := startClaudeWorker("claude", args, env, inR)
	inR.Close()
	if err != nil {
		inW.Close()
		tw.errf("claude: start: %v", err)
		return
	}
	timeout, hardCap := approvalTimeouts(req)
	clk := newWorkerClock(turnTimeout, hardCap)
	g := newApprovalGate(tw, inW, clk, timeout)
	defer g.close()
	if err := g.sendUser(req.Msg); err != nil {
		logf("confirm: write the message to claude: %v", err)
	}
	if tw.rd != nil {
		go g.readReplies(tw.rd)
		if req.GetLiveInput() {
			// Only now does a TurnReply.note have a reader (approval.go note).
			tw.send(&pb.TurnFrame{Kind: &pb.TurnFrame_LiveReady{LiveReady: true}})
		}
	} else {
		g.drop(errors.New("no reply channel"))
	}
	tw.tr.workerAttr("approval.timeout_ms", strconv.FormatInt(timeout.Milliseconds(), 10))
	p := newClaudeParser(tw, idf)
	runWorkerClock(tw, w, func(b []byte) {
		if g.line(b) {
			return
		}
		p.line(b)
		if isResultLine(b) {
			g.endInput()
		}
	}, clk)
}
