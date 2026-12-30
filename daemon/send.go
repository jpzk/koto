package main

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// bgTaskRE matches claude code's "task backgrounded" notice in tool_result
// output. Captures the task id and the absolute path of the output file.
// The notice format is stable across claude-code releases (verified
// against the strings observed in groups/<g>/.cs/log).
var bgTaskRE = regexp.MustCompile(`Command running in background with ID:?\s*([A-Za-z0-9_-]+)\.\s+Output is being written to:?\s*(\S+?\.output)\b`)

// bgActive tracks which (group, task-id) pairs already have a tailer
// running so we don't double-start on log replay or repeated emissions.
var (
	bgActive     = map[string]bool{}
	bgActiveLock sync.Mutex
)

// tailBackgroundTask runs `tail -F -n 0 <path>` inside the group's guest and
// streams each line into the group's chat log framed as `[[bg]] <id> <line>`.
// The daemon's live tailer + history parser turn that into a `bg` event;
// the TUI renders with a distinct glyph so the operator can tell the
// content came from a backgrounded shell, not from the model.
//
// Lifecycle: capped at 10 min total. If the VM dies the exec stream returns
// and the goroutine exits. We deliberately don't try to detect "task
// finished" — claude code surfaces that via a regular tool_result in a later
// turn, and stale tailers are bounded by the time cap.
// Background-task tailers are bounded per group and fleet-wide.
//
// The trigger is a REGEX MATCH in a tool_result — the daemon takes claude
// code's "Command running in background with ID: X / Output is being written
// to: Y" notice at face value, because there is nothing else to take. So the
// admission has to be on the resource, not on the provenance: a guest emitting
// many matching lines with distinct ids got a separate exec stream, a guest
// shell running `tail -F`, host reader state and a ten-minute timer for each
// (audit M121). bgActive deduped by (group, id), which is exactly what distinct
// ids evade.
//
// Small on purpose, unlike the other caps in this audit: a turn backgrounds a
// handful of commands at most, and the ten-minute lifetime means the ceiling is
// per ten minutes rather than per turn. Refusing the excess costs the operator
// a live view of one background job's output, which is a feature degrading,
// not a turn failing.
const (
	bgTailMaxPerGroup = 8
	bgTailMaxGlobal   = 64
)

var bgTailTotal int // guarded by bgActiveLock

func bgTailAdmit(g, key string) bool {
	bgActiveLock.Lock()
	defer bgActiveLock.Unlock()
	if bgActive[key] {
		return false // already tailing this exact task
	}
	if bgTailTotal >= bgTailMaxGlobal {
		return false
	}
	n := 0
	for k := range bgActive {
		if strings.HasPrefix(k, g+"\x00") {
			n++
		}
	}
	if n >= bgTailMaxPerGroup {
		emitLogfG("send", g, "warn", "[%s] %d background tailers already running; not following another", g, n)
		return false
	}
	bgActive[key] = true
	bgTailTotal++
	return true
}

func bgTailRelease(key string) {
	bgActiveLock.Lock()
	delete(bgActive, key)
	if bgTailTotal > 0 {
		bgTailTotal--
	}
	bgActiveLock.Unlock()
}

// streamLineAppend appends whole marker lines to a slot stream that a guest
// turn may be writing at the same moment. Under the same per-path lock every
// other writer of the stream takes (audit 2026-09-11 L37): without it the
// ceiling check inside logSinkAppend and the write that follows are not atomic
// against the turn sink, and a line landing between another writer's open and
// write could split a marker.
//
// If the stream ends mid-line — the guest's text is in the middle of a line —
// the lines go on a fresh one. Appended bare they were glued onto the guest's
// partial line and lost to the parser, and the turn writer's idea of where the
// line stood went stale (fuzz 2026-10-09 F1; the turn writer now reads the
// file too, see turnWriter).
func streamLineAppend(p string, b []byte) error {
	mu := logWriteLock(p)
	mu.Lock()
	defer mu.Unlock()
	if mid, known := logEndsMidline(p); mid || !known {
		b = append([]byte{'\n'}, b...)
	}
	return logSinkAppend(p, b)
}

// writeTurnHeader opens a turn in its slot stream: the [[session]] marker that
// attributes everything up to the next marker to this turn's session, then the
// prompt's [ts:] and echo. The previous turn on this slot may have died
// mid-line (VM crash, stream cut before TurnEnd); appended bare, the header was
// glued onto that partial line, the parser never saw the [[session]] marker,
// and the whole new turn — its turn_end included — was attributed to the
// previous session (fuzz 2026-10-09 F7).
func writeTurnHeader(p, session, msg string) {
	h := fmt.Sprintf("%s\n[ts:%d]\n>>> %s\n", sessionMarker(session), time.Now().UnixMilli(), fencePromptEcho(msg))
	mu := logWriteLock(p)
	mu.Lock()
	defer mu.Unlock()
	if mid, known := logEndsMidline(p); mid || !known {
		h = "\n" + h
	}
	if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.WriteString(h)
		f.Close()
	}
}

