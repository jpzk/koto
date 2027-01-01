package shell

// term.go is the shared terminal: the tmux session of the selected chat
// session in its group's VM, the one koto-tui's /shell and the group's own
// agent ($KOTO_SHELL_SESSION) attach to. The pty's bytes go through a
// terminal emulator (charmbracelet/x/vt) and only its cell grid is drawn,
// so whatever the guest writes stays inside this pane.
//
// Every byte for the pty, typed or the emulator's own replies to the
// guest's queries, goes through the emulator's input pipe, which one
// goroutine drains to the backend, so they reach the guest in order. The
// emulator itself is touched on the UI thread only.

import (
	"context"
	"image/color"
	"math"
	"strconv"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"
	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const (
	termFontSize = 13
	termPad      = 6 // DIPs around the grid
)

var (
	termBg = colTermBg
	termFg = colTermFg
)

// termPane is one attached (or attaching, or ended) shared terminal.
type termPane struct {
	ref    Ref
	tmux   string
	sh     backend.Shell // nil while attaching and once it failed
	emu    *vt.Emulator
	cols   int
	rows   int
	status string // "" while live: else attaching / why it ended
	ended  bool
	cancel context.CancelFunc
	cw, ch float32 // cell size in DIPs, measured as drawn
	// skipText drops the text of a key the key event already sent (the
	// browser types "a" after the Alt+A or Ctrl+A it sent as a sequence).
	skipText bool
}

// CanShell reports whether the backend has the shared terminal.
func (a *App) CanShell() bool {
	if off, ok := a.be.(interface{ ShellOff() bool }); ok && off.ShellOff() {
		return false
	}
	_, ok := a.be.(backend.ShellBackend)
	return ok
}

// ShellOpen reports whether the terminal pane shows beside the chat.
func (a *App) ShellOpen() bool { return a.termOpen }

// ToggleShell opens the selected session's terminal beside its chat,
// or closes it (detaching: the tmux session lives on in the VM).
func (a *App) ToggleShell() {
	if a.termOpen {
		a.termOpen = false
		a.detachShell()
		return
	}
	if !a.hasSel || !a.CanShell() {
		return
	}
	a.termOpen = true
}

// ReattachShell drops an ended terminal; the next frame attaches again.
func (a *App) ReattachShell() { a.detachShell() }

// TermText is the terminal's screen as text, for tests and the e2e driver.
func (a *App) TermText() string {
	if a.term == nil {
		return ""
	}
	return a.term.emu.String()
}

// TermStatus is "" while the terminal is live, else what it is doing or
// why it ended.
func (a *App) TermStatus() string {
	if a.term == nil {
		return "closed"
	}
	return a.term.status
}

func (a *App) detachShell() {
	t := a.term
	a.term = nil
	if t == nil {
		return
	}
	t.cancel()
	if t.sh != nil {
		_ = t.sh.Close()
	}
	_ = t.emu.Close()
}

// attachShell opens the selected session's terminal at cols x rows.
func (a *App) attachShell(cols, rows int) {
	sb, ok := a.be.(backend.ShellBackend)
	if !ok || !a.hasSel {
		return
	}
	a.detachShell()
	ref := a.selected
	ctx, cancel := context.WithCancel(a.ctx)
	t := &termPane{ref: ref, tmux: backend.TmuxSession(ref.Session), emu: vt.NewEmulator(cols, rows),
		cols: cols, rows: rows, status: "attaching…", cancel: cancel}
	t.emu.SetDefaultForegroundColor(color.RGBA{termFg.R, termFg.G, termFg.B, 255})
	t.emu.SetDefaultBackgroundColor(color.RGBA{termBg.R, termBg.G, termBg.B, 255})
	a.term = t
	go func() {
		sh, err := sb.Shell(ctx, ref.Group, t.tmux, cols, rows)
		if err != nil {
			a.post(func() {
				if a.term == t {
					t.ended, t.status = true, "attach failed: "+err.Error()
				}
			})
			return
		}
		live := make(chan bool, 1)
		a.post(func() {
			if a.term != t {
				live <- false
				return
			}
			t.sh, t.status = sh, ""
			live <- true
		})
		if !<-live {
			_ = sh.Close()
			return
		}
		go drainTerm(t.emu, sh)
		for o := range sh.Out() {
			a.post(func() {
				if a.term != t {
					return
				}
				if o.End {
					t.ended, t.status = true, "detached"
					if o.Err != "" {
						t.status = "ended: " + o.Err
					}
					_ = t.emu.Close()
					return
				}
				_, _ = t.emu.Write(o.Data)
			})
		}
	}()
}

// drainTerm relays the emulator's input pipe (keys, pastes, its replies
// to the guest's queries) to the pty until the emulator closes. A writer
// goroutine sends, so the pipe never waits on the network.
func drainTerm(emu *vt.Emulator, sh backend.Shell) {
	q := make(chan []byte, 256)
	go func() {
		for b := range q {
			_ = sh.Write(b)
		}
	}()
	defer close(q)
	buf := make([]byte, 4096)
	for {
		n, err := emu.Read(buf)
		if n > 0 {
			q <- append([]byte(nil), buf[:n]...)
		}
		if err != nil {
			return
		}
	}
}

// fit attaches or resizes the terminal to the grid the pane's box holds.
// Called while painting, so it only posts the change.
func (a *App) fit(t *termPane, cw, ch float32, r ui.Rect) {
	cols := int((r.W - 2*termPad) / cw)
	rows := int((r.H - 2*termPad) / ch)
	cols, rows = max(cols, 2), max(rows, 1)
	ref := a.selected
	switch {
	case t == nil || t.ref != ref:
		if !a.termAttachPending {
			a.termAttachPending = true
			a.post(func() {
				a.termAttachPending = false
				if a.termOpen && a.hasSel && (a.term == nil || a.term.ref != a.selected) {
					a.attachShell(cols, rows)
				}
			})
		}
	case t.sh != nil && !t.ended && (cols != t.cols || rows != t.rows):
		a.post(func() {
			if a.term != t || (cols == t.cols && rows == t.rows) {
				return
			}
			t.cols, t.rows = cols, rows
			t.emu.Resize(cols, rows)
			_ = t.sh.Resize(cols, rows)
		})
	}
}

// termView is the terminal pane: a status row and the grid.
func (a *App) termView(c *ui.Context, touch bool) {
	t := a.term
	th := c.Theme()
	status := "attaching…"
	if t != nil {
		status = t.tmux
		if t.status != "" {
			status += " | " + t.status
		}
	}
	var hmin float32
	if touch {
		hmin = TouchTarget
	}
	ui.Row(c).PaddingX(12).PaddingY(4).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, status).FontSize(txtS).Font(mono).TextColor(th.TextMuted).NoWrap().Grow(1).Shrink(1)
		if t != nil && t.ended && ui.Button(c.Key("term/reattach"), "Reattach").Label("Reattach").MinHeight(hmin).MinWidth(hmin).Clicked() {
			a.ReattachShell()
		}
		if touch && t != nil && t.sh != nil && !t.ended {
			for _, k := range touchKeys {
				if ui.Button(c.Key("term/k/"+k.label), k.label).Label(k.label).MinHeight(hmin).MinWidth(hmin).Clicked() {
					t.emu.SendText(k.seq)
				}
			}
		}
	})
	e := ui.Box(c.Key("term")).Grow(1).Background(termBg).Focusable().FocusRing(false).Clip().Label("Terminal").Cursor(ui.CursorText)
	e.HandleInput(func(ev ui.InputEvent) bool { return a.termInput(c, ev) })
	if t != nil && t.cw > 0 {
		pos := t.emu.CursorPosition()
		e.TextCaret(ui.Rect{X: termPad + float32(pos.X)*t.cw, Y: termPad + float32(pos.Y)*t.ch, W: t.cw, H: t.ch})
	} else {
		e.TextCaret(ui.Rect{X: termPad, Y: termPad, W: 1, H: termFontSize})
	}
	e.Draw(func(p *ui.Painter, r ui.Rect) { a.paintTerm(p, r) })
	if a.termFocus {
		a.termFocus = false
		e.Focus()
	}
}

