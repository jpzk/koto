package shell

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// pieces.go: a long block in pieces. The library lays a text out as a whole,
// so one more word in 1600 lines of code would lay out all of them again. In
// pieces, one under the other, only the last one changes; what they show and
// what is copied from them is the text of the block.

// A piece of code ends with the line that has the most of either.
const (
	pieceLines = 8
	pieceBytes = 800
)

// laid is what a block of a message was cut into, kept with the message.
type laid struct {
	src   string // the code the pieces are of
	from  int    // the done pieces are src[:from]
	done  []codePiece
	image bool // done has a "![" (detect)
	open  codePiece

	para para // or the paragraph

	room   room // of the block
	paints int  // dragScroll.paints now
}

// codePiece is some lines of code; links are its spans, nil without one.
type codePiece struct {
	text  string
	links []LinkSpan
	room  room
}

func (l *laid) codePiece(s string) codePiece {
	p := codePiece{text: s, room: room{since: l.paints}}
	if strings.Contains(s, "://") {
		p.links = detectURLs(s, l.image)
	}
	return p
}

// code cuts code, of which tail is the end that does not stay. What is done
// is not looked at again as code grows.
func (l *laid) code(code, tail string) {
	if len(code) < l.from || code[:l.from] != l.src[:l.from] {
		*l = laid{room: l.room, paints: l.paints}
	}
	l.src = code
	// The last piece has a line of its own, else it would show no height.
	for n := len(l.done); n > 0 && l.from == len(code) && tail == ""; n-- {
		l.from -= len(l.done[n-1].text) + 1
		l.done = l.done[:n-1]
	}
	for {
		n := pieceEnd(code[l.from:])
		if n < 0 || l.from+n+1 == len(code) && tail == "" {
			break
		}
		p := l.codePiece(code[l.from : l.from+n])
		l.image = l.image || strings.Contains(p.text, "![")
		l.done = append(l.done, p)
		l.from += n + 1
	}
	if s := code[l.from:]; s+tail != l.open.text || l.open.text == "" {
		l.open = l.codePiece(s + tail)
	}
}

// pieceEnd is where the first piece of s ends, at a newline; -1 if s has none
// that is whole.
func pieceEnd(s string) int {
	at := 0
	for lines := 1; ; lines++ {
		n := strings.IndexByte(s[at:], '\n')
		if n < 0 {
			return -1
		}
		at += n
		if lines >= pieceLines || at >= pieceBytes {
			return at
		}
		at++
	}
}

// codeBlock shows a block of code in its box. In pieces it is still one text
// to select and copy: the library joins them with the newline they are cut at.
func (a *App) codeBlock(c *ui.Context, b Block, l *laid, by nearby) ui.Element {
	box := ui.Column(c).Padding(sp3).Radius(radS).Background(c.Theme().Surface)
	if l == nil {
		return box.Children(func() { a.sel(a.codeText(c, b.Text)) })
	}
	l.paints = a.chatLog().paints
	l.code(b.Text, b.tail)
	links := len(b.Text) <= maxCodeLinks
	one := len(l.done) == 0
	if !one {
		a.sel(box)
	}
	piece := func(k *ui.Context, p *codePiece) ui.Element {
		var e ui.Element
		if p.links == nil || !links {
			e = ui.Text(k, p.text).Font(mono).FontSize(txtS)
		} else {
			e = ui.RichText(k).Font(mono).FontSize(txtS).Children(func() { a.spans(k, p.links, false, 0) })
		}
		if one {
			a.sel(e)
		}
		return e
	}
	return box.Children(func() {
		by := by.inside(c, sp3)
		for i := range l.done {
			if p := &l.done[i]; !by.skip(&p.room) {
				by.hold()
				by.built(piece(c.Key(i), p), &p.room)
			}
		}
		by.hold()
		piece(c.Key(len(l.done)), &l.open)
	})
}

// A paragraph of a reply that streams is cut once what is open of it is
// longer than openBytes. Each piece ends where a line does.
const openBytes = 600

