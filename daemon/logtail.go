package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// ---- notify marker delivery -------------------------------------------------
//
// The ctl `notify` verb must not append its [[notify]] marker directly: the
// guest's log stream (fcLogSink) writes the same file, so a blind O_APPEND
// lands mid-line whenever a turn is streaming (the marker glues onto the
// partial line and stops parsing as a marker), and a marker landing inside an
// open [[think]]/[[tool_out]] block is deliberately swallowed as body by the
// parser's nesting rule (which must stay — tool output is attacker
// influenceable, and un-nesting the marker would let fetched content forge
// operator notifications). Only the tailer knows both hazards: whether the
// file tail is at a line boundary AND whether the parser is inside a block.
// So the verb queues the rendered marker line here and the tailer appends it
// at the next safe point, typically within one 50ms poll on an idle group.
// In-memory and best-effort by design (cs-notify documents this): a daemon
// restart drops undelivered markers.

// notifyQueueMax bounds a group's undelivered markers. The verb's rate limit
// already caps inflow; this is the backstop for a group parked inside a
// never-ending block. Excess is rejected, not silently dropped.
const notifyQueueMax = 32

var (
	notifyQueueMu sync.Mutex
	notifyQueue   = map[string][]string{}

	// logWriteLocks serializes appends to ONE host log FILE between its guest
	// stream sink and the tailer's marker flush, so the boundary check and the
	// append are atomic against the sink.
	//
	// Keyed by path, not by group: a group now has one stream per concurrency
	// slot plus the group stream, and they are independent files. A per-group
	// lock made every slot's chunk append wait on every other slot's — with
	// ten turns streaming at once that is pure false sharing, and each critical
	// section holds an open/write/close (logSinkAppend opens per chunk by
	// design, see its comment).
	logWriteLocks   = map[string]*sync.Mutex{}
	logWriteLocksMu sync.Mutex
)

func logWriteLock(path string) *sync.Mutex {
	logWriteLocksMu.Lock()
	defer logWriteLocksMu.Unlock()
	mu := logWriteLocks[path]
	if mu == nil {
		mu = &sync.Mutex{}
		logWriteLocks[path] = mu
	}
	return mu
}

// queueNotify enqueues one rendered [[notify]] marker line (no trailing
// newline) for delivery by the group's tailer. False = backlog full.
func queueNotify(g, marker string) bool {
	notifyQueueMu.Lock()
	defer notifyQueueMu.Unlock()
	if len(notifyQueue[g]) >= notifyQueueMax {
		return false
	}
	notifyQueue[g] = append(notifyQueue[g], marker)
	return true
}

// dropQueuedNotifies discards g's queued-but-unwritten markers: every one of
// them when all is true, otherwise only those belonging to `session`.
//
// The transcript rewrite a clear performs can only remove what is already in
// the file. A marker still sitting in notifyQueue is appended by the next
// tryFlushNotify — i.e. lands AFTER the clear, in a conversation the operator
// has just erased (audit M133).
//
// Boundary, stated rather than papered over: a flush that has already taken
// its batch out of the queue can still append it. That window is the few
// microseconds between the dequeue and the write, so what survives it is a
// notification delivered concurrently with the clear, not one the clear was
// asked to erase.
func dropQueuedNotifies(g, session string, all bool) {
	notifyQueueMu.Lock()
	defer notifyQueueMu.Unlock()
	if all {
		delete(notifyQueue, g)
		return
	}
	pending := notifyQueue[g]
	kept := pending[:0]
	for _, m := range pending {
		if ns, ok := notifyMarkerSession(m); ok && ns == session {
			continue
		}
		kept = append(kept, m)
	}
	if len(kept) == 0 {
		delete(notifyQueue, g)
		return
	}
	notifyQueue[g] = kept
}

// notifyDeliver is the one funnel every notification producer goes through
// (ctl `notify` verb, resource alerts, forwarded log lines): flatten +
// truncate, queue the [[notify]] marker, arm the group's tailer, and mirror
// the full notification into the daemon log. The banner and the desktop
// popup are transient, and the group-log marker they persist in is erased by
// a later `/clear` — the info mirror is the record the operator checks
// afterwards. info deliberately: error would re-enter forwardLogAlert.
// title/msg are sanitized for the mirror because cs-notify text is
// agent-controlled and the daemon log reaches stderr and the TUI log pane
// unframed. False = backlog full, nothing queued or logged.
func notifyDeliver(g, sev, session, title, msg string) bool {
	return notifyDeliverAbout(g, "", inboxSourceDaemon, sev, session, title, msg)
}