// touchKeys are the keys a phone keyboard lacks.
var touchKeys = []struct{ label, seq string }{
	{"Esc", "\x1b"}, {"Tab", "\t"}, {"^C", "\x03"}, {"^D", "\x04"},
	{"↑", "\x1b[A"}, {"↓", "\x1b[B"},
}

// paintTerm draws the grid: per row, runs of cells of one style, each run
// placed at its first cell's column so fallback glyphs cannot drift it.
func (a *App) paintTerm(p *ui.Painter, r ui.Rect) {
	p.Fill(r, termBg, 0)
	w, h := p.MeasureText(0, ui.Span{Text: "MMMMMMMMMM", Font: mono, Size: termFontSize})
	cw, ch := w/10, float32(math.Ceil(float64(h)))
	if cw <= 0 || ch <= 0 {
		return
	}
	t := a.term
	a.fit(t, cw, ch, r)
	if t == nil {
		return
	}
	t.cw, t.ch = cw, ch
	ox, oy := r.X+termPad, r.Y+termPad
	cols, rows := t.emu.Width(), t.emu.Height()
	for y := 0; y < rows; y++ {
		var run strings.Builder
		start, runW := 0, 0
		var st uv.Style
		flush := func() {
			if runW == 0 {
				return
			}
			fg, bg, sp := termStyle(st)
			x := ox + float32(start)*cw
			if bg != termBg {
				p.Fill(ui.Rect{X: x, Y: oy + float32(y)*ch, W: float32(runW) * cw, H: ch}, bg, 0)
			}
			if s := run.String(); strings.TrimRight(s, " ") != "" {
				sp.Text, sp.Color = s, fg
				p.RichText(x, oy+float32(y)*ch, 0, sp)
			}
			run.Reset()
			runW = 0
		}
		for x := 0; x < cols; {
			cell := t.emu.CellAt(x, y)
			content, cwid, cst := " ", 1, uv.Style{}
			if cell != nil {
				cst = cell.Style
				if cell.Content != "" {
					content, cwid = cell.Content, max(cell.Width, 1)
				}
			}
			if runW > 0 && (!cst.Equal(&st) || cwid != 1) {
				flush()
			}
			if runW == 0 {
				start, st = x, cst
			}
			run.WriteString(content)
			runW += cwid
			if cwid != 1 {
				flush()
			}
			x += cwid
		}
		flush()
	}
	if !t.ended && t.sh != nil && !t.emu.CursorHidden() {
		pos := t.emu.CursorPosition()
		cur := ui.Rect{X: ox + float32(pos.X)*cw, Y: oy + float32(pos.Y)*ch, W: cw, H: ch}
		p.Fill(cur, ui.RGBA(216, 222, 233, 0.55), 0)
	}
}