// para is a paragraph cut into pieces, for text width wide.
type para struct {
	width float32
	runs  []Inline   // the runs of the pieces done, as they were parsed
	done  [][]Inline // pieces, whose lines do not change any more
	rooms []room     // of the pieces
	next  int        // the open rest is not looked at until it is this long
}

// cut gives the open rest of the paragraph runs, which stands after p.done.
// It goes on from what is done, and cuts more only if the paragraph is live.
func (p *para) cut(runs []Inline, width, size float32, live bool) []Inline {
	if width != p.width {
		*p = para{width: width}
	}
	rest, ok := cutRuns(runs, p.runs)
	if !ok { // what came changed what was before it, as the end of a ** does
		*p = para{width: width}
		rest = runs
	}
	if !live || width <= 0 {
		return rest
	}
	for runBytes(rest) > max(openBytes, p.next) {
		most := max(openBytes, p.next)
		at := lineCut(rest, most, width, size)
		if at == 0 {
			p.next = 2 * most // no place in that much: look in more
			continue
		}
		piece, after := splitRuns(rest, at)
		p.runs = append(p.runs, piece...)
		// A line's own newline is not in the piece: the next one starts below.
		last := &piece[len(piece)-1]
		last.Text = strings.TrimSuffix(last.Text, "\n")
		p.done, p.next, rest = append(p.done, piece), 0, after
	}
	return rest
}

func runBytes(runs []Inline) (n int) {
	for i := range runs {
		n += len(runs[i].Text)
	}
	return n
}

// sameLook: a and b differ at most in their text.
func sameLook(a, b Inline) bool {
	return a.Bold == b.Bold && a.Code == b.Code && (a.Link == b.Link || a.Link != nil && b.Link != nil && *a.Link == *b.Link)
}

// cutRuns takes the text of head, cut from an earlier parse of the same
// paragraph, off the front of runs; !ok if runs do not begin with it.
func cutRuns(runs, head []Inline) (rest []Inline, ok bool) {
	i, at := 0, 0
	for _, h := range head {
		if i == len(runs) || !sameLook(runs[i], h) || !strings.HasPrefix(runs[i].Text[at:], h.Text) {
			return nil, false
		}
		if at += len(h.Text); at == len(runs[i].Text) {
			i, at = i+1, 0
		}
	}
	rest = runs[i:]
	if at > 0 {
		rest = append([]Inline(nil), rest...)
		rest[0].Text = rest[0].Text[at:]
	}
	return rest, true
}

// splitRuns cuts runs at byte at of their text, which is in or after a run.
func splitRuns(runs []Inline, at int) (head, rest []Inline) {
	for i, r := range runs {
		if at < len(r.Text) {
			head = append(head, runs[:i]...)
			rest = append(rest, runs[i:]...)
			if at > 0 {
				r.Text = r.Text[:at]
				head = append(head, r)
				rest[0].Text = rest[0].Text[at:]
			}
			return head, rest
		}
		at -= len(r.Text)
	}
	return runs, nil
}

