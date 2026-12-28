package shell

// layout.go: the layout's numbers, in one place: spacing, type, radii, row
// heights and the list's edges (docs/DESIGN.md says why). Everything sits
// on a 4 px grid.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"
)

// Spacing.
const (
	sp1 = 4
	sp2 = 8
	sp3 = 12
	sp4 = 16
	sp6 = 24
)

// Type: four sizes, txtS the smallest text anywhere.
const (
	txtS  = 12 // secondary text, numbers
	txtM  = 14 // body and row titles on the desktop
	txtL  = 16 // header titles; body and row titles on the phone
	txtXL = 24 // screen titles

	wtNormal = 400 // goal and job rows
	wtMedium = 500 // row titles
	wtBold   = 700 // an unread row, header titles

	bodyLine = 1.5 // the chat's line height
)

// Radii; round things use half their height.
const (
	radS = 8  // rows, buttons, fields
	radM = 12 // cards
	radL = 16 // bubbles, composer
)

// The list's edges. Search, group heads, session, goal and job rows and the
// footer have the same box, listInset from the panel's edges, and
// the same padding in it: text starts and ends edge from the panel's.
const (
	listInset = sp2
	rowPad    = sp3
	edge      = listInset + rowPad
	maxDepth  = 3   // rows deeper than this are drawn at it, a job one step in
	slotGap   = sp3 // least room between a title and the status
)

const (
	iconS   = 16 // chevrons, row icons
	iconM   = 18 // header buttons
	headerH = 48
	btnH    = 32 // a square button on the desktop

	sidebarWidth = 300

	titleMax = 560 // the desktop header's title, at most
)

// metrics are the sizes that differ between the desktop and the phone.
type metrics struct {
	title, sub     float32 // type: a row's first and second line
	titleH, subH   float32 // their boxes
	padY           float32 // above and below them
	ctl            float32 // height of a control: search, group head
	child          float32 // height of a goal row in the list
	job            float32 // height of a job row in the list, which is no target
	step           float32 // a level's indent, inside the same box
	panelChild     float32 // the same in the panel, where a goal is tapped
	body           float32 // chat text
	chatPad        float32 // the chat's side padding
	foldW, foldBot float32 // the fold chevron's button: its side, its room below
}

var (
	deskMetrics = metrics{title: txtM, sub: txtS, titleH: 20, subH: 16, padY: sp2, ctl: 32, child: 28, job: 28, step: sp4, panelChild: 28,
		body: txtM, chatPad: sp6, foldW: 28, foldBot: 2}
	phoneMetrics = metrics{title: txtL, sub: txtM, titleH: 24, subH: 20, padY: sp3, ctl: TouchTarget, child: TouchTarget, job: 32, step: sp3, panelChild: TouchTarget,
		body: txtL, chatPad: sp4, foldW: TouchTarget, foldBot: 0}
)

func (a *App) metrics() metrics {
	if a.mobile {
		return phoneMetrics
	}
	return deskMetrics
}

// rowH is a session row's height.
func (m metrics) rowH() float32 { return 2*m.padY + m.titleH + m.subH }

// mark records where e was last frame under name, for the layout tests and
// the e2e driver (Snapshot.Rects); nothing unless MeasureLayout is on.
func (a *App) mark(name string, e ui.Element) ui.Element {
	if a.rects != nil {
		b := e.Bounds()
		a.rects[name] = [4]float32{b.X, b.Y, b.W, b.H}
	}
	return e
}

// MeasureLayout turns mark on. UI thread.
func (a *App) MeasureLayout() { a.rects = map[string][4]float32{} }

// LayoutProblems lists what is wrong with a measured layout, "" for
// nothing: a marked box outside its column, a title that reaches the
// status beside it. The Go tests run it on boxes, e2e/driver in a browser
// with real fonts.
func LayoutProblems(s Snapshot) []string {
	var out []string
	col := s.Width
	if s.Layout == "desktop" {
		col = sidebarWidth
	}
	const slack = 0.5
	for name, r := range s.Rects {
		kind, ref, _ := strings.Cut(name, "/")
		lo, hi := float32(0), s.Width
		switch kind {
		case "search", "group", "row", "line", "job", "tally", "fold", "plus":
			lo, hi = listInset, col-listInset
		case "title", "sub", "slot", "mode":
			lo, hi = edge, col-edge
		}
		if r[0] < lo-slack || r[0]+r[2] > hi+slack {
			out = append(out, fmt.Sprintf("%s spans %.1f to %.1f, outside %.1f to %.1f", name, r[0], r[0]+r[2], lo, hi))
		}
		// The mode ends where the status above it does, chevron or not.
		if kind == "mode" && r[0]+r[2] < hi-slack {
			out = append(out, fmt.Sprintf("%s ends at %.1f, want %.1f, as the status", name, r[0]+r[2], hi))
		}
		if kind == "sub" {
			next := s.Rects["mode/"+ref]
			if f, ok := s.Rects["chev/"+ref]; ok {
				next = f
			}
			if next[2] > 0 && r[0]+r[2] > next[0]-sp2+slack {
				out = append(out, fmt.Sprintf("%s ends at %.1f, less than %d before what follows at %.1f", name, r[0]+r[2], sp2, next[0]))
			}
		}
		if kind != "slot" {
			continue
		}
		ref = ref[:strings.LastIndexByte(ref, '/')]
		if t, ok := s.Rects["title/"+ref]; ok && t[0]+t[2] > r[0]-slotGap+slack {
			out = append(out, fmt.Sprintf("title/%s ends at %.1f, less than %d before its status at %.1f", ref, t[0]+t[2], slotGap, r[0]))
		}
	}
	// The desktop header: the status clear of the title, never cut.
	if t, ok := s.Rects["top/title"]; ok && s.Layout == "desktop" {
		st, head := s.Rects["top/status"], s.Rects["top/head"]
		end := head[0] + head[2] - sp4 // the buttons follow
		if t[2] > titleMax+slack {
			out = append(out, fmt.Sprintf("top/title is %.1f wide, more than %d", t[2], titleMax))
		}
		if t[0]+t[2] > st[0]-sp4+slack {
			out = append(out, fmt.Sprintf("top/title ends at %.1f, less than %d before the status at %.1f", t[0]+t[2], sp4, st[0]))
		}
		if st[2] < s.StatusNeed-slack || st[0]+st[2] > end+slack {
			out = append(out, fmt.Sprintf("top/status spans %.1f to %.1f, needs %.1f and to end before %.1f", st[0], st[0]+st[2], s.StatusNeed, end))
		}
	}
	sort.Strings(out)
	return out
}