// termStyle maps a cell's style to colors and a span (weight, slant,
// underline, strike).
func termStyle(s uv.Style) (fg, bg ui.Color, sp ui.Span) {
	fg, bg = termFg, termBg
	if s.Fg != nil {
		fg = uiColor(s.Fg)
	}
	if s.Bg != nil {
		bg = uiColor(s.Bg)
	}
	if s.Attrs&uv.AttrReverse != 0 {
		fg, bg = bg, fg
	}
	if s.Attrs&uv.AttrFaint != 0 {
		fg.A = 150
	}
	if s.Attrs&uv.AttrConceal != 0 {
		fg = bg
	}
	sp = ui.Span{Font: mono, Size: termFontSize, Italic: s.Attrs&uv.AttrItalic != 0,
		Underline: s.Underline != uv.UnderlineNone, Strikethrough: s.Attrs&uv.AttrStrikethrough != 0}
	if s.Attrs&uv.AttrBold != 0 {
		sp.Weight = 700
	}
	return fg, bg, sp
}

func uiColor(c color.Color) ui.Color {
	r, g, b, _ := c.RGBA()
	return ui.RGB(uint8(r>>8), uint8(g>>8), uint8(b>>8))
}

// termInput takes the focused terminal's keys and text.
func (a *App) termInput(c *ui.Context, ev ui.InputEvent) bool {
	t := a.term
	if t == nil || t.sh == nil || t.ended {
		return false
	}
	switch ev.Kind {
	case ui.InputPointerDown:
		a.termFocus = true
		return false
	case ui.InputKeyDown:
		seq, key, took := termKey(ev)
		switch {
		case key != 0:
			// Unmodified: the emulator knows application cursor mode.
			t.emu.SendKey(uv.KeyPressEvent{Code: key})
			t.skipText = false
		case seq != "":
			t.emu.SendText(seq)
			// A sequence for a key that types text (Ctrl/Alt + letter):
			// drop the text the browser types after it.
			t.skipText = keyRune(ev.Key) != 0 || ev.Key == ui.KeySpace
		case took:
			t.skipText = false // its text comes next
		}
		return took
	case ui.InputText:
		if t.skipText {
			t.skipText = false
			return true
		}
		// Enter, Tab and Backspace went as keys; a platform that also
		// types them as text must not send them twice.
		if s := strings.TrimLeft(ev.Text, "\r\n\t\b\x7f"); s != "" {
			t.emu.SendText(s)
		}
		return true
	case ui.InputCommand:
		if ev.Text == "paste" {
			if s := c.Services().ReadClipboard(); s != "" {
				t.emu.Paste(s)
			}
			return true
		}
	}
	return false
}