// notifyDeliverAbout is notifyDeliver with inbox attribution split from
// banner routing: g is the stream the banner/marker rides (main, for
// daemon alerts); about is the group the notification concerns and the
// one its inbox entry is filed under ("" or invalid = g); source is who
// raised it (inboxSourceGuest for cs-notify, inboxSourceDaemon otherwise).
// about comes from daemon state (the subject group of a log line, posture
// finding, resource sample), never from notification text.
func notifyDeliverAbout(g, about, source, sev, session, title, msg string) bool {
	if about == "" || !validGroupName(about) {
		about = g
	}
	inboxSess := session
	if about != g {
		// session names one of g's sessions (the banner's); it means
		// nothing under the subject group.
		inboxSess = ""
	}
	t := truncateRunes(flattenInline(title), notifyTitleMax)
	b := truncateRunes(flattenInline(msg), notifyMsgMax)
	if !queueNotify(g, notifyMarker(time.Now().UnixMilli(), sev, session, t, b)) {
		return false
	}
	line := sanitize(t)
	if b != "" {
		line += " — " + sanitize(b)
	}
	emitLogfG("notify", g, "info", "[%s] %s notification session=%s: %s",
		g, sev, sessionMarkerName(session), line)
	// The inbox's notification store (inbox.go): the same flattened +
	// truncated text, kept until the operator dismisses it.
	inboxAddNotification(about, sev, inboxSess, t, b, source)
	ensureTail(g)
	return true
}

// tryFlushNotify appends the group's queued markers if the tailer is at a
// safe point: caught up to EOF with no partial line buffered (atBoundary)
// and not inside a thinking/tool_out block. The write lock makes the
// file-tail recheck and the append atomic against fcLogSink — the sink may
// have written since the tailer's last read.
func tryFlushNotify(g string, lp *logParser, atBoundary bool) {
	if !atBoundary || lp.inThinking || lp.inToolOut {
		return
	}
	notifyQueueMu.Lock()
	pending := notifyQueue[g]
	if len(pending) == 0 {
		notifyQueueMu.Unlock()
		return
	}
	delete(notifyQueue, g)
	notifyQueueMu.Unlock()

	mu := logWriteLock(groupLogPath(g))
	mu.Lock()
	defer mu.Unlock()
	if !logAtLineBoundary(g) {
		// The sink beat us to it mid-line — requeue and retry next poll.
		notifyQueueMu.Lock()
		notifyQueue[g] = append(pending, notifyQueue[g]...)
		notifyQueueMu.Unlock()
		return
	}
	for _, m := range pending {
		notifyExpect(g, m)
		// Locked variant: the group stream's write lock is held above, and
		// streamLogAppend takes it (M119).
		logAppendLocked(g, []byte(m+"\n"))
	}
}

// notifyExpected is the live tailer's allowlist of [[notify]] lines: only a
// marker the daemon itself appended (tryFlushNotify) may become a live
// `notification` event. The guest writes the same file over vsock 9001, so a
// forged marker there — or one smuggled in through a prompt echo — would
// otherwise banner/BEL the operator with no rate limit at all (the ctl
// `notify` verb's notifyAllow bucket only guards the verb). Counted, not a
// set, so two identical legitimate markers both pass and a verbatim replay
// after consumption does not. History replay is unaffected: replayed
// notifications never pop the WM or the banner.
var (
	notifyExpectMu sync.Mutex
	notifyExpectN  = map[string]map[string]int{}
)

func notifyExpect(g, marker string) {
	notifyExpectMu.Lock()
	defer notifyExpectMu.Unlock()
	m := notifyExpectN[g]
	if m == nil {
		m = map[string]int{}
		notifyExpectN[g] = m
	}
	m[marker]++
}

func notifyExpected(g, marker string) bool {
	notifyExpectMu.Lock()
	defer notifyExpectMu.Unlock()
	m := notifyExpectN[g]
	if m[marker] == 0 {
		return false
	}
	m[marker]--
	if m[marker] == 0 {
		delete(m, marker)
	}
	return true
}

// logAtLineBoundary reports whether the group's log file currently ends at a
// line boundary (empty/missing counts — the marker can open the file).
func logAtLineBoundary(g string) bool {
	mid, known := logEndsMidline(filepath.Join(vol(g), ".cs", "log"))
	return known && !mid
}

