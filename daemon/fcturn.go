package main

// fcturn.go — the host end of the turn stream (vsock 9004, protocol/guest.proto
// TurnFrame). The guest agent sends one connection per turn: TurnOpen{slot},
// the turn's events, TurnEnd. This side serializes them into the slot's log
// file in the [[marker]] text grammar (logparse.go) — the on-disk format is
// unchanged, so History, the tailer, filterLogSession and every reader keep
// working — but the guest no longer writes bytes into that file. Text is
// bytes; markers are frame types; and any text line that would parse as a
// marker is escaped here with the backslash stream_filter.js used to apply,
// so the framing is unforgeable from the guest by construction rather than
// by a nesting rule.

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"koto-protocol/pb"
)

// fcMarkerMaxBody bounds the inline body of a [[tool]] marker. A tool frame
// may be 16 MiB (fcFrameMaxGuest) and became one 16 MiB log LINE, held whole
// by every tailer (audit L5); nothing renders past a few KB of it anyway.
const fcMarkerMaxBody = 64 << 10

// fcMarkerMaxName bounds a tool NAME. Tool names are short identifiers
// ("Bash", "WebFetch"); this is generous by three orders of magnitude and
// exists only so the field cannot be a payload (audit M162).
const fcMarkerMaxName = 256

// fcTurnOpenMax bounds the first frame of a turn stream, which must be a
// TurnOpen: a few bytes today, generous for any field added later.
const fcTurnOpenMax = 4 << 10

// truncateBytes cuts s to at most n bytes on a rune boundary, marking the cut.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…[truncated]"
}