// termKey is what a key sends to the pty: a sequence, or "" with took
// for a key whose text comes next as InputText. took false leaves the key
// to the app: Super (Cmd) shortcuts, Ctrl + - 0 zoom, Ctrl+Shift+V paste.
func termKey(ev ui.InputEvent) (seq string, key rune, took bool) {
	m := ev.Mods
	if m&ui.Super != 0 {
		return "", 0, false
	}
	ctrl, alt, shift := m&ui.Ctrl != 0, m&ui.Alt != 0, m&ui.Shift != 0
	if ctrl && !alt && (ev.Key == ui.KeyEqual || ev.Key == ui.KeyMinus || ev.Key == ui.Key0) {
		return "", 0, false
	}
	if ctrl && shift && (ev.Key == ui.KeyV || ev.Key == ui.KeyC) {
		return "", 0, false
	}
	esc := ""
	if alt {
		esc = "\x1b"
	}
	if code, ok := termSpecial[ev.Key]; ok {
		mod := 0
		if shift {
			mod |= 1
		}
		if alt {
			mod |= 2
		}
		if ctrl {
			mod |= 4
		}
		switch {
		case ev.Key == ui.KeyTab && shift:
			return "\x1b[Z", 0, true
		case ev.Key == ui.KeyBackspace && ctrl:
			return esc + "\x08", 0, true
		case code.csi == "":
			return esc + code.plain, 0, true
		case mod == 0:
			// Unmodified: the emulator knows application cursor mode.
			return "", code.uv, true
		default:
			return termModEncode(code.csi, mod), 0, true
		}
	}
	if ctrl {
		if b, ok := ctrlByte(ev.Key, shift); ok {
			return esc + string(b), 0, true
		}
		return "", 0, false
	}
	if alt {
		if r := keyRune(ev.Key); r != 0 {
			if shift {
				r = shiftRune(r)
			}
			return esc + string(r), 0, true
		}
	}
	return "", 0, keyRune(ev.Key) != 0 || ev.Key == ui.KeySpace
}

type special struct {
	plain string // keys without CSI form (Enter, Esc, Tab, Backspace)
	csi   string // base CSI/SS3 sequence; modifiers go in as ;N
	uv    rune   // the emulator's key, for the unmodified form
}

var termSpecial = map[ui.Key]special{
	ui.KeyEnter: {plain: "\r"}, ui.KeyEscape: {plain: "\x1b"}, ui.KeyTab: {plain: "\t"}, ui.KeyBackspace: {plain: "\x7f"},
	ui.KeyUp: {csi: "\x1b[A", uv: uv.KeyUp}, ui.KeyDown: {csi: "\x1b[B", uv: uv.KeyDown},
	ui.KeyRight: {csi: "\x1b[C", uv: uv.KeyRight}, ui.KeyLeft: {csi: "\x1b[D", uv: uv.KeyLeft},
	ui.KeyHome: {csi: "\x1b[H", uv: uv.KeyHome}, ui.KeyEnd: {csi: "\x1b[F", uv: uv.KeyEnd},
	ui.KeyPageUp: {csi: "\x1b[5~", uv: uv.KeyPgUp}, ui.KeyPageDown: {csi: "\x1b[6~", uv: uv.KeyPgDown},
	ui.KeyInsert: {csi: "\x1b[2~", uv: uv.KeyInsert}, ui.KeyDelete: {csi: "\x1b[3~", uv: uv.KeyDelete},
}