func tailBackgroundTask(g, streamPath, session, id, path string) {
	key := g + "\x00" + id
	if !bgTailAdmit(g, key) {
		return
	}
	defer bgTailRelease(key)

	if !fcRunning(g) {
		return
	}
	// exec_stream is a cancellable exec into the guest: closing the connection
	// makes the guest agent kill the tail child.
	q := "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	rc, err := fcExecStream(g, "exec tail -F -n 0 "+q)
	if err != nil {
		return
	}
	timer := time.AfterFunc(10*time.Minute, func() { _ = rc.Close() })
	defer func() { timer.Stop(); _ = rc.Close() }()
	emitLogfG("send", g, "info", "bg-tail start group=%s id=%s path=%s", g, id, path)
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		// Strip the path's prefix from anything that quotes it back, just
		// to keep the chat readable.
		// Into the stream whose turn spawned the task, so a background job's
		// output stays in that conversation rather than surfacing in another.
		// Through the same limiter + ceiling the turn sink has: this is the
		// guest's second write channel into the host filesystem, and it used
		// to be a bare O_APPEND (audit M6) — a synthetic "Output is being
		// written to" notice naming a fast-growing file grew the slot log
		// bounded only by the 10-minute timer, re-armable at will.
		// id:session, not a bare id: this tailer runs for up to ten minutes
		// and the turn that spawned it usually ends first, after which the
		// slot is released and a LATER turn — possibly another conversation —
		// writes its own session marker into this same stream. The parser's
		// attribution is sticky, so a bare record landed in whatever
		// conversation happened to own the stream by then (audit M19). The
		// session the task was started in is known here; write it down.
		b := []byte("[[bg]] " + id + ":" + session + " " + line + "\n")
		if d := fcLogSinkWait(g, len(b)); d > 0 {
			time.Sleep(d)
		}
		if err := streamLineAppend(streamPath, b); err != nil {
			emitLogfG("send", g, "warn", "[%s] bg-tail %s: %v", g, id, err)
			return
		}
	}
	// A scanner that stopped on an error did not reach the end of the file: a
	// guest line over the 1 MiB token limit ends this ten-minute tailer
	// silently, and the agent's "output is being written to" notice then names
	// a file nothing is following (audit 2026-09-11 L70).
	if err := sc.Err(); err != nil {
		emitLogfG("send", g, "warn", "bg-tail stopped early group=%s id=%s: %v", g, id, err)
	}
	emitLogfG("send", g, "info", "bg-tail end group=%s id=%s", g, id)
}

// workerRegistryRoot is the guest-side turn-worker registry fc-agent keeps
// (fcguest/workerreg.go): /run/koto/turn-workers/<hex(session)>/<pid>, one
// entry per live turn worker, written by PID 1 when it starts the worker and
// removed when it reaps it. Root-owned 0755/0644, so the exec op (uid 1000)
// can read it but a worker cannot plant or hide an entry.
// A var only so tests can point the real script at a temp registry (as the
// guest image since a72a0c5 provides one); production never reassigns it.
var workerRegistryRoot = "/run/koto/turn-workers"

// workerSessionKey is the registry's on-disk name for a session — hex of
// sessionMarkerName, byte-for-byte what fcguest's workerSessionKey writes.
// Hex keeps any session string a single shell- and path-safe element.
func workerSessionKey(sess string) string {
	return hex.EncodeToString([]byte(sessionMarkerName(sess)))
}

// legacyAgentWorkerPattern is ONLY for guests that predate the registry (no
// workerRegistryRoot directory): the old argv/exe heuristic. It is frozen —
// new harnesses are found through the registry and must never be added here.
//   - claudesdk → the claude CLI ("claude-code" appears only in the resolved
//     exe path, so the matcher greps exe AND cmdline).
//   - venice    → node /sidecar/venice_stream.js (cmdline).
const legacyAgentWorkerPattern = `claude-code|venice_stream\.js`

// interruptAgent sends SIGINT to a running turn worker inside the guest
// without killing the entrypoint shell or fc-agent, so the next inbound
// message still works. The worker aborts the turn on SIGINT; its pipeline
// (stream_filter, timeout wrapper) exits once the worker's stdout closes.
//
// Identification is GENERIC: the guest registry names the exact pids serving
// `sess`, whatever harness they are (claude, codex, pi, venice, a fifth one) —
// no binary name, argv marker or env sniffing. See docs/design/live-steer.md
// for why a pid registry beats an env marker (env is inherited by every tool
// subprocess and daemonized background job; a pid recorded at fork is not).
//
// `sess` NARROWS the kill to one conversation's worker — mandatory since a
// group runs several turns at once (queue.go lanes). "" is the DEFAULT
// session, not a wildcard; there is deliberately no "signal them all" mode.
func interruptAgent(g, sess string) error { return signalAgent(g, sess, "INT") }

// signalAgentTimeout is how long the host waits for one attempt. The script's
// own budget (signalAgentScript) ends well before it.
const signalAgentTimeout = 15 * time.Second

// signalAttempts holds one lock per conversation: at most one stop attempt
// runs in its guest at a time. Two at once undo each other (one lets the
// worker continue while the other still walks a tree it takes for stopped).
var signalAttempts sync.Map // sessKey → *sync.Mutex

// errSignalBusy: another attempt for the same conversation is under way.
var errSignalBusy = errors.New("another stop attempt is still running")

