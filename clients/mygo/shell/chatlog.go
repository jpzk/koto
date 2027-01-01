package shell

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// The chat log (docs/DESIGN.md, "Long conversations"). A conversation has
// thousands of messages and the screen a few, so a frame builds only the
// rows near the screen (ui.List), and a message keeps what its text parses to.

type rowKind int

const (
	rowMessage  rowKind = iota
	rowTools            // a run of tool calls
	rowLive             // the running turn's state
	rowStarting         // a prompt on its way
	rowVoice            // a spoken message on its way (voice.go)
	rowNone             // no session picked
	rowLoading          // the transcript is on its way
)

// logRow is a row of the log.
type logRow struct {
	kind       rowKind
	items      []*item // the message, or the run's tool calls
	start, end float64 // a run's turn began, and what came after it
	note       *voiceNote
}

// logKey is a row's identity: a run of tools goes by its first call.
type logKey struct {
	kind rowKind
	id   string
}

func (r *logRow) key() logKey {
	if r.note != nil {
		return logKey{r.kind, strconv.Itoa(r.note.id)}
	}
	if len(r.items) == 0 {
		return logKey{kind: r.kind}
	}
	return logKey{r.kind, r.items[0].ID}
}

// logRows are the rows of ch's entries. They are made again when an entry
// comes or is replaced (apply), not when text streams into one.
func (ch *chat) logRows() []logRow {
	if ch.rowsOK && ch.rowsOf == len(ch.items) {
		return ch.rows
	}
	clear(ch.rows)
	rows := ch.rows[:0]
	turnStart := 0.0
	for i, it := range ch.items {
		n := len(rows)
		if it.T == backend.EvTool {
			if n > 0 && rows[n-1].kind == rowTools {
				r := &rows[n-1]
				r.items = ch.items[i-len(r.items) : i+1 : i+1]
			} else {
				rows = append(rows, logRow{kind: rowTools, items: ch.items[i : i+1 : i+1], start: turnStart})
			}
			continue
		}
		if n > 0 && rows[n-1].kind == rowTools {
			rows[n-1].end = it.TS
		}
		if it.Role == backend.RoleUser {
			turnStart = it.TS
		}
		rows = append(rows, logRow{kind: rowMessage, items: ch.items[i : i+1 : i+1]})
	}
	ch.rows, ch.rowsOf, ch.rowsOK = rows, len(ch.items), true
	return rows
}

// chatLogList is the log of ch: the user's messages as bubbles on the
// right, the replies as text, each run of tool calls folded into one line.
// Only the rows near the screen are built.
func (a *App) chatLogList(c *ui.Context, key string, ch *chat, d *dragScroll) ui.Element {
	var rows, more []logRow // more: what comes after the entries
	switch {
	case ch == nil:
		more = []logRow{{kind: rowNone}}
	case ch.loading():
		if ch.slow {
			more = []logRow{{kind: rowLoading}}
		}
	default:
		rows = ch.logRows()
		if a.running() {
			more = append(more, logRow{kind: rowLive})
		}
		if ch.queue.start != nil {
			more = append(more, logRow{kind: rowStarting})
		}
		for _, n := range a.chatNotes(ch) {
			more = append(more, logRow{kind: rowVoice, note: n})
		}
	}
	n := len(rows) + len(more)
	row := func(i int) *logRow {
		if i < len(rows) {
			return &rows[i]
		}
		return &more[i-len(rows)]
	}
	d.list.FollowEnd = true
	d.list.Key = func(i int) any { return row(i).key() }
	if d.stale {
		// The place moved: the library builds the view again with the rows
		// that are there. These would be built for nothing.
		return ui.List(c.Key(key), &d.list, n, func(int) {}).Grow(1)
	}
	a.logFrame++
	el := ui.List(c.Key(key), &d.list, n, func(i int) { a.logRowView(c, ch, row(i), i == 0, i == n-1) }).Grow(1)
	if ch != nil {
		a.wantOlder(c, ch, d)
		a.findImages(ch)
		if ch.pics {
			a.placeUnbuilt(rows)
		}
		a.keepVideo(ch)
		a.loadImages()
	}
	return el
}