func init() {
	fn := []string{"\x1bOP", "\x1bOQ", "\x1bOR", "\x1bOS", "\x1b[15~", "\x1b[17~", "\x1b[18~", "\x1b[19~", "\x1b[20~", "\x1b[21~", "\x1b[23~", "\x1b[24~"}
	for i, s := range fn {
		termSpecial[ui.KeyF1+ui.Key(i)] = special{csi: s, uv: uv.KeyF1 + rune(i)}
	}
}

// termModEncode puts xterm modifier bits into a CSI/SS3 key: ESC[A ->
// ESC[1;5A, ESC[5~ -> ESC[5;5~, ESC O P -> ESC[1;5P.
func termModEncode(seq string, mod int) string {
	params, final := seq[2:len(seq)-1], seq[len(seq)-1:]
	if params == "" {
		params = "1"
	}
	return "\x1b[" + params + ";" + strconv.Itoa(1+mod) + final
}

// keyRune is the character a letter, digit or symbol key types unshifted.
func keyRune(k ui.Key) rune {
	switch {
	case k >= ui.KeyA && k <= ui.KeyZ:
		return 'a' + rune(k-ui.KeyA)
	case k >= ui.Key0 && k <= ui.Key9:
		return '0' + rune(k-ui.Key0)
	}
	return symKeys[k]
}

var symKeys = map[ui.Key]rune{
	ui.KeyMinus: '-', ui.KeyEqual: '=', ui.KeyComma: ',', ui.KeyPeriod: '.', ui.KeySlash: '/',
	ui.KeySemicolon: ';', ui.KeyQuote: '\'', ui.KeyBracketLeft: '[', ui.KeyBracketRight: ']',
	ui.KeyBackslash: '\\', ui.KeyBackquote: '`',
}

func shiftRune(r rune) rune {
	if r >= 'a' && r <= 'z' {
		return r - 'a' + 'A'
	}
	if i := strings.IndexRune("1234567890-=,./;'[]\\`", r); i >= 0 {
		return []rune("!@#$%^&*()_+<>?:\"{}|~")[i]
	}
	return r
}

// ctrlByte is the C0 byte Ctrl and a key send.
func ctrlByte(k ui.Key, shift bool) (byte, bool) {
	switch {
	case k >= ui.KeyA && k <= ui.KeyZ:
		return byte(k-ui.KeyA) + 1, true
	case k == ui.KeySpace || k == ui.Key2:
		return 0, true
	case k == ui.KeyBracketLeft:
		return 0x1b, true
	case k == ui.KeyBackslash:
		return 0x1c, true
	case k == ui.KeyBracketRight:
		return 0x1d, true
	case k == ui.Key6:
		return 0x1e, true
	case k == ui.KeySlash || (k == ui.KeyMinus && shift):
		return 0x1f, true
	}
	return 0, false
}

// shellToggle opens and closes the terminal pane beside the chat.
func (a *App) shellToggle(c *ui.Context, hmin float32) {
	if !a.CanShell() || !a.hasSel {
		return
	}
	label, tip := "Shell", "Open the shared terminal ("+backend.TmuxSession(a.selected.Session)+")"
	if a.termOpen {
		label, tip = "Close shell", "Close the terminal pane (tmux keeps running in the VM)"
	}
	if ui.Button(c.Key("term/toggle"), label).Label(label).Tooltip(tip).MinHeight(hmin).MinWidth(hmin).Clicked() {
		a.ToggleShell()
		a.termFocus = a.termOpen
	}
}

// TermType sends s to the open terminal as typed text (the emulator's
// input pipe, as a key press would), for the e2e driver. False when no
// terminal is live.
func (a *App) TermType(s string) bool {
	if a.term == nil || a.term.ended || a.term.sh == nil {
		return false
	}
	a.term.emu.SendText(s)
	return true
}