// signalAgent is interruptAgent with the signal as a parameter — the
// post-cancel abort loop in sendNow escalates to KILL when repeated SIGINTs
// don't take a worker down (a worker wedged in a hung tool subprocess can sit
// on SIGINT indefinitely). SIGKILL still yields a clean [[turn_end]]: the
// guest writes it when the worker's pipeline exits, however it exits. sig is a
// caller-supplied constant ("INT"/"KILL"), never user input.
//
// While another attempt runs, INT returns errSignalBusy at once: that attempt
// does the same work, and one that waited could reach the session's NEXT turn
// (the signal names a session, not a turn). KILL waits its turn: its callers
// hold the turn in place (the abort loop runs in the turn's own goroutine, a
// mode cut under killMu).
func signalAgent(g, sess, sig string) error {
	if !fcRunning(g) {
		return fmt.Errorf("group '%s' is not running", g)
	}
	v, _ := signalAttempts.LoadOrStore(sessKey(g, sess), &sync.Mutex{})
	mu := v.(*sync.Mutex)
	if sig == "KILL" {
		mu.Lock()
	} else if !mu.TryLock() {
		return fmt.Errorf("session %q in group '%s': %w", sessionMarkerName(sess), g, errSignalBusy)
	}
	defer mu.Unlock()
	s, rc, err := fcExec(g, signalAgentScript(workerRegistryRoot, sess, sig), signalAgentTimeout)
	if err != nil {
		return fmt.Errorf("fc exec: %v: %s", err, strings.TrimSpace(s))
	}
	if rc != 0 {
		// The script always exits 0; anything else means it was killed.
		return fmt.Errorf("session %q in group '%s': stop script ended early (rc %d): %s",
			sessionMarkerName(sess), g, rc, strings.TrimSpace(s))
	}
	return signalAgentResult(g, sess, s)
}

// signalAgentTree is the mode cut's kill (mode_live.go modeKillFn): the
// worker's whole process TREE, harness and every tool subprocess, including
// tool shells a harness ran detached (setsid). signalAgent's registry script
// already walks the tree (ppid + pgroup, SIGSTOP fixed point) for every cut
// signal and returns errTreeSurvivors when a KILL leaves a member alive, so
// the mode cut and the interrupt/steer/KILL escalation share one kill path.
func signalAgentTree(g, sess, sig string) error { return signalAgent(g, sess, sig) }

// errTreeSurvivors: a tree kill sent SIGKILL but some member was still alive
// when the call gave up waiting.
var errTreeSurvivors = errors.New("process tree still alive after SIGKILL")

// signalAgentResult maps the script's output to the caller's error.
func signalAgentResult(g, sess, s string) error {
	if i := strings.Index(s, "tree-survivors:"); i >= 0 {
		left := strings.TrimSpace(strings.SplitN(s[i+len("tree-survivors:"):], "\n", 2)[0])
		return fmt.Errorf("session %q in group '%s': %w (pids %s)", sessionMarkerName(sess), g, errTreeSurvivors, left)
	}
	if strings.Contains(s, "no-agent-process") {
		return fmt.Errorf("no running agent process for session %q in group '%s'",
			sessionMarkerName(sess), g)
	}
	return nil
}