// logEndsMidline reads whether the log at p currently ends without a newline —
// i.e. whether the next byte appended to it would continue a line rather than
// start one. known is false when the tail could not be read; callers choose the
// safe reading for their own purpose (escape as if at a line start, AND open a
// fresh line as if mid-line). A missing or empty file is a line start.
//
// Every writer of a slot stream asks the FILE, under logWriteLock, instead of
// remembering what it last wrote itself (fuzz 2026-10-09 F1): the stream has
// several writers, and one writer's memory of "the line is open" goes stale the
// moment another appends a whole line.
func logEndsMidline(p string) (mid, known bool) {
	f, err := os.Open(p)
	if err != nil {
		return false, os.IsNotExist(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, false
	}
	if st.Size() == 0 {
		return false, true
	}
	var b [1]byte
	if _, err := f.ReadAt(b[:], st.Size()-1); err != nil {
		return false, false
	}
	return b[0] != '\n', true
}

var tsRE = regexp.MustCompile(`^\[ts:(\d+)\]$`)

func parseTSLine(line string) (float64, bool) {
	m := tsRE.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return float64(n) / 1000.0, true
}

// A group's frames live in several files host-side:
//
//	.cs/log      the GROUP stream: everything the host writes about the group
//	             rather than about one turn — proxy error lines, delivered
//	             [[notify]] markers — plus every turn from before slots
//	             existed, which is why it keeps the historical name.
//	.cs/log.<n>  one per concurrency slot (queue.go), carrying the turns that
//	             ran in that slot.
//
// Separate FILES, not one file with per-line tags, because the marker grammar
// is a block state machine ([[think_begin]]…[[think_end]], tool_out, and the
// sticky [[session]] attribution): two turns writing into one stream would
// interleave mid-block with no way to reassemble them. One stream per slot
// keeps each parse exactly as it was when a group ran one turn at a time.
//
// Which slot a turn used carries no meaning — attribution rides in the
// [[session]] marker at the head of each turn, and History merges every stream
// on ts.
func groupLogPath(g string) string { return filepath.Join(vol(g), ".cs", "log") }

func slotLogPath(g string, slot int) string {
	return filepath.Join(vol(g), ".cs", fmt.Sprintf("log.%d", slot))
}

// logPaths is every stream that belongs to g, group stream first.
func logPaths(g string) []string {
	out := []string{groupLogPath(g)}
	for i := 0; i < groupSlots; i++ {
		out = append(out, slotLogPath(g, i))
	}
	return out
}

// tailTruncMark heads the surviving tail of an over-long partial line. It is
// content, not framing: its job is to make the synthetic line start impossible
// to confuse with a real one, and to say so (audit 2026-09-11 L22).
const tailTruncMark = "…[line truncated] "

// tailMaxPartial caps the tailer's partial-line buffer (audit L5).
const tailMaxPartial = 8 << 20

// tailMaxLiveEvent bounds the partial-line text put on the wire per read. Far
// more than any terminal renders of one unterminated line, far less than the
// buffer the parser keeps.
const tailMaxLiveEvent = 64 << 10

// tailBytes returns the last max bytes of s, cut on a rune boundary so a
// truncated partial never carries half a code point into a renderer.
func tailBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[len(s)-max:]
	for i := 0; i < len(s) && i < 4; i++ {
		if utf8.RuneStart(s[i]) {
			return s[i:]
		}
	}
	// The whole slice is continuation bytes — only reachable when max is
	// smaller than one rune, which production never does. Empty beats invalid.
	return ""
}

// tailFile tails one stream. isGroup marks the group stream, which is the only
// one host-side notification delivery writes into.
func tailFile(g, p string, isGroup bool) {
	f, ino, err := openTailAtEOF(p)
	if err != nil {
		return
	}
	tailFrom(g, p, isGroup, f, ino)
}

// openTailAtEOF opens a stream for tailing, positioned at its current end —
// the point from which the tailer reports. The ensure* callers run it
// SYNCHRONOUSLY and hand the file to the goroutine, and that split is the
// whole fix for a lost-marker race: sendNow calls ensureSlotTail and then at
// once writes the turn's [[session]] marker into the slot. When the open and
// the seek happened inside the goroutine, they usually landed AFTER that
// write, so the tailer never saw the marker and attributed the turn —
// [[turn_end]] included — to the default session. The named session's
// sendNow then waited on a completion delivered to another lane: its queue
// froze, and turnWaitTimeout later the group was marked STALLED and
// self-healed, i.e. its VM restarted under every other running turn. Only a
// slot's FIRST tailer can lose the race, which is why it took two sessions
// running at once: the second one is what gets a fresh slot.
func openTailAtEOF(p string) (*os.File, uint64, error) {
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND, 0o600); err == nil {
		f.Close()
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, err
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return nil, 0, err
	}
	// The inode of the file actually opened, not of whatever the path names a
	// moment later: a rewrite (filterLogSession) in between would otherwise
	// go unnoticed, and the tailer would follow an unlinked file.
	var ino uint64
	if st, err := f.Stat(); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			ino = sys.Ino
		}
	}
	return f, ino, nil
}