// fcTurnSink serves one turn-stream connection.
func fcTurnSink(g string, c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	// The opening frame is a TurnOpen (one varint slot). It is read with a
	// tiny maximum: nothing about this stream is trusted until its slot is
	// checked against an outstanding turn below, so it must not be able to
	// make the daemon accept a guest-max frame first (audit vuln-guest VG-3).
	first := &pb.TurnFrame{}
	if err := fcReadFrameBounded(br, c, fcTurnOpenMax, first); err != nil {
		return
	}
	open := first.GetOpen()
	if open == nil || open.Slot < 0 || int(open.Slot) >= groupSlots {
		// Writing a turn's frames into the wrong stream would misattribute
		// the turn; drop rather than guess.
		emitLogfG("fc", g, "warn", "[%s] turn stream opened without a valid slot (%v)", g, first.Kind)
		return
	}
	slot := int(open.Slot)
	sess, turn, expected := fcConsumeExpectedTurnBound(g, slot)
	if !expected {
		// The daemon told the guest its slot in MsgReq.Slot; a stream for a
		// slot no turn was handed out on is the guest choosing (audit L4).
		emitLogfG("fc", g, "warn", "[%s] turn stream opened on slot %d with no outstanding turn — refused", g, slot)
		return
	}
	// Guest spans (otel_guest.go): validated, buffered, re-exported under the
	// live turn span when the stream ends. No live turn => dropped.
	gi := newGuestIngest(g, sess, slot)
	defer gi.finish()
	ensureSlotTail(g, slot)
	w := newTurnWriter(g, slotLogPath(g, slot))
	// Writer half (approvals.go): a confirm turn's approval answers go back
	// down this connection. Everything still open when the stream ends —
	// TurnEnd, a guest crash, a read error — is denied (the guest cannot be
	// told any more: write=false), and the writer dies before c.Close().
	rw := newTurnReplyWriter(c)
	rw.turn = turn // approvals on this stream belong to this turn only
	defer func() {
		liveTurnEnd(g, sess, rw)
		rw.close()
		denyApprovals(g, sess, rw, decDeny, "stream-end", false)
	}()
	// Runs after flushHold (defers are LIFO), so held bytes reach OTel too.
	defer w.otelFlush()
	// A stream that dies mid-line may leave a byte or two withheld by text()'s
	// marker-ambiguity hold; they are the guest's output and belong in the
	// transcript whether or not the turn ended cleanly.
	defer w.flushHold()
	for {
		f := &pb.TurnFrame{}
		if err := fcReadFrameBounded(br, c, fcFrameMaxGuest, f); err != nil {
			if err != io.EOF {
				emitLogfG("fc", g, "warn", "[%s] turn stream slot %d: %v", g, slot, err)
			}
			return
		}
		if sp, ok := f.Kind.(*pb.TurnFrame_Span); ok {
			gi.add(sp.Span)
			continue
		}
		if ar, ok := f.Kind.(*pb.TurnFrame_ApprovalRequest); ok {
			openApproval(g, sess, slot, ar.ApprovalRequest, rw, w.p)
			continue
		}
		if ae, ok := f.Kind.(*pb.TurnFrame_ApprovalExpired); ok {
			// The guest denied on its own deadline (or claude cancelled):
			// settle the host's entry as a timeout, nothing to write back.
			if approvalTokenOK(ae.ApprovalExpired) {
				resolveApproval(approvalKey{g, sess, slot, ae.ApprovalExpired}, false, decTimeout, "", "guest-deadline", false)
			}
			continue
		}
		if f.GetLiveReady() {
			// Live goal steering (goal_live.go): only a goal work turn may
			// take notes, whatever the guest claims.
			if goalLiveSession(g, sess) {
				liveTurnReady(g, sess, rw)
			}
			continue
		}
		if u, ok := f.Kind.(*pb.TurnFrame_Usage); ok {
			// One provider call's usage (sessusage.go): this stream's
			// session, from the slot, never the guest's say-so.
			recordSessionUsage(g, sess, u.Usage)
			continue
		}
		if nd, ok := f.Kind.(*pb.TurnFrame_NoteDelivered); ok {
			liveNoteDelivered(g, sess, nd.NoteDelivered)
			continue
		}
		if f.GetTurnEnd() {
			// No note may chase a turn that is over (it rides the next
			// iteration's prompt instead).
			liveTurnEnd(g, sess, rw)
			// Export before [[turn_end]] lets sendNow close the host turn span.
			gi.finish()
			// Nothing may stay pending past the turn: deny (and log) before
			// [[turn_end]] so the decision lands inside the turn's block.
			denyApprovals(g, sess, rw, decDeny, "turn-end", false)
		}
		if !w.frame(f) {
			if w.failed {
				// The transcript sink is refusing writes, so this turn's
				// [[turn_end]] can never reach the tailer and sendNow would
				// park on it for the full turnWaitTimeout — 25 minutes during
				// which every message queued behind it waits too. Wake exactly
				// the conversation this slot was issued for: the fault is this
				// stream's (its ceiling, its file), not the group's.
				emitLogfG("fc", g, "error",
					"[%s] turn stream slot %d abandoned: the transcript is unwritable, so this turn cannot complete", g, slot)
				failInflightTurn(g, sess)
			}
			return
		}
	}
}

// turnWriter renders TurnFrames as marker text. It enforces the line rules the
// grammar needs: markers must start a line, and a text line that begins like
// a marker must not be one.
//
// It does NOT remember whether the line is open. That used to be a field set
// after every write, and it went stale whenever another writer of the same
// stream — the [[bg]] tailer, the next turn's header — appended a whole line:
// the file was at a line start while the writer still believed it was mid-line,
// so the guest's next line skipped the escape and could forge [[session]],
// ">>> " prompts and [[turn_end]] (fuzz 2026-10-09 F1). The line state is read
// from the file's last byte under the stream's write lock instead (write()).
type turnWriter struct {
	g, p    string
	stamped bool // [ts:] written for this turn
	ended   bool
	// failed is set by write() when the sink refuses an append — the ceiling
	// reached, the file unwritable, the disk full (audit 2026-09-11 L81). It
	// used to be only logged, so frame()'s documented "or the sink is refusing
	// writes" was never true: every later guest frame was still decoded,
	// formatted, rate-accounted and handed to a sink that would reject it.
	failed bool
	// hold carries the first few bytes of a logical line when they are still
	// an AMBIGUOUS marker prefix — "[", "[t", ">>", and so on. See text().
	hold []byte
	// ob line-buffers what was written for the OTel log bridge: the sink
	// appends fragments (text chunks end mid-line), the bridge wants one
	// record per line. Bounded by otelLineMax; unused when export is off.
	ob []byte
}