// logRowView is one row, with the gap to the next in it. The gap is not the
// list's: that takes presses, and a finger just beside a link would miss it.
func (a *App) logRowView(c *ui.Context, ch *chat, r *logRow, first, last bool) {
	el := ui.Column(c).FillWidth().PaddingX(a.metrics().chatPad)
	top, bottom, end := float32(sp4), float32(sp4), float32(sp4)
	if a.mobile {
		// More under the last than a finger reaches (14).
		top, end = sp3, 28
	} else {
		el.MaxWidth(colW).AlignSelf(ui.Center)
	}
	if first {
		el.PaddingTop(top)
	}
	if last {
		bottom = end
	}
	el.PaddingBottom(bottom)
	if len(r.items) > 0 {
		r.items[0].row = rowBox{rect: el.Bounds(), h: r.items[0].row.h, frame: a.logFrame}
		if h := el.Bounds().H; h > 0 {
			r.items[0].row.h = h
		}
	}
	el.Children(func() {
		if first && ch != nil && ch.older.asked {
			ui.Row(c).FillWidth().Justify(ui.Center).PaddingBottom(sp3).Children(func() {
				ui.Text(c, "Loading older messages").FontSize(txtS).TextColor(c.Theme().TextMuted)
			})
		}
		switch r.kind {
		case rowMessage:
			a.message(c, ch, r.items[0])
		case rowTools:
			a.toolFold(c, r.items, r.start, r.end)
		case rowLive:
			a.liveLine(c)
		case rowStarting:
			a.startingBubble(c, ch)
		case rowVoice:
			a.noteBubble(c, r.note)
		case rowLoading:
			ui.Column(c).PaddingY(80).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Loading messages").FontSize(txtS).TextColor(c.Theme().TextMuted)
			})
		case rowNone:
			ui.Column(c).PaddingY(80).AlignItems(ui.Center).Gap(sp2).Children(func() {
				ui.Text(c, "koto").FontSize(txtXL).Bold()
				ui.Text(c, "pick a session on the left").TextColor(c.Theme().TextMuted)
			})
		}
	})
}

// message is one entry that is no tool call.
func (a *App) message(c *ui.Context, ch *chat, it *item) {
	k := c.Key(it.ID)
	switch it.Role {
	case backend.RoleUser:
		a.bubble(k, it)
	case backend.RoleAssistant:
		e := ui.Column(k).Gap(sp3)
		e.Children(func() { a.blocks(k, a.chatBlocks(ch, it), it, a.nearIn(k, e, it, sp3)) })
	default:
		a.prose(k, a.sel(ui.RichText(k).FontSize(txtS).TextColor(c.Theme().TextMuted)), a.textRuns(it, shownText(it)))
	}
}

// ---- kept parses ----

// kept is what a message's text parsed to, and that text. It lives and goes
// with the message.
type kept struct {
	text   string
	live   bool // with the cursor of a reply that streams
	agent  bool // blocks are of it, else runs
	ok     bool
	parser blockParser // of an agent's message: goes on as its text grows
	blocks []Block     // an agent's message
	laid   []*laid     // the pieces of its blocks (pieces.go)
	runs   []Inline    // any other
}

// piecesOf is what block i was cut into; paints is dragScroll.paints now.
func (k *kept) piecesOf(i, paints int) *laid {
	for len(k.laid) <= i {
		k.laid = append(k.laid, &laid{room: room{since: paints}})
	}
	return k.laid[i]
}

// chatBlocks are the blocks of an agent's message, parsed again only when
// its text or its cursor changed, and then only what is not settled.
func (a *App) chatBlocks(ch *chat, it *item) []Block {
	text, live := shownText(it), it.ID == ch.streamID
	if k := &it.kept; !k.ok || !k.agent || k.text != text || k.live != live {
		a.parses++
		tail := ""
		if live {
			tail = Cursor
		}
		k.text, k.live, k.agent, k.ok, k.runs = text, live, true, true, nil
		k.parser.paragraph = splitImages
		k.blocks = k.parser.parse(text, tail)
		k.laid = k.laid[:min(len(k.laid), len(k.blocks))]
		for i := k.parser.same; i < len(k.laid); i++ {
			k.laid[i].room.changed(a.chatLog())
		}
	}
	return it.kept.blocks
}

// textRuns are the runs of text, which is what it shows of a message of the
// user or the system, parsed again only when it changed.
func (a *App) textRuns(it *item, text string) []Inline {
	if k := &it.kept; !k.ok || k.agent || k.text != text {
		a.parses++
		*k = kept{text: text, ok: true, runs: ParseLinks(text)}
	}
	return it.kept.runs
}

// ---- what is not built ----

// rowBox is where a row was in the last frame that built it, and how high.
// It is kept with the row's first entry.
type rowBox struct {
	rect  ui.Rect
	h     float32
	frame uint64 // the frame that built it last
}

// split reports whether the top edge of view cuts the row, or the row is
// below it: then a change of height above the edge moves what shows. In a
// row wholly above it does not, the list holds its place by the first row
// in view.
func (b rowBox) split(view ui.Rect) bool { return b.rect.Y+b.rect.H > view.Y }

