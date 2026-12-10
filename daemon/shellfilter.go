package main

// shellfilter.go — the containment for `koto ctl shell`.
//
// The TUI renders guest pty bytes through a terminal EMULATOR: they become a
// screen grid and only safe cell content reaches the operator's terminal (see
// tui/shell_view.go and vt_scrub.go). The CLI attach has no emulator — it puts
// the terminal in raw mode and relays bytes straight to os.Stdout, because
// that is what makes vim, tmux and colours work — so until now a process in
// the guest could drive the operator's terminal directly (audit M86).
//
// Blanket sanitization is the wrong fix here: strip CSI and the attach stops
// being a terminal. What this does instead is remove the sequence classes that
// are never needed to DRAW and are the ones that do harm:
//
//   - OSC (ESC ]) — clipboard writes (OSC 52), window/icon title, hyperlinks.
//   - DCS/APC/PM/SOS (ESC P / ESC _ / ESC ^ / ESC X) — device control strings.
//   - CSI QUERIES: Device Status Report (...n) and Device Attributes (...c).
//     These make the operator's terminal WRITE A REPLY back into the pty, i.e.
//     inject attacker-chosen bytes into the guest's stdin.
//
// Everything else passes: text, C0, and CSI for cursor movement, modes,
// scrolling regions and SGR. So an editor still works and a hostile guest
// cannot reach past the screen.
//
// Stateful, because a chunk boundary can fall anywhere inside a sequence — the
// filter is fed whatever the vsock relay happens to deliver.

type shellFilter struct {
	state shellFilterState
	// csi accumulates a CSI sequence's parameter/intermediate bytes so the
	// final byte can be judged against the whole thing. Bounded: a sequence
	// longer than this is malformed and is dropped wholesale.
	csi []byte
	// escSeen is set inside a string sequence when an ESC arrives, so the
	// ST terminator (ESC \) is recognized across it.
	escSeen bool
	// UTF-8 tracking. The C1 introducers (0x90, 0x98, 0x9b, 0x9d-0x9f) and
	// ST (0x9c) are also ordinary UTF-8 CONTINUATION bytes: '❯' is E2 9D AF,
	// every emoji starts F0 9F. Judging raw bytes made the prompt glyph of
	// Claude Code (and pi) open a fake OSC that swallowed all later output
	// until a stray BEL, so the attach looked dead. utf8Need counts the
	// continuation bytes still owed by the current character; those are
	// text. c2Held holds a 0xC2 lead back one byte, because C2 80..C2 9F is
	// the UTF-8 encoding of a C1 control, which a UTF-8 terminal does act on.
	utf8Need int
	c2Held   bool
}

type shellFilterState int

const (
	sfText    shellFilterState = iota // ordinary output
	sfEsc                             // just saw ESC
	sfCSI                             // inside ESC [ ...
	sfString                          // inside OSC/DCS/APC/PM/SOS, dropping to ST/BEL
	sfCSIDrop                         // inside a CSI being dropped (a query)
)

// shellFilterMaxCSI bounds the buffered CSI sequence.
const shellFilterMaxCSI = 64

// filter returns the bytes safe to write to the operator's terminal.
func (f *shellFilter) filter(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for _, b := range in {
		switch f.state {
		case sfText:
			if f.c2Held {
				f.c2Held = false
				switch {
				case b >= 0x80 && b <= 0x9f:
					// U+0080..U+009F: a C1 control, judged below as one.
					if f.c1(b) {
						continue
					}
					out = append(out, 0xc2, b)
					continue
				case b >= 0xa0 && b <= 0xbf:
					out = append(out, 0xc2, b)
					continue
				}
				out = append(out, 0xc2) // invalid; let the terminal show it
			}
			if f.utf8Need > 0 {
				if b >= 0x80 && b <= 0xbf {
					f.utf8Need--
					out = append(out, b)
					continue
				}
				f.utf8Need = 0 // truncated character; judge b on its own
			}
			switch {
			case b == 0x1b:
				f.state = sfEsc
				continue
			case b == 0xc2:
				f.c2Held = true
				continue
			case b >= 0xc3 && b <= 0xdf:
				f.utf8Need = 1
			case b >= 0xe0 && b <= 0xef:
				f.utf8Need = 2
			case b >= 0xf0 && b <= 0xf4:
				f.utf8Need = 3
			case f.c1(b):
				// A bare C1 byte (invalid UTF-8): some terminals still act on it.
				continue
			}
			out = append(out, b)

		case sfEsc:
			switch b {
			case '[':
				f.state, f.csi = sfCSI, f.csi[:0]
			case ']', 'P', '_', '^', 'X':
				f.state, f.escSeen = sfString, false
			case 0x1b:
				// ESC ESC — stay here rather than emitting a stray ESC.
			default:
				// A two-byte escape (ESC =, ESC >, ESC M, charset selects…).
				// These are drawing/mode controls; pass them through.
				out = append(out, 0x1b, b)
				f.state = sfText
			}

		case sfCSI, sfCSIDrop:
			if len(f.csi) < shellFilterMaxCSI {
				f.csi = append(f.csi, b)
			} else {
				f.state = sfCSIDrop
			}
			// A CSI ends at a byte in 0x40..0x7e.
			if b >= 0x40 && b <= 0x7e {
				drop := f.state == sfCSIDrop || b == 'n' || b == 'c'
				if !drop {
					out = append(out, 0x1b, '[')
					out = append(out, f.csi...)
				}
				f.state, f.csi = sfText, f.csi[:0]
			}

		case sfString:
			// Terminated by BEL, or by ST (ESC \, C2 9C, or a bare 0x9c that
			// is not the continuation byte of a UTF-8 character).
			switch {
			case b == 0x07:
				f.state = sfText
			case b == 0x9c && (f.utf8Need == 0 || f.c2Held):
				f.state = sfText
			case f.escSeen && b == '\\':
				f.state = sfText
			}
			f.c2Held = b == 0xc2
			switch {
			case f.state == sfText:
				f.utf8Need = 0
			case b >= 0x80 && b <= 0xbf && f.utf8Need > 0:
				f.utf8Need--
			case b >= 0xc2 && b <= 0xdf:
				f.utf8Need = 1
			case b >= 0xe0 && b <= 0xef:
				f.utf8Need = 2
			case b >= 0xf0 && b <= 0xf4:
				f.utf8Need = 3
			default:
				f.utf8Need = 0
			}
			f.escSeen = b == 0x1b
		}
	}
	return out
}

// c1 handles a C1 control byte (bare, or the second byte of C2 8x/9x) in
// text: the introducers 0x9b CSI, 0x9d OSC, 0x90 DCS, 0x9e PM, 0x9f APC and
// 0x98 SOS start the same handling as their ESC forms. It reports whether
// the byte was consumed.
func (f *shellFilter) c1(b byte) bool {
	switch b {
	case 0x9b:
		f.state, f.csi = sfCSI, f.csi[:0]
		return true
	case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
		f.state, f.escSeen, f.utf8Need, f.c2Held = sfString, false, 0, false
		return true
	}
	return false
}