func newTurnWriter(g, p string) *turnWriter {
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	return &turnWriter{g: g, p: p}
}

// frame renders one frame. Returns false once the turn has ended (or the
// sink is refusing writes) so the caller can close the connection.
func (w *turnWriter) frame(f *pb.TurnFrame) bool {
	if w.ended || w.failed {
		return false
	}
	switch k := f.Kind.(type) {
	case *pb.TurnFrame_Text:
		w.stamp()
		w.text(k.Text)
	case *pb.TurnFrame_ThinkBegin:
		w.stamp()
		w.marker("[[think_begin]]")
	case *pb.TurnFrame_ThinkEnd:
		w.marker(fmt.Sprintf("[[think_end]] %d", k.ThinkEnd))
	case *pb.TurnFrame_Tool:
		w.stamp()
		// Bounded like the input beside it (audit M162). Fields() already
		// makes the name one token, so a whitespace-free megabyte was one
		// token — the guest chooses this string and the marker line carries it
		// whole into the transcript, the replay ring and every client.
		name := strings.Fields(flattenInline(k.Tool.Name))
		n := "tool"
		if len(name) > 0 {
			n = truncateBytes(name[0], fcMarkerMaxName)
		}
		in := truncateBytes(flattenInline(k.Tool.Input), fcMarkerMaxBody)
		if in == "" {
			in = "{}"
		}
		w.marker("[[tool]] " + n + " " + in)
	case *pb.TurnFrame_ToolOutBegin:
		w.stamp()
		w.marker("[[tool_out_begin]]")
	case *pb.TurnFrame_ToolOutEnd:
		w.marker(fmt.Sprintf("[[tool_out_end]] %d", k.ToolOutEnd))
	case *pb.TurnFrame_Err:
		// Same bound as the tool body: an error string is guest-authored too,
		// and this one had no cap at all (audit M162).
		w.marker("[[err]] " + truncateBytes(flattenInline(k.Err), fcMarkerMaxBody))
	case *pb.TurnFrame_TurnEnd:
		w.marker("[[turn_end]]")
		w.ended = true
		return false
	case *pb.TurnFrame_Open:
		// A second open is a guest bug; ignore rather than restart the state.
	}
	return true
}

// stamp writes the turn's [ts:] once, before its first content — the
// response block's own timestamp (stream_filter.js's stampOnce), distinct
// from the prompt's, which sendNow wrote.
func (w *turnWriter) stamp() {
	if w.stamped {
		return
	}
	w.stamped = true
	w.marker(fmt.Sprintf("[ts:%d]", time.Now().UnixMilli()))
}

func (w *turnWriter) marker(line string) {
	w.flushHold()
	w.write(len(line)+2, func(mid, known bool) []byte {
		b := make([]byte, 0, len(line)+2)
		if mid || !known {
			b = append(b, '\n')
		}
		b = append(b, line...)
		return append(b, '\n')
	})
}

// text writes body bytes, escaping every line start that would parse as a
// marker (`[[`, `[ts:`, `>>> `).
//
// The check is on the LOGICAL line, not on the frame. It used to look at the
// frame's own first bytes and skip the check whenever the previous frame had
// left the line open — so a guest that sent "[" in one Text frame and
// "[turn_end]]\n" in the next assembled an authentic-looking marker on disk
// that no frame ever contained (audit M21). Completing a turn early releases
// the slot while the real stream is still running, and the same trick forges
// [ts:], [[tool]], [[notify]] and the rest.
//
// The fix withholds the first bytes of a line while they are still an
// ambiguous prefix of a marker ("[", "[t", ">>"). That is at most three bytes
// and only at a line start, so streaming is not delayed in any way an operator
// could see — the alternative, buffering to the next newline, would stall a
// whole paragraph of streamed prose. Anything that resolves the ambiguity (a
// fourth byte, a newline, the end of the turn) releases the hold at once.
func (w *turnWriter) text(b []byte) {
	if len(b) == 0 {
		return
	}
	if len(w.hold) > 0 {
		b = append(append([]byte(nil), w.hold...), b...)
		w.hold = nil
	}
	w.write(len(b), func(mid, known bool) []byte {
		var out []byte
		// An unreadable tail is treated as a line start: escaping a line that
		// was really a continuation costs one stray backslash, skipping the
		// escape on a real line start forges a marker.
		atStart := !mid || !known
		for len(b) > 0 {
			if atStart {
				// Decide the line start, or hold for more bytes.
				n := len(b)
				if n > markerPrefixMax {
					n = markerPrefixMax
				}
				head := b[:n]
				if markerAmbiguous(head) && !bytes.ContainsRune(head, '\n') {
					w.hold = append([]byte(nil), b...)
					break
				}
				if markerLike(head) {
					out = append(out, '\\')
				}
				atStart = false
			}
			i := bytes.IndexByte(b, '\n')
			if i < 0 {
				out = append(out, b...)
				b = nil
				break
			}
			out = append(out, b[:i+1]...)
			b = b[i+1:]
			atStart = true
		}
		return out
	})
}