// findImages gives the images of messages their slots, also in rows that are
// not built. Only what came since the last frame is looked at, and only a
// text that may name an image is parsed for it.
func (a *App) findImages(ch *chat) {
	for _, it := range ch.items {
		if it.looked == len(it.Text) {
			continue
		}
		if it.looked == 0 || it.looked > len(it.Text) {
			it.looked, it.names = 0, false
		}
		came := it.Text[max(0, it.looked-5):] // the longest ending may be half there
		it.looked = len(it.Text)
		if it.T == backend.EvMsg && a.sentSlot(it) != nil {
			ch.pics = true
			continue
		}
		if it.T == backend.EvTool || it.Role != backend.RoleAssistant {
			continue
		}
		if it.names = it.names || mayNameImage(came); !it.names {
			continue
		}
		n := 0
		for _, b := range a.chatBlocks(ch, it) {
			if b.Image != nil && !b.Image.Video() {
				it.slot(n, a.selected.Group, b.Image.Path)
				ch.pics = true
				n++
			}
		}
	}
}

// mayNameImage reports whether s has the ending of an image file in it.
func mayNameImage(s string) bool {
	for {
		i := strings.IndexByte(s, '.')
		if i < 0 {
			return false
		}
		s = s[i:]
		for _, e := range imageExts {
			if len(s) >= len(e) && strings.EqualFold(s[:len(e)], e) {
				return true
			}
		}
		s = s[1:]
	}
}

// placeUnbuilt puts the images in rows this frame did not build where the
// rows are, by the heights they had: above or below the screen their room
// may change (settleImages), and near it they load. A row that was never
// built counts as the mean of the others, as the list has it.
func (a *App) placeUnbuilt(rows []logRow) {
	first, known, sum := -1, 0, float32(0)
	for i := range rows {
		b := &rows[i].items[0].row
		if b.h > 0 {
			known++
			sum += b.h
		}
		if first < 0 && b.frame == a.logFrame && b.rect.H > 0 {
			first = i
		}
	}
	if first < 0 {
		return
	}
	mean := sum / float32(known)
	height := func(i int) float32 {
		if h := rows[i].items[0].row.h; h > 0 {
			return h
		}
		return mean
	}
	place := func(i int, y float32) {
		it := rows[i].items[0]
		if it.row.frame == a.logFrame {
			return
		}
		dy := y - it.row.rect.Y
		it.row.rect.Y = y
		for _, s := range it.slots {
			if s.pic == nil {
				continue
			}
			if s.rect.H > 0 {
				s.rect.Y += dy
			} else {
				s.rect = ui.Rect{X: rows[first].items[0].row.rect.X, Y: y, H: a.slotHeight(s.lay)}
			}
			a.wantImage(s)
		}
	}
	at := rows[first].items[0].row.rect.Y
	y := at
	for i := first - 1; i >= 0; i-- {
		y -= height(i)
		place(i, y)
	}
	y = at
	for i := first; i < len(rows); i++ {
		place(i, y)
		y += height(i)
	}
}

// keepVideo tells the open video that its message is still in the log when
// only its row is not built: scrolled away it stops and hides, and closes
// once the log does not have it (videoEnd).
func (a *App) keepVideo(ch *chat) {
	v := a.video
	if v == nil || v.built || v.slot.group != a.selected.Group {
		return
	}
	for _, it := range ch.items {
		for n, s := range it.videos {
			if s == v.slot && it.row.frame != a.logFrame {
				v.built = a.namesVideo(ch, it, n, s.path)
				return
			}
		}
	}
}

// namesVideo reports whether the n-th video of a message is still path.
func (a *App) namesVideo(ch *chat, it *item, n int, path string) bool {
	if it.Role == backend.RoleUser {
		return itemVideo(it) == path
	}
	for _, b := range a.chatBlocks(ch, it) {
		if b.Image != nil && b.Image.Video() {
			if n == 0 {
				return b.Image.Path == path
			}
			n--
		}
	}
	return false
}

// holdLog keeps the line just clicked where it is as what is under it
// opens or closes, rather than going to the log's end. The log follows its
// end again once that shows.
func (a *App) holdLog() {
	d := a.chatLog()
	d.pinned = false
	d.held = 2
	d.list.HoldPlace()
}

// grow adds a delta to the message's text, without copying what is there.
func (it *item) grow(s string) {
	if b := it.grows.String(); len(b) != len(it.Text) || b != it.Text { // the first one, or the text was replaced
		it.grows.Reset()
		it.grows.WriteString(it.Text)
	}
	it.grows.WriteString(s)
	it.Text = it.grows.String()
}