// lineCut is where the first most bytes of runs can be cut so that both parts
// show as they do in one: at the start of a line, between two words of plain
// text; 0 if there is no such place. The last lines may still change and are
// not taken.
func lineCut(runs []Inline, most int, width, size float32) int {
	var spans []ui.Span
	var text strings.Builder
	ends := make([]int, 0, len(runs)) // of the runs in text
	for _, r := range runs {
		s := r.Text
		if n := most - text.Len(); len(s) > n {
			if s = s[:n]; strings.LastIndexByte(s, ' ') > 0 {
				s = s[:strings.LastIndexByte(s, ' ')]
			}
		}
		// The words of a picture and of text from right to left hang
		// together over more than a line.
		if strings.Contains(s, "![") || strings.ContainsFunc(s, rightToLeft) || !utf8.ValidString(s) {
			return 0
		}
		sp := ui.Span{Text: s}
		if r.Bold {
			sp.Weight = 700
		}
		if r.Code {
			sp.Font = mono
		}
		spans = append(spans, sp)
		text.WriteString(s)
		ends = append(ends, text.Len())
		if len(s) < len(r.Text) || text.Len() >= most {
			break
		}
	}
	lines := ui.ShapeRichText(spans, ui.Font{Size: size, LineHeight: bodyLine}, width).Lines()
	if len(lines) < 4 {
		return 0
	}
	s := text.String()
	starts, unit, line := make([]int, 0, len(lines)), 0, 0 // the lines' starts in bytes
	for i, r := range s {
		for line < len(lines) && lines[line].Start <= unit {
			starts = append(starts, i)
			line++
		}
		unit += utf16.RuneLen(r)
	}
	for i := min(len(starts), len(lines)-2) - 1; i > 0; i-- {
		at := starts[i]
		// The space a piece ends in counts there, at the end of a text: if it
		// does not fit in the line, the last word would go on a line of its own.
		if lines[i-1].Rect.W > width-0.5 {
			continue
		}
		if at < 2 || s[at-1] != ' ' && (s[at-1] != '\n' || s[at-2] == ' ') || s[at] == ' ' || s[at] == '\n' {
			continue
		}
		run := 0
		for ends[run] <= at {
			run++
		}
		from := 0
		if run > 0 {
			from = ends[run-1]
		}
		if r := runs[run]; r.Code || r.Link != nil || from == at {
			continue
		}
		return at
	}
	return 0
}

// rightToLeft: r is, or turns text, from right to left.
func rightToLeft(r rune) bool {
	return r >= 0x590 && r <= 0x8ff || r >= 0xfb1d && r <= 0xfdff || r >= 0xfe70 && r <= 0xfeff ||
		r >= 0x10800 && r <= 0x10fff || r >= 0x1e800 && r <= 0x1efff || r == 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

// paragraph shows a paragraph of a message; live: more of it may come.
func (a *App) paragraph(c *ui.Context, runs []Inline, l *laid, live bool, by nearby) ui.Element {
	rich := func(k *ui.Context, runs []Inline) ui.Element {
		return ui.RichText(k).FontSize(a.metrics().body).LineHeight(bodyLine).Children(func() { a.inlineRuns(k, runs) })
	}
	if l == nil || !live && len(l.para.done) == 0 {
		return a.sel(rich(c, runs))
	}
	box := ui.Column(c)
	width := box.Bounds().W // of the last frame
	if width == 0 {
		width = l.para.width // it was not there: as it was before
	}
	rest := l.para.cut(runs, width, a.metrics().body, live)
	for paints := a.chatLog().paints; len(l.para.rooms) < len(l.para.done); {
		l.para.rooms = append(l.para.rooms, room{since: paints})
	}
	if len(l.para.done) > 0 {
		a.sel(box).CopyData(joinPieces)
		box.Draw(func(_ *ui.Painter, r ui.Rect) {
			if d := r.W - width; d > 0.01 || d < -0.01 {
				c.Invalidate() // cut for another width: again
			}
		})
	}
	return box.Children(func() {
		by := by.inside(c, 0)
		for i, p := range l.para.done {
			if r := &l.para.rooms[i]; !by.skip(r) {
				by.hold()
				by.built(rich(c.Key(i), p), r)
			}
		}
		by.hold()
		e := rich(c.Key(-1), rest)
		if len(l.para.done) == 0 {
			a.sel(e)
		}
	})
}

// joinPieces is the text selected in a paragraph's pieces: one cut between
// two words ends in their space, one cut between two lines lost its newline.
func joinPieces(parts []ui.SelectedText) transfer.Data {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 && !strings.HasSuffix(parts[i-1].Text, " ") {
			b.WriteByte('\n')
		}
		b.WriteString(string([]rune(p.Text)[p.Start:p.End]))
	}
	return transfer.TextData(b.String())
}