// signalAgentScript builds the POSIX sh run in the guest (procps isn't
// installed in the slim guest). root is the registry root — a parameter so
// tests can run the exact script against a temp registry.
//
// It must finish inside signalAgentTimeout in a small, busy guest, where one
// fork+exec can take a second. So it FORKS NOTHING PER PROCESS: /proc files
// are read with the shell's own `read` (st, clock), signals go out with the
// builtin kill. The one external command on the registry path is the sleep
// between two looks at members that are still dying.
//
// Registry path (every current guest): signal each pid listed under
// root/<hex(sess)>/. A signal here always cuts the turn (interrupt, steer,
// the abort loop), so it must leave nothing of the turn's running tool work
// behind. The worker's process group alone is not enough: a harness may run
// its tool commands detached (setsid — pi does), so a tool shell sits in its
// own session and group while still being the worker's child, and the worker
// exiting would orphan it to finish its command after the turn ended. So the
// worker and its group (fc-agent starts every worker with Setpgid, pgid ==
// pid) are SIGSTOPped first, then the rest of the tree is collected by parent
// pid, each member SIGSTOPped as it is found, until a pass finds nothing new
// (a stopped process cannot fork).
//
// Then the members die BEFORE the worker, on either signal. A stopped worker
// cannot end the turn, so turn_end cannot precede the death of its tools; and
// the worker is what the detached tools hang from: once it is dead they are
// children of PID 1 and no later attempt can find them.
//   - INT: the members are SIGKILLed, and only once they are all gone does the
//     worker get SIGINT (it owns the graceful abort and its resume state) and
//     SIGCONT.
//   - KILL: the same, then the worker's group and the worker are SIGKILLed,
//     also when a member would not die or the walk ran out of time.
//
// Members left alive are printed as tree-survivors. INT then leaves the tree
// stopped and unsignalled, so the turn does not end with work still alive —
// the abort loop retries and escalates to KILL. Work that had already left
// the tree before the call (double-forked to PID 1, or cs-job, which the
// guest runs outside the worker) is out of its reach and survives.
//
// An attempt can be cut off anywhere (the host gives up at
// signalAgentTimeout). The next one recovers it: a worker left stopped is
// still registered, and the members are killed deepest first, so those not
// yet killed still hang from the worker. fc-agent does not notice that the
// caller went away and lets the old script run on (execCap, 60 s), so an
// attempt first kills its predecessor for the same session, named by pid and
// start time in /tmp/koto-stop-<key>. It also keeps its own time budget, in
// seconds of /proc/uptime since its start: 5 for the walk, 8 until the
// members are gone, 11 for everything.
//
// Legacy path (root absent → guest image predates the registry): the old
// match on legacyAgentWorkerPattern + KOTO_SESSION env. One grep (and one ls)
// over all of /proc picks the workers; only those have their environment read.
// The file lists are built before the greps fork, and $$ is skipped,
// because this script's own cmdline contains the pattern literals.
func signalAgentScript(root, sess, sig string) string {
	return `ROOT='` + root + `'
WANT='` + sessionMarkerName(sess) + `'
KEY='` + workerSessionKey(sess) + `'
SIG='` + sig + `'
clock() {
  NOW=
  read -r NOW NOWX 2>/dev/null </proc/uptime
  NOW=${NOW%%.*}
  NOW=${NOW:-0}
}
st() {
  s= S= PP= PG= BT=
  while IFS= read -r l || [ -n "$l" ]; do s="$s $l"; done 2>/dev/null <"/proc/$1/stat"
  case "$s" in *") "*) ;; *) return 1;; esac
  set -- ${s##*") "}
  [ $# -ge 20 ] || return 1
  S=$1 PP=$2 PG=$3 BT=${20}
}
gone() {
  till=$1
  shift
  while :; do
    left=
    for q in "$@"; do
      st "$q" || continue
      case "$S" in Z|X) ;; *) left="$left $q";; esac
    done
    [ -z "$left" ] && return 0
    clock
    [ "$NOW" -ge "$till" ] && return 1
    sleep 0.1 2>/dev/null || sleep 1
  done
}
hit=0
if [ -d "$ROOT" ]; then
  clock
  T0=$NOW
  st $$
  mypg=$PG
  me="$$ $BT"
  LAST="/tmp/koto-stop-$KEY"
  if [ -f "$LAST" ]; then
    op= ob=
    read -r op ob 2>/dev/null <"$LAST"
    case "$op" in ''|*[!0-9]*) op=$$;; esac
    if [ "$op" != "$$" ] && st "$op" && [ "$BT" = "$ob" ]; then
      kill -KILL "$op" 2>/dev/null
      gone $((T0+2)) "$op"
    fi
  fi
  if [ -f "$LAST" ] || [ ! -e "$LAST" ]; then echo "$me" 2>/dev/null >"$LAST"; fi
  roots=
  for f in "$ROOT/$KEY"/*; do
    [ -f "$f" ] || continue
    p=${f##*/}
    case "$p" in ''|*[!0-9]*) continue;; esac
    [ "$p" = 1 ] && continue
    [ "$p" = "$$" ] && continue
    [ -d "/proc/$p" ] || continue
    roots="$roots $p"
  done
  if [ -n "$roots" ]; then
    hit=1
    G=
    for p in $roots; do
      st "$p" || continue
      if [ "$PG" = "$p" ] && [ "$PG" != "$mypg" ]; then G="$G $PG"; fi
    done
    kill -STOP $roots 2>/dev/null
    for p in $G; do kill -STOP -- "-$p" 2>/dev/null; done
    T=" $roots "
    K=
    cut=
    new=1
    while [ -n "$new" ] && [ -z "$cut" ]; do
      new=
      for d in /proc/[0-9]*; do
        q=${d##*/}
        [ "$q" = 1 ] && continue
        [ "$q" = "$$" ] && continue
        case "$T" in *" $q "*) continue;; esac
        clock
        [ "$NOW" -ge $((T0+5)) ] && { cut=1; break; }
        st "$q" || continue
        case "$T" in
          *" $PP "*) ;;
          *) case " $G " in *" $PG "*) ;; *) continue;; esac;;
        esac
        case "$S" in Z|X) continue;; esac
        kill -STOP "$q" 2>/dev/null
        T="$T$q "
        K="$q $K"
        new=1
      done
    done
    left=
    if [ "$SIG" = KILL ]; then
      if [ -n "$K" ]; then
        kill -KILL $K 2>/dev/null
        gone $((T0+8)) $K
      fi
      for p in $G; do kill -KILL -- "-$p" 2>/dev/null; done
      kill -KILL $roots 2>/dev/null
      gone $((T0+11)) $roots $K
    elif [ -z "$cut" ]; then
      if [ -n "$K" ]; then
        kill -KILL $K 2>/dev/null
        gone $((T0+8)) $K
      fi
      if [ -z "$left" ]; then
        kill -"$SIG" $roots 2>/dev/null
        kill -CONT $roots 2>/dev/null
      fi
    fi
    [ -n "$left$cut" ] && echo "tree-survivors:$left${cut:+ and maybe more, out of time}" >&2
  fi
else
  D= C= X=
  for d in /proc/[0-9]*; do
    p=${d##*/}
    [ "$p" = 1 ] && continue
    [ "$p" = "$$" ] && continue
    D="$D $d" C="$C $d/cmdline" X="$X $d/exe"
  done
  C=$(grep -laE -e '` + legacyAgentWorkerPattern + `' $C 2>/dev/null; ls -l $X 2>/dev/null | grep -aE -e '-> .*(` + legacyAgentWorkerPattern + `)')
  for d in $D; do
    case "$C" in *"$d/cmdline"*|*"$d/exe -> "*) ;; *) continue;; esac
    tr '\0' '\n' 2>/dev/null <"$d/environ" | grep -qxF -e "KOTO_SESSION=$WANT" || continue
    kill -"$SIG" "${d##*/}" 2>/dev/null && hit=1
  done
fi
[ "$hit" = 1 ] || echo no-agent-process >&2
exit 0`
}

// ---- send -----------------------------------------------------------------

// fencePromptEcho neutralizes marker forgery in the `>>> ` prompt echo. The
// echo is written raw into the host log, where every continuation line of a
// multi-line message is parsed by the shared marker grammar — so a message
// body carrying "\n[[turn_end]]" or "\n[[notify]] …" would end the turn or
// banner the operator. Message text is not always operator-typed: job_done
// output (flushNotify), main's ctl `send`, and delegation reports all reach
// here. Continuation lines that would parse as a marker get the same leading
// backslash stream_filter.js uses for close markers in tool output: the
// parser then sees plain text, and the reader sees the literal line.
func fencePromptEcho(msg string) string {
	if !strings.Contains(msg, "\n") {
		return msg
	}
	lines := strings.Split(msg, "\n")
	for i := 1; i < len(lines); i++ {
		l := lines[i]
		if strings.HasPrefix(l, "[[") || strings.HasPrefix(l, "[ts:") || strings.HasPrefix(l, ">>> ") {
			lines[i] = "\\" + l
		}
	}
	return strings.Join(lines, "\n")
}