// tailFrom is the tailing loop over a stream openTailAtEOF positioned. It
// owns f and closes it.
func tailFrom(g, p string, isGroup bool, f *os.File, ino uint64) {
	// A closure, not `defer f.Close()`: the loop reopens f when the log is
	// rewritten, and a deferred call would close the first file (already
	// closed by then) and leak the one actually open when the tailer exits.
	defer func() { f.Close() }()
	buf := ""
	// The marker grammar lives in logParser (logparse.go) — shared with
	// readHistory and the parsed JobTail stream. This loop owns only the
	// file-tailing mechanics (inode watching, partial-buffer stream events)
	// and the tailer-specific side effects (bg-task tailing).
	lp := logParser{}
	for {
		// The tailer's CLAIM is its lifetime (audit 2026-09-11 L128). This
		// loop had no exit at all: destroy deletes the claim and the
		// workspace, and the goroutine went on stat()ing a path that no
		// longer exists, forever, holding its open descriptor — so group
		// churn accumulated a goroutine and a file descriptor per group,
		// and a reused name could not start a replacement tailer because
		// (since M104) the claim is what gates one.
		if !tailClaimed(p) {
			emitLogfG("tail", g, "info", "[%s] tailer for %s stopped: the group is gone", g, filepath.Base(p))
			return
		}
		st, err := os.Stat(p)
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		curIno := uint64(0)
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			curIno = sys.Ino
		}
		if curIno != ino {
			// The file was replaced (per-session clear rewrites it via
			// tmp+rename — see filterLogSession). Reopen at EOF: re-reading
			// from offset 0 would re-emit the entire surviving history as
			// live frames to every subscriber. Clients drop the cleared
			// session's lines themselves or refetch via History.
			f.Close()
			f, err = os.Open(p)
			if err != nil {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			_, _ = f.Seek(0, io.SeekEnd)
			ino = curIno
			buf = ""
			// Reset parser state but keep session attribution — the group
			// (and its turn serialization) survives a log rewrite.
			lp = logParser{curSession: lp.curSession}
		} else {
			pos, _ := f.Seek(0, io.SeekCurrent)
			if st.Size() < pos {
				_, _ = f.Seek(0, io.SeekStart)
				buf = ""
				lp = logParser{curSession: lp.curSession}
			}
		}
		data := make([]byte, 64*1024)
		n, _ := f.Read(data)
		if n == 0 {
			// Caught up to EOF: buf and the parser's block state describe
			// the file's true tail, so this is the safe point to deliver
			// queued [[notify]] markers (they're read back and parsed on
			// the next iteration like any other line).
			// Notifications are group-level and flush into the group stream,
			// never into a turn's: the deferral rule (no marker inside an
			// open think/tool_out block) is about the stream being written,
			// and the group stream has no turns in it to be inside of.
			if isGroup {
				tryFlushNotify(g, &lp, buf == "")
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		chunk := string(data[:n])
		i := 0
		for i < len(chunk) {
			j := strings.IndexByte(chunk[i:], '\n')
			if j < 0 {
				buf += chunk[i:]
				if len(buf) > tailMaxPartial {
					// A newline-free stream is not a line; it is a buffer
					// that grows to the 1 GiB file ceiling (audit L5).
					// Keep the tail so a real line that eventually ends
					// still parses.
					//
					// The cut lands on an arbitrary byte, and whatever follows
					// it becomes the START of the line the parser is handed —
					// so a guest that emits one long newline-free line with
					// `[[err]] `, `>>> ` or a block-close marker positioned at
					// the boundary had it read as FRAMING (audit 2026-09-11
					// L22). turnWriter escapes marker-like text only at genuine
					// line starts, and this start is synthetic. The marker of
					// the truncation is also what prevents it: nothing after a
					// non-empty prefix is at position 0 any more, and the
					// operator gets told the line was cut, which is true.
					buf = tailTruncMark + buf[len(buf)-tailMaxPartial/2:]
				}
				break
			}
			buf += chunk[i : i+j]
			for _, ev := range lp.feedLine(buf) {
				if ev.Event == "notification" && !notifyExpected(g, buf) {
					emitLogfG("notify", g, "warn", "[%s] dropped forged [[notify]] marker from guest log stream", g)
					continue
				}
				if ev.Event == "tool_result" {
					// Claude code backgrounds a long Bash and emits a tool_result
					// of the form: "Command running in background with ID: X.
					// Output is being written to: /tmp/.../X.output." We tail
					// that file from the host side so the operator sees the
					// real output as it accumulates, not just the "you will be
					// notified" stub.
					if m := bgTaskRE.FindStringSubmatch(ev.Text); m != nil {
						// Into the same stream as the turn that spawned it, so
						// the [[bg]] lines stay in that conversation.
						go tailBackgroundTask(g, p, lp.curSession, m[1], m[2])
					}
				}
				emit(g, ev)
				if ev.Event == "prompt" {
					promptLogged(g, ev.Session)
				}
			}
			buf = ""
			i += j + 1
		}
		if buf != "" && !strings.HasPrefix(buf, ">") && !strings.HasPrefix(buf, "[ts:") && !strings.HasPrefix(buf, "[[tool]]") && !strings.HasPrefix(buf, "[[tool_out") && !strings.HasPrefix(buf, "[[think") && !strings.HasPrefix(buf, "[[turn") && !strings.HasPrefix(buf, "[[sess") && !strings.HasPrefix(buf, "[[notify") {
			// Only the TAIL of the partial goes on the wire. The retained
			// buffer stays large (tailMaxPartial) because a real line that
			// eventually ends still has to parse — but the EVENT is rebuilt,
			// protobuf-converted, sequenced and fanned out to every subscriber
			// on every read, so emitting the whole cumulative buffer meant
			// megabytes of that work per read (audit M82).
			//
			// Truncating rather than sending a delta, because the frame's
			// semantics are REPLACE: recordEvent keeps one live partial per
			// session and supersedes it, and the TUI assigns rather than
			// appends (streamBuf[key] = ev.Text). A delta would render as a
			// fragment for anyone who joined mid-line. The tail is what a
			// client can display of an unterminated line anyway.
			pev := Event{Event: "stream", Text: tailBytes(buf, tailMaxLiveEvent), Session: lp.curSession}
			if lp.inThinking {
				pev.Event = "thinking_stream"
			} else if lp.inToolOut {
				pev.Event = "tool_result_stream"
			}
			emit(g, pev)
		}
	}
}

// ensureTail starts the group stream's tailer. Slot streams get theirs from
// ensureSlotTail when a turn actually claims that slot — a group that never
// runs concurrent turns only ever uses slot 0, and the other nine cost nothing
// rather than nine polling goroutines each.
func ensureTail(g string) {
	if noGroupTail != nil && noGroupTail(g) {
		return
	}
	startTail(g, groupLogPath(g), true)
}

// noGroupTail is a test seam, nil in the daemon: TestMain uses it to keep a real
// tailer for main from ever starting. A tailer takes queued markers by GROUP and
// writes them under the current ROOT. The daemon sets ROOT only at startup,
// always to the same path, and runs one tailer per path, so there it is always
// the right one. A test binary moves ROOT, and a tailer left over from an
// earlier test then takes the banners of whichever test is running.
var noGroupTail func(g string) bool

// ensureSlotTail starts the tailer for one slot's stream. Idempotent. When it
// returns, the tailer is positioned: anything written to the slot from then on
// is seen, which is what sendNow's [[session]] marker relies on (see
// openTailAtEOF).
func ensureSlotTail(g string, slot int) { startTail(g, slotLogPath(g, slot), false) }

// startTail claims p and starts its tailer, opening the stream before it
// returns. A stream that cannot be opened gives its claim back, so the next
// ensure* retries instead of finding a claim with no tailer behind it.
func startTail(g, p string, isGroup bool) {
	if !markTail(p) {
		return
	}
	f, ino, err := openTailAtEOF(p)
	if err != nil {
		subsLock.Lock()
		delete(tails, p)
		subsLock.Unlock()
		emitLogfG("tail", g, "warn", "[%s] cannot tail %s: %v", g, filepath.Base(p), err)
		return
	}
	go tailFrom(g, p, isGroup, f, ino)
}

// markTail claims a stream for tailing, reporting whether the caller is the
// one that must start it.
// dropGroupTailState releases everything keyed to g's LOG PATHS or to its name
// in the notification machinery, so a later group reusing the name starts
// clean (audit M104).
//
// Three separate leaks, one cause — destroy cleaned up by group name and these
// are not all keyed that way:
//
//   - tail claims are keyed by PATH (markTail), and destroy did
//     `delete(tails, g)` with the bare NAME. So every claim for
//     groupLogPath(g) and the ten slot paths survived, and a recreated group's
//     tailer never started: markTail returned false forever and the group
//     streamed no events at all.
//   - notifyQueue[g] holds undelivered markers that tryFlushNotify appends to
//     whatever groupLogPath(g) names WHEN IT RUNS — the replacement's log.
//   - notifyExpectN[g] is the allowlist that decides whether a [[notify]] line
//     in the log may become a live notification. A stale expectation
//     authorizes a matching marker in the replacement's stream, which is the
//     one thing that allowlist exists to prevent.
func dropGroupTailState(g string) {
	subsLock.Lock()
	delete(tails, groupLogPath(g))
	for _, p := range logPaths(g) {
		delete(tails, p)
	}
	subsLock.Unlock()

	notifyQueueMu.Lock()
	delete(notifyQueue, g)
	notifyQueueMu.Unlock()

	notifyExpectMu.Lock()
	delete(notifyExpectN, g)
	notifyExpectMu.Unlock()
}

// tailClaimed reports whether p is still a registered tail. dropGroupTailState
// removing the entry is how a tailer is told to stop.
func tailClaimed(p string) bool {
	subsLock.Lock()
	defer subsLock.Unlock()
	return tails[p]
}

func markTail(p string) bool {
	subsLock.Lock()
	defer subsLock.Unlock()
	if tails[p] {
		return false
	}
	tails[p] = true
	return true
}

// readHistory parses the group's logs into events, then applies paging:
// drop events with ts >= before (when before > 0), keep the tail `limit`
// (default 1000), and report whether older events were trimmed via
// the second return value. Of each file only the end that the page needs is
// read (readStreamPage).
//
// Every stream is read and merged on ts: concurrent turns write separate
// files, but a client asks for "this group's history" once and filters by
// session itself. Merge is stable, so within a stream the file order always
// survives.
func readHistory(g string, limit int, before float64) ([]Event, bool) {
	return readHistoryCtx(context.Background(), g, limit, before, nil)
}

// readHistoryCtx is readHistory that gives up when the caller has (audit
// 2026-09-11 L39). A group has eleven streams and each is read and parsed
// before paging is applied, so checking between them is where the work
// actually is — and the caller that cancelled is not waiting for any of it.
// Limits are still applied to whatever was read, so a cancelled call returns
// consistent (if partial) data rather than a half-built slice.
//
// With a session the page holds only its events: a page is the newest of what
// it is of, and without this a busy session pushes a quiet one out of it.
func readHistoryCtx(ctx context.Context, g string, limit int, before float64, session *string) ([]Event, bool) {
	// Bounded at BOTH ends (audit 2026-09-11 L56). Only non-positive values
	// were replaced; a client-chosen 2147483647 therefore disabled tail
	// trimming entirely, so the whole parsed result — up to historyTailCap per
	// stream across eleven streams — was copied into protobuf objects and
	// serialised for one request, and repeated calls multiplied it.
	if limit <= 0 {
		limit = 1000
	}
	limit = min(limit, historyLimitMax)
	events := []Event{}
	for _, p := range logPaths(g) {
		if ctx.Err() != nil {
			break
		}
		events = append(events, readStreamPage(g, p, limit, before, session)...)
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Ts < events[j].Ts })
	// Apply paging filter: drop events at or after `before`, then keep the
	// tail `limit`. `more` tells the client whether older events were
	// trimmed so it can decide if back-scroll should fetch again.
	if before > 0 {
		cut := len(events)
		for i, ev := range events {
			if ev.Ts >= before {
				cut = i
				break
			}
		}
		events = events[:cut]
	}
	more := false
	if len(events) > limit {
		more = true
		events = events[len(events)-limit:]
	}
	// ...and by BYTES as well as by count (audit 2026-09-11 L130). The count
	// bounds how many events; nothing bounded how big they are, and each can
	// carry up to eventTextMax of guest-authored body. Eleven streams times
	// historyTailCap is ~44 MiB that one request would marshal, one client
	// would unmarshal, and that client would then keep in its transcript —
	// whose own limits are a line count and a markdown-cache size, neither of
	// which is this. Trimmed from the OLDEST end, like the count, so the page
	// stays the recent one the reader asked for; `more` then tells the client
	// there is older content, which is what it means.
	total := 0
	cut := 0
	for i := len(events) - 1; i >= 0; i-- {
		total += historyEventBytes(events[i])
		if total > historyBytesMax {
			cut = i + 1
			more = true
			break
		}
	}
	if cut > 0 {
		events = events[cut:]
	}
	return events, more
}

// historyBytesMax bounds one History response's payload. Generous next to a
// real transcript page and far below what eleven streams can hold.
const historyBytesMax = 8 << 20

// historyEventBytes is the rough wire cost of one event: the free-text fields,
// which are the only ones that can be large.
func historyEventBytes(ev Event) int {
	return len(ev.Msg) + len(ev.Text) + len(ev.Body) + len(ev.Input) + len(ev.Name) + len(ev.Title) + 64
}

// readStreamHistory parses one stream file. Returns nothing when the file has
// never been written (a group that has never run concurrent turns has no
// log.3).
// historyLimitMax bounds a client-chosen page size. Generous next to what any
// client renders — the TUI pages at a few hundred — and small enough that one
// request cannot ask for every event in eleven streams at once.
const historyLimitMax = 5000

// historyTailCap bounds how much of one stream file readStreamHistory
// reads: the last 4 MiB. History used to os.ReadFile the WHOLE file — the
// parser is stateful from the start, so paging could not shrink the read —
// which made every History call O(total log bytes): a busy group's tens of
// MB of streams were read, split and parsed to return the last screenful,
// on every TUI attach and every scroll-back page. Bounded-tail instead:
// read the cap, then resync the parser at the first [[turn_end]] line — the
// one marker that is always genuine and always top-level (entrypoint.sh
// writes it directly; stream_filter escapes literal occurrences inside
// block bodies) — so a window that opens mid-block can't misparse a block
// body as top-level frames. The boundary turn's fragment before the resync
// is dropped, and post-resync events that never saw a [ts:] marker are
// dropped too instead of taking the file-mtime fallback, which would sort
// the window's OLDEST fragment to the newest position. Scroll-back past the
// cap simply ends (empty page → the client stops paging).
const historyTailCap = 4 << 20

func readStreamHistory(g, p string) []Event {
	f, st := openStream(p)
	if f == nil {
		return nil
	}
	defer f.Close()
	return readStreamTail(g, f, st, historyTailCap, nil).events
}

// openStream opens a stream for History, with its size and time of now; nil
// when there is none.
func openStream(p string) (*os.File, os.FileInfo) {
	f, err := os.Open(p)
	if err != nil {
		return nil, nil
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil
	}
	return f, st
}

// historyFirstRead is how much of a stream's end is read first. A page is
// mostly in there; a few MiB of a log take a hundred times longer to parse.
const historyFirstRead = 256 << 10

// readStreamPage is the events of p that a page of limit events before a time
// (0: the newest) can have, and at least one more if there is one, for "more".
// It reads from the end, and more of it while that holds too few. An event
// counts only when nothing that was left out is newer, which is not so after
// the clock was set back. So the page is always that of all events.
func readStreamPage(g, p string, limit int, before float64, session *string) []Event {
	f, st := openStream(p)
	if f == nil {
		return nil
	}
	defer f.Close()
	first := historyFirstRead
	if st.Size() <= historyTailCap && !startsWithTime(f) {
		first = historyTailCap // its first events get the file's time, the newest
	}
	for n := first; n < historyTailCap && int64(n) < st.Size(); n *= 4 {
		t := readStreamTail(g, f, st, n, session)
		enough := func(since float64) bool {
			fit := 0
			for _, ev := range t.events {
				if ev.Ts >= since && (before <= 0 || ev.Ts < before) {
					fit++
				}
			}
			return fit > limit
		}
		if enough(t.leftOut) && enough(max(t.leftOut, newestTime(f, max(0, st.Size()-historyTailCap), t.start))) {
			return t.events
		}
	}
	return readStreamTail(g, f, st, historyTailCap, session).events
}

// startsWithTime reports whether a stream names a time before its first event.
func startsWithTime(f io.ReaderAt) bool {
	b := make([]byte, 512)
	n, _ := f.ReadAt(b, 0)
	for line := range strings.SplitSeq(string(b[:n]), "\n") {
		if _, ok := parseSessionMarker(line); ok || line == "" {
			continue
		}
		_, ok := parseTSLine(line)
		return ok
	}
	return false
}

// newestTime is the newest time that the lines of f between two offsets name.
// It only looks for them, which costs a small part of parsing.
func newestTime(f io.ReaderAt, from, to int64) (newest float64) {
	const overlap = 64 // more than the start of a line with a time takes
	buf := make([]byte, 1+256<<10)
	buf[0] = '\n'
	for at, keep := from, 1; at < to; {
		n, err := f.ReadAt(buf[keep:min(int64(len(buf)), int64(keep)+to-at)], at)
		at += int64(n)
		b := buf[:keep+n]
		for i := 0; ; i++ {
			j := bytes.IndexByte(b[i:], '[') // much rarer than the line ends
			if j < 0 {
				break
			}
			i += j
			if i == 0 || b[i-1] != '\n' {
				continue
			}
			rest := b[i:]
			num, end := rest, byte(']')
			if bytes.HasPrefix(rest, []byte("[ts:")) {
				num = rest[len("[ts:"):]
			} else if bytes.HasPrefix(rest, notifyLinePrefix) {
				num, end = bytes.TrimLeft(rest[len(notifyLinePrefix):], " "), ' '
			} else {
				continue
			}
			if j := bytes.IndexByte(num[:min(len(num), overlap)], end); j > 0 {
				if ms, err := strconv.ParseInt(string(num[:j]), 10, 64); err == nil {
					newest = max(newest, float64(ms)/1000)
				}
			}
		}
		if err != nil {
			break
		}
		keep = copy(buf, b[max(0, len(b)-overlap):])
	}
	return newest
}

// sessionKey is the name events carry for a session ("" = default).
func sessionKey(s string) string {
	if s == "-" || s == "default" {
		return ""
	}
	return s
}

var turnEndLine = []byte("\n[[turn_end]]\n")

// streamTail is the parsed end of a stream.
type streamTail struct {
	events  []Event
	start   int64   // where in the file parsing began
	leftOut float64 // the newest time of the events after start that are left out
}

// readStreamTail parses the last size bytes of a stream, with a session only
// its events. What a window smaller than historyTailCap gives is exactly the
// end of what historyTailCap gives: events from before the first [[session]]
// and [ts:] markers in it are left out, as only the text before the window
// says whose they are.
func readStreamTail(g string, f io.ReaderAt, st os.FileInfo, size int, session *string) (t streamTail) {
	fallbackTS := float64(st.ModTime().UnixNano()) / 1e9
	b := make([]byte, min(int64(size), st.Size()))
	t.start = st.Size() - int64(len(b))
	truncated := t.start > 0
	n, err := f.ReadAt(b, t.start)
	if err != nil && err != io.EOF {
		return t
	}
	b = b[:n]
	if truncated {
		i := bytes.Index(b, turnEndLine)
		if i < 0 {
			return t // no turn boundary inside the window: nothing safely parseable
		}
		b = b[i+1:]
		t.start += int64(i + 1)
	}
	part := truncated && size < historyTailCap
	want := ""
	if session != nil {
		want = sessionKey(*session)
	}
	// Same grammar as the live tailer (logParser); replay differs only in
	// that it (a) skips blank lines entirely — historical behavior, which
	// also drops them from block bodies, (b) keeps only terminal events
	// (incremental thinking/tool_result frames and begin/turn_end boundaries
	// have no renderable content in a replay), and (c) stamps
	// Group/Historical plus the file-mtime fallback ts on every event.
	lp := logParser{}
	// lastTS is the newest ts seen so far in THIS stream. An event without
	// one inherits it rather than the mtime: file order is time order, so
	// "no later than the next stamped event, no earlier than the last" is
	// the honest bound, whereas the mtime moves with every later append
	// (proxy [[err]] lines written before they carried [ts:] sat between
	// [[notify]] lines and re-sorted to "now" on each notification).
	var lastTS float64
	marked := false // a [[session]] marker was seen
	for len(b) > 0 {
		turn := b
		if session != nil {
			turn = firstTurn(b)
			known := !part || marked || bytes.HasPrefix(turn, sessionMarkerPrefix)
			if name, ts, skip := foreignTurn(turn, lp.curSession, want); skip && known {
				b = b[len(turn):]
				marked = true
				lp.curSession = name
				if ts > 0 {
					lp.pendingTS, lp.hasPending, lastTS = ts, true, max(lastTS, ts)
				}
				continue
			}
		}
		b = b[len(turn):]
		for line := range strings.SplitSeq(string(turn), "\n") {
			if line == "" {
				continue
			}
			if part && !marked && !lp.inThinking && !lp.inToolOut {
				_, marked = parseSessionMarker(line)
			}
			for _, ev := range lp.feedLine(line) {
				switch ev.Event {
				case "thinking", "tool_result", "thinking_begin", "tool_result_begin", "turn_end":
					continue
				}
				if part && ev.Event != "notification" && (!marked || !lp.hasPending) {
					if ev.Ts == 0 { // it gets that of the one before it
						ev.Ts = lastTS
					}
					t.leftOut = max(t.leftOut, ev.Ts)
					continue
				}
				if part && ev.Ts == 0 { // its time is that of one before the window
					t.leftOut = math.Inf(1)
				}
				if truncated && ev.Ts == 0 && lastTS == 0 {
					continue // boundary-turn fragment; mtime-stamping it would missort it
				}
				ev.Group = g
				ev.Historical = true
				if ev.Ts == 0 {
					ev.Ts = lastTS
				}
				if ev.Ts == 0 {
					ev.Ts = fallbackTS
				}
				lastTS = max(lastTS, ev.Ts)
				if session == nil || sessionKey(ev.Session) == want {
					t.events = append(t.events, ev)
				}
			}
		}
	}
	return t
}

// firstTurn is b up to and with its first [[turn_end]] line.
func firstTurn(b []byte) []byte {
	if bytes.HasPrefix(b, turnEndLine[1:]) {
		return b[:len(turnEndLine)-1]
	}
	if i := bytes.Index(b, turnEndLine); i >= 0 {
		return b[:i+len(turnEndLine)]
	}
	return b
}

// foreignTurn reports whether a turn has nothing of the session want, so that
// it need not be parsed: finding out costs a small part of that. name and ts
// (0: none) are the parser's state after it. cur is the session before it. A
// turn with a line that names its own session, or with a second marker, is for
// the parser to judge.
func foreignTurn(turn []byte, cur, want string) (name string, ts float64, skip bool) {
	line := func(at int) string {
		l := turn[at:]
		if i := bytes.IndexByte(l, '\n'); i >= 0 {
			l = l[:i]
		}
		return string(l)
	}
	if bytes.HasPrefix(turn, sessionMarkerPrefix) {
		cur, _ = parseSessionMarker(line(0))
	} else if bytes.HasPrefix(turn, notifyLinePrefix) || bytes.HasPrefix(turn, []byte("[[bg]] ")) {
		return "", 0, false
	}
	if cur == want {
		return "", 0, false
	}
	ts, _ = parseTSLine(line(0))
	for at := 0; ; {
		i := bytes.Index(turn[at:], []byte("\n["))
		if i < 0 {
			return cur, ts, true
		}
		at += i + 1
		switch l := turn[at:]; {
		case bytes.HasPrefix(l, []byte("[ts:")):
			if v, ok := parseTSLine(line(at)); ok {
				ts = v
			}
		case bytes.HasPrefix(l, sessionMarkerPrefix), bytes.HasPrefix(l, notifyLinePrefix), bytes.HasPrefix(l, []byte("[[bg]] ")):
			return "", 0, false
		}
	}
}