// markerPrefixes are the three line starts the grammar reserves. markerLike
// answers "this line IS one"; markerAmbiguous answers "this could still become
// one once more bytes arrive".
var markerPrefixes = []string{"[[", "[ts:", ">>> "}

// markerPrefixMax is the longest of them — the most bytes text() ever holds.
const markerPrefixMax = 4

func markerLike(line []byte) bool {
	s := string(line)
	for _, p := range markerPrefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// markerAmbiguous reports whether head is a PROPER prefix of some marker
// prefix — too short to decide, so text() must wait for more bytes.
func markerAmbiguous(head []byte) bool {
	s := string(head)
	if s == "" {
		return true
	}
	for _, p := range markerPrefixes {
		if len(s) < len(p) && strings.HasPrefix(p, s) {
			return true
		}
	}
	return false
}

// flushHold writes any withheld line start verbatim. Called when the turn
// ends or a structural marker interrupts the text, both of which resolve the
// ambiguity: no further text bytes are coming for that line.
func (w *turnWriter) flushHold() {
	if len(w.hold) == 0 {
		return
	}
	b := w.hold
	w.hold = nil
	if markerLike(b) {
		b = append([]byte{'\\'}, b...)
	}
	// Held bytes contain no newline (text() holds at most three, at a line
	// start), so the stream is mid-line after this — which the next marker()
	// reads back from the file and opens a fresh line for.
	w.write(len(b), func(bool, bool) []byte { return b })
}

// write appends render's bytes under the stream's write lock. render is told
// whether the file ends mid-line RIGHT NOW (logEndsMidline), so the escape and
// fresh-line decisions are made against what is actually on disk, atomically
// with the append — no other writer can land between the read and the write.
// size is the rate-limiter estimate; render may add a few bytes to it.
func (w *turnWriter) write(size int, render func(mid, known bool) []byte) {
	if w.failed {
		return
	}
	if d := fcLogSinkWait(w.g, size); d > 0 {
		time.Sleep(d)
	}
	mu := logWriteLock(w.p)
	mu.Lock()
	var err error
	if b := render(logEndsMidline(w.p)); len(b) > 0 {
		err = logSinkAppend(w.p, b)
		if err == nil {
			w.otelLine(b)
		}
	}
	mu.Unlock()
	if err != nil {
		w.failed = true
		emitLogfG("fc", w.g, "error", "[%s] turn log append: %v", w.g, err)
	}
}

// otelLineMax bounds the OTel bridge's partial-line buffer; a longer line is
// exported in pieces rather than held without limit.
const otelLineMax = 16 << 10

// otelLine feeds written transcript bytes to the OTel log bridge, one record
// per complete line (otelLogStream). A no-op when export is off.
func (w *turnWriter) otelLine(b []byte) {
	if !otelOn() {
		return
	}
	w.ob = append(w.ob, b...)
	if i := bytes.LastIndexByte(w.ob, '\n'); i >= 0 {
		otelLogStream(w.p, w.ob[:i+1])
		w.ob = append(w.ob[:0], w.ob[i+1:]...)
	}
	if len(w.ob) >= otelLineMax {
		w.otelFlush()
	}
}

// otelFlush exports a trailing partial line.
func (w *turnWriter) otelFlush() {
	if len(w.ob) > 0 {
		otelLogStream(w.p, w.ob)
		w.ob = nil
	}
}