// sendNow performs one message turn for group g in the given session ("" =
// default): compose the system prompt, deliver it, and block until
// [[turn_end]] (or turnWaitTimeout).
//
// It is NOT safe to call concurrently for the same SESSION — serialization is
// provided by that session's queue worker (queue.go), its sole caller. Across
// sessions it IS concurrent, up to groupSlots turns per group, which is why
// every piece of turn state it touches is keyed by session (completion
// channel, stall flag) or by the SLOT it acquires (the guest log stream it
// writes its prompt marker into, and the stream the guest writes the response
// to). Two turns sharing any of those would interleave a non-atomic sequence,
// mix their frames into one unparseable stream, and race on each other's
// completion signal.
func sendNow(g, session, msg string) error {
	// The turn's span (otel_spans.go): nil, and every use a no-op, when
	// export is off.
	ot := otelTurnBegin(g, session)
	err := sendNowTurn(ot, g, session, msg)
	ot.end(err)
	return err
}

// denyCutTurnApprovals is the turn goroutine's sweep once its cancel channel
// closed: every approval g/session still has open is denied, labelled
// "mode-change" when a mode change cut the turn and "interrupt" otherwise.
// This sweep can run before applyModeChange's own; cutTurnForMode closes the
// channel and records the cut in one queuesMu section, so the record is
// already visible here. Reports whether the cut was a mode change.
func denyCutTurnApprovals(g, session string) bool {
	modePending := modeCancelPending(g, session)
	who := "interrupt"
	if modePending {
		who = "mode-change"
	}
	denyApprovals(g, session, nil, decDeny, who, true)
	return modePending
}

func sendNowTurn(ot *otelTurn, g, session, msg string) error {
	emitLogfG("send", g, "info", "group=%s session=%s bytes=%d", g, sessionMarkerName(session), len(msg))
	// Phase reporting for clients (activity.go). Opened before ensure() —
	// booting a stopped microVM is several seconds with nothing else to show —
	// and closed on every exit path, including the stall timeout. Goal turns
	// are excluded: the phase is a group-scoped clock describing the
	// conversation the operator is waiting on, and an unattended iteration
	// cycling llm→work→stream every few seconds would overwrite it. Goal
	// progress surfaces as goal_* events in the goal's own session instead.
	if !isReservedSession(session) {
		activityTurnBegin(g, session)
		defer activityTurnEnd(g, session)
	}
	// The turn's cancel channel (armed by sendWorker, closed by the Interrupt
	// RPC). An interrupt that lands while the VM is still booting or while
	// this turn waits for a slot has no guest process to signal — the channel
	// is how it still takes effect: the prompt is discarded before it is ever
	// delivered. Checked after both potentially long waits (ensure, slot
	// acquisition); once delivered, the abort loop in the wait below owns it.
	cancelC := turnCancelCh(g, session)

	_, ensureSp := otelSpan(ot.Ctx(), "koto.ensure", g)
	_, err := ensure(g, g == "main")
	otelEnd(ensureSp, err)
	if err != nil {
		emitLogfG("send", g, "error", "ensure group=%s: %v", g, err)
		return err
	}
	if turnCanceled(cancelC) {
		emitLogfG("send", g, "info", "group=%s session=%s: turn canceled during boot; prompt discarded", g, sessionMarkerName(session))
		return nil
	}

	// A slot is this turn's private log stream, held for the turn's whole
	// life. Acquired AFTER ensure() so a boot doesn't occupy one, and released
	// on every exit path. Blocks while all groupSlots are busy, which is the
	// concurrency cap doing its job — the queue worker for this session is the
	// only thing waiting. The wait is cancellable (audit M140): it can be a
	// long one, and a turn interrupted during it used to wait anyway, then
	// acquire a slot purely to hand it straight back at the check below.
	hold, gotSlot := acquireSlot(g, session, cancelC)
	if !gotSlot {
		emitLogfG("send", g, "info", "group=%s session=%s: turn canceled while waiting for a slot; prompt discarded", g, sessionMarkerName(session))
		return nil
	}
	slot := hold.slot
	ot.bindSlot(slot)
	defer releaseSlot(hold) // no-op if the stall path quarantined it, or if
	// the quarantine was lifted and the slot re-handed out (audit M40)
	ensureSlotTail(g, slot)
	if turnCanceled(cancelC) {
		emitLogfG("send", g, "info", "group=%s session=%s: turn canceled before delivery; prompt discarded", g, sessionMarkerName(session))
		return nil
	}

	v := vol(g)
	logPath := slotLogPath(g, slot)

	// The [[session]] marker attributes everything from here to the next
	// marker in THIS stream to this turn's session — both in the live tailer
	// and in History replay. Written unconditionally (default = "-") so a
	// default turn after a named one resets the attribution. The slot is what
	// makes the sticky marker safe again: no other turn writes here.
	writeTurnHeader(logPath, session, msg)

	sp := composeSystemPrompt(g)
	// Built from the account store for the group's (provider, auth) on every
	// turn — even a group that never called yet sees its account's budget.
	// Compaction turns are delivered verbatim (turnMessage): the guest keys
	// off their first bytes.
	augmented := turnMessage(msg, func() string { return contextBlock(budgetKeyFor(groupProvider(g)), latestMetric(g)) })
	// A video goes ahead of its message, on a connection of its own
	// (video.go). An interrupt in the middle discards the prompt.
	augmented = deliverVideos(g, augmented, cancelC)
	if turnCanceled(cancelC) {
		emitLogfG("send", g, "info", "group=%s session=%s: turn canceled before delivery; prompt discarded", g, sessionMarkerName(session))
		return nil
	}

	// microVM delivery: the guest agent materializes the per-session
	// system-prompt + config.json in the guest workspace and writes the
	// "<session> <slot> <b64>" line to the in-guest FIFO. Turn completion
	// arrives as [[turn_end]] on this slot's stream → host file → its tailer,
	// which drives the wait below.
	//   1. ensureTail — the group stream's tailer (slot's was started above).
	//   2. drain — discard stale turn_end tokens from prior turns of this
	//      session.
	//   3. fcSendMsg — deliver; the guest eventually emits [[turn_end]].
	//   4. wait — block until the tailer sees our completion, bounded by
	//      turnWaitTimeout (a wedged guest loop is flagged stalled, not
	//      blocking this session's queue worker forever).
	ensureTail(g)
	doneC := turnDoneCh(g, session)
drain:
	for {
		select {
		case <-doneC:
			continue
		default:
			break drain
		}
	}
	cfgB, _ := os.ReadFile(filepath.Join(v, ".cs", "config.json"))
	if !isReservedSession(session) {
		activityTurnDelivering(g, session)
	}
	if err := fcSendMsg(g, session, slot, augmented, sp, cfgB, otelTraceparent(ot.Ctx())); err != nil {
		// An error here is an AMBIGUOUS delivery, not a proven non-delivery.
		// fc-agent starts runTurn BEFORE it replies, so a transport failure,
		// a lost response or a deadline all leave a turn possibly running in
		// the guest, writing to this slot's stream. The deferred releaseSlot
		// would then hand the slot to another session while that writer is
		// still live — the exact interleaving slots exist to prevent (audit
		// M61). Quarantine instead, which is what the stall path already does
		// for the same reason: the slot comes back when the VM's death proves
		// no writer survived (releaseGroupQuarantine), not before.
		quarantineSlot(hold)
		emitLogfG("send", g, "warn", "[%s] delivery failed ambiguously (%v) — quarantining slot %d until the VM is known dead", g, err, slot)
		return err
	}
	// The stall clock pauses while this session has a tool approval pending
	// (approvals.go stallClock): an operator deciding is not a wedged guest.
	// Hard-capped in wall time. With nothing pending it is exactly the old
	// turnWaitTimeout timer, sampled once a second.
	sc := newStallClock(g, session, time.Now())
	stallTick := time.NewTicker(time.Second)
	defer stallTick.Stop()
	stall := make(chan struct{})
	var retry <-chan time.Time
	sigAttempts := 0
	modeCut := false
	for {
		select {
		case out := <-doneC:
			if out == turnAborted {
				// The VM went away mid-turn. The wait ended, but the turn did
				// not: returning nil told every caller it had (M102).
				return fmt.Errorf("turn aborted: the group's VM exited mid-turn")
			}
			return nil
		case <-cancelC:
			// Interrupt requested mid-turn. The RPC already fired one
			// best-effort SIGINT; from here this turn owns making the abort
			// stick — a worker that hadn't spawned yet when the RPC looked
			// (delivery still in flight in the guest) or one that ignores
			// SIGINT is re-signaled every interruptRetryDelay, escalating to
			// SIGKILL after interruptKillAfter attempts. [[turn_end]] still
			// arrives through the normal path (run_turn writes it when the
			// worker dies), so the queue advances to the next prompt exactly
			// as after a completed turn.
			// An interrupt (or stop) settles every approval this turn still
			// has open as a deny, written down the turn connection.
			modePending := denyCutTurnApprovals(g, session)
			cancelC = nil // closed channel is always ready; don't spin
			if modePending {
				// A mode change cut this turn (mode_live.go): it already
				// SIGKILLed the harness tree; every retry kills the tree
				// again — no SIGINT grace for the old posture.
				modeCut = true
				retry = time.After(modeCutRetryDelay)
			} else {
				retry = time.After(interruptRetryDelay)
			}
		case <-retry:
			// A stopped VM can never deliver [[turn_end]] — the guest process
			// that would write it is gone with the VM. Retiring the turn here
			// is what makes stopGroup's cancel stick: without it the loop
			// re-signals a dead VM every tick for the full turnWaitTimeout,
			// and the stall path then calls selfHeal, which RESTARTS the group
			// the operator just stopped. Checked on the retry tick rather than
			// at cancel time because the VM is usually still up at that
			// instant — stopGroup cancels before it powers off.
			if !fcRunning(g) {
				emitLogfG("send", g, "info", "group=%s session=%s: VM stopped mid-turn; prompt discarded",
					g, sessionMarkerName(session))
				return nil
			}
			sig := "INT"
			if sigAttempts++; sigAttempts >= interruptKillAfter || modeCut {
				sig = "KILL"
			}
			sigFn := signalAgent
			if modeCut {
				sigFn = signalAgentTree
			}
			if err := sigFn(g, session, sig); err != nil {
				emitLogfG("send", g, "info", "group=%s session=%s: interrupt SIG%s: %v", g, sessionMarkerName(session), sig, err)
			}
			retry = time.After(interruptRetryDelay)
		case now := <-stallTick.C:
			if sc.due(now) {
				close(stall)
				stallTick.Stop()
			}
		case <-stall:
			setStalled(g, session, true)
			// The guest side of this turn may still be alive and writing into
			// the slot's stream, so the slot must NOT return to the pool —
			// quarantine it (the deferred releaseSlot sees the flag and
			// no-ops). It frees on VM death or a successful self-heal restart.
			quarantineSlot(hold)
			emitLogfG("send", g, "warn", "group=%s session=%s: no turn_end within %s; STALLED (guest loop wedged?), advancing queue",
				g, sessionMarkerName(session), turnWaitTimeout)
			// The result matters (audit M145). A self-heal that did NOT happen
			// — breaker open, or the restart itself failed — leaves the guest
			// worker this turn started potentially alive, and retiring the turn
			// regardless lets the session's next prompt run beside it: two
			// claude processes on one conversation id, sharing a workspace.
			// The slot quarantine above only protects the log STREAM; the
			// conversation needs its own fence, lifted when the VM dies or is
			// replaced, or when the wedged worker finally writes turn_end.
			if !selfHeal(g, time.Now()) {
				markSessionWedged(g, session)
				emitLogfG("send", g, "error",
					"group=%s session=%s: self-heal did not take; the conversation is fenced until the group restarts",
					g, sessionMarkerName(session))
			}
			// An error, not nil: a successful self-heal CLEARS the stall flags
			// before this returns, so a caller checking isStalled afterwards
			// sees a healthy group and concludes the turn ran (M102). It did
			// not — that is what the stall was.
			return fmt.Errorf("turn stalled: no turn_end within %s", turnWaitTimeout)
		}
	}
}

// turnCanceled is a non-blocking poll of a turn's cancel channel (nil-safe:
// a nil channel — no turn armed — reads as not canceled).
func turnCanceled(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// interruptRetryDelay / interruptKillAfter govern the post-cancel abort loop
// in sendNow: re-signal the worker every retry tick, switching from SIGINT to
// SIGKILL once interruptKillAfter attempts didn't take it down.
const (
	interruptRetryDelay = 2 * time.Second
	interruptKillAfter  = 3
	// modeCutRetryDelay is the re-kill tick of a turn a mode change cut: the
	// harness tree was already SIGKILLed synchronously; this only covers a
	// worker that had not spawned yet when that kill ran.
	modeCutRetryDelay = 500 * time.Millisecond
)

// turnWaitTimeout is how long send() waits for a turn's [[turn_end]] before
// declaring the group stalled. Must exceed entrypoint.sh's TURN_TIMEOUT so a
// legitimately long-but-bounded turn is never misread as a wedge.
const turnWaitTimeout = 25 * time.Minute

// emit fans an Event out to all subscribers of `g`. The caller supplies
// the variant-specific fields (Msg, Text, Name/Input, Words/Body, …); we
// set Group and Ts (defaulting Ts to now if the caller left it zero).
// turnDone is an internal per-(group, LANE) signal used by sendNow to block
// until the guest has finished writing the response. emit() pushes a token on
// every "turn_end" event, onto the lane of the session that event is
// attributed to; sendNow drains stale tokens before delivering and then waits
// for the next one on its own lane. Buffered so emit() never blocks even if no
// sender is currently waiting (the standard case — TUI subscribers consume
// turn_end via the stream, the channel is for in-process callers only).
//
// Per SESSION, not per group: up to groupSlots turns are in flight at once
// now, and a single channel would let one conversation's turn_end retire
// another's — the queue worker would advance onto the next message while the
// guest was still writing the previous response. Session granularity is exact
// because a session is single-flight, and it is why each concurrent turn needs
// its own guest log stream: turn_end must be attributed to the session that
// produced it, not to whatever the sticky marker last named.
var (
	turnDoneMu sync.Mutex
	turnDone   = map[string]chan turnOutcome{}
)

// turnOutcome says WHY a turn's wait ended. The channel used to carry
// struct{}, so a VM exit and a real [[turn_end]] were the same signal and
// sendNow returned nil for both — which the goal loop reads as "the turn ran"
// (audit M102).
type turnOutcome int

const (
	turnCompleted turnOutcome = iota // a genuine [[turn_end]]
	turnAborted                      // the VM went away mid-turn
)

func turnDoneCh(g, session string) chan turnOutcome {
	turnDoneMu.Lock()
	defer turnDoneMu.Unlock()
	k := sessKey(g, session)
	c, ok := turnDone[k]
	if !ok {
		c = make(chan turnOutcome, 16)
		turnDone[k] = c
	}
	return c
}

// stalledG tracks CONVERSATIONS whose turn appears wedged: a message was
// delivered but no [[turn_end]] arrived within turnWaitTimeout. Set by sendNow
// on that timeout, cleared by notifyTurnDone the instant that session's turn
// completes. Per session because one conversation grinding into its 25-minute
// timeout says nothing about the nine others that may be running — and
// isStalled is what the goal driver reads to decide whether its own iteration
// actually ran.
//
// GroupInfo.Stalled stays a per-GROUP flag (groupStalled): to a client, "this
// group is wedged" is the useful signal, and either lane hanging qualifies.
var (
	stallMu  sync.Mutex
	stalledG = map[string]bool{}
)

func setStalled(g, session string, v bool) {
	stallMu.Lock()
	stalledG[sessKey(g, session)] = v
	stallMu.Unlock()
}

// isStalled reports the stall state of one conversation.
// clearGroupStalls drops every stall flag in g — used after a restart, which
// replaces the whole guest loop and so invalidates any per-conversation
// verdict about it.
func clearGroupStalls(g string) {
	stallMu.Lock()
	defer stallMu.Unlock()
	for k := range stalledG {
		if gg, _, ok := splitSessKey(k); ok && gg == g {
			delete(stalledG, k)
		}
	}
}

func isStalled(g, session string) bool {
	stallMu.Lock()
	defer stallMu.Unlock()
	return stalledG[sessKey(g, session)]
}

// groupStalled is the client-facing rollup: any wedged conversation flags the
// group, which is the signal a client actually wants ("something in here is
// stuck").
func groupStalled(g string) bool {
	stallMu.Lock()
	defer stallMu.Unlock()
	for k, v := range stalledG {
		if !v {
			continue
		}
		if gg, _, ok := splitSessKey(k); ok && gg == g {
			return true
		}
	}
	return false
}

// Self-heal: when send() declares a group stalled (sidecar loop wedged, not
// just a slow turn — see turnWaitTimeout), restart it so the loop comes back.
// restart() = stopGroup + ensure; conversation context survives via the
// --continue session files in the bind-mounted workspace, so a heal is
// transparent to the agent.
//
// Circuit breaker (healMaxAttempts per healWindow) is mandatory: a group that
// wedges for a *deterministic* reason — poisoned session file, a prompt that
// reliably hangs past TURN_TIMEOUT — would otherwise restart-loop forever. We
// deliberately do NOT re-deliver the message that triggered the stall (it may
// be the cause); we only restore the loop. Past the breaker we give up, leave
// the group flagged STALLED, and log an error so it surfaces for manual
// /restart rather than thrashing.
const (
	healMaxAttempts = 3
	healWindow      = 30 * time.Minute
)

var (
	healMu       sync.Mutex
	healAttempts = map[string][]time.Time{}
)

// selfHeal restarts a wedged group unless the breaker is open. Returns true if
// it restarted. Called only from sendNow (i.e. on the group's queue worker);
// restart()/stopGroup()/ensure() touch no send queue, so this cannot deadlock
// against the worker that invoked it.
func selfHeal(g string, now time.Time) bool {
	healMu.Lock()
	cutoff := now.Add(-healWindow)
	kept := healAttempts[g][:0]
	for _, t := range healAttempts[g] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= healMaxAttempts {
		healAttempts[g] = kept
		healMu.Unlock()
		emitLogfG("selfheal", g, "error", "group=%s: circuit breaker OPEN (%d restarts within %s); leaving STALLED — manual /restart needed", g, len(kept), healWindow)
		return false
	}
	kept = append(kept, now)
	healAttempts[g] = kept
	attempt := len(kept)
	healMu.Unlock()

	emitLogfG("selfheal", g, "warn", "group=%s: restarting wedged sidecar (attempt %d/%d in %s)", g, attempt, healMaxAttempts, healWindow)
	if _, err := restart(g); err != nil {
		emitLogfG("selfheal", g, "error", "group=%s: restart failed: %v", g, err)
		return false
	}
	clearGroupStalls(g)       // fresh loop is live; the next turn_end re-confirms
	releaseGroupQuarantine(g) // the restart killed any writer a stalled turn left behind
	emitLogfG("selfheal", g, "info", "group=%s: sidecar restarted; loop restored", g)
	return true
}

// notifyTurnDone retires `sess`'s in-flight turn. The session comes from the
// turn_end event's own attribution, which is exact because each concurrent
// turn has its own log stream (fcSlotLogSink) — an event's session is set by
// the [[session]] marker at the head of that stream, not by whichever turn
// wrote last.
func notifyTurnDone(g, sess string) {
	setStalled(g, sess, false) // a turn completed → that conversation is alive
	// ...and if it was fenced by a failed self-heal (M145), the worker that
	// fence existed for has just proved it finished. This is the group
	// recovering on its own, without the /restart the fence otherwise needs.
	clearSessionWedged(g, sess)
	c := turnDoneCh(g, sess)
	select {
	case c <- turnCompleted:
	default:
		// Buffer full — multiple completions piled up with no waiter.
		// Dropping is safe; send() drains before waiting anyway.
	}
}

// abortInflightTurn unblocks a sendNow that is parked on turnDoneCh waiting for
// [[turn_end]] when the VM process it was talking to has exited — a crash or a
// deliberate stop/restart. Without this the queue worker (queue.go) would stay
// blocked for the full turnWaitTimeout (25m) on a turn that can never complete,
// and every message queued behind it hangs until the timeout fires. Unlike
// notifyTurnDone this does NOT clear the stalled flag or claim the loop is
// alive — the turn was lost, not completed; it only wakes the worker so the
// queue advances onto the freshly (re)started VM. A spurious token pushed when
// no turn is in flight is drained by the next sendNow's pre-wait drain loop.
func abortInflightTurn(g string) {
	// The VM is gone, and so are the turn connections: every open approval
	// is denied (logged); nothing can be written back.
	denyApprovals(g, "*", nil, decDeny, "vm-exit", false)
	// Every running conversation: the VM took all of them down with it.
	for _, sess := range inFlightSessions(g) {
		c := turnDoneCh(g, sess)
		select {
		case c <- turnAborted:
		default:
		}
	}
}

// failInflightTurn wakes the ONE conversation whose turn cannot complete —
// sendNow parked on turnDoneCh for a [[turn_end]] that will never be written
// (audit 2026-09-11 L81). It is abortInflightTurn narrowed to a single session:
// a transcript sink refusing writes is that stream's fault (its ceiling, its
// file), and reporting the group's other, healthy turns as aborted would
// advance their queues past turns still running in the guest.
func failInflightTurn(g, session string) {
	select {
	case turnDoneCh(g, session) <- turnAborted:
	default:
	}
}
