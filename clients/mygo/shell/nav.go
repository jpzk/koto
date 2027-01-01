package shell

// nav.go: one way back. The browser's back button, Android's back, the
// iPhone's swipe, the Back buttons in the app and Escape are the same step in
// the same history.
//
// The history follows the screen: after every frame navSync compares what
// shows with the entry the history is at, and pushes, replaces or goes back
// until they agree. So whatever opens or closes something needs to know
// nothing of the history. A move in the history (navPop) does the reverse.
//
// An entry is a place: the list or a session, and what is open over it, in
// the order it was opened, one entry for each. docs/DESIGN.md has the rules.

import (
	"slices"
	"strings"
	"time"
)

// layer is something open over the list or a session that back closes.
type layer struct {
	kind   string
	key    string // which one, where there are several
	reopen func() // nil: forward does not open it again (dialogs, menus)
}

func (l layer) is(m layer) bool { return l.kind == m.kind && l.key == m.key }

// navPlace is what an entry stands for. On the desktop the list is always in
// view, and the entry of the list is the session that showed first.
type navPlace struct {
	list   bool
	ref    Ref
	layers []layer
}

func (p navPlace) base() navPlace { return navPlace{list: p.list, ref: p.ref} }

// inboxAt is the place of the last inbox among the layers, -1 for none.
func (p navPlace) inboxAt() int {
	for i := len(p.layers) - 1; i >= 0; i-- {
		if p.layers[i].kind == "inbox" {
			return i
		}
	}
	return -1
}

func (p navPlace) entry(index int) HistoryEntry {
	e := HistoryEntry{Index: index, Depth: len(p.layers) - 1 - p.inboxAt(), Ours: true}
	switch {
	case p.inboxAt() >= 0:
		e.Address = inboxAddress
	case !p.list:
		e.Address = address(p.ref)
	}
	return e
}

type navStepKind int

const (
	navAuto  navStepKind = iota // the app changed it: no step of its own
	navPush                     // the user went to another session
	navBurst                    // and at once on to the next (ctrl+o)
)

// travel is a move under way: the browser answers later.
type travel struct {
	to     int  // the entry it ends at, -1 while skipping
	pure   bool // the entry there is the place to show, nothing is added
	origin int  // where the user's own move began
	since  time.Time
}

type navEntry struct {
	navPlace
	known bool // false: from before a reload, only the browser has it
}

type navState struct {
	h       History
	ready   bool
	entries []navEntry
	cur     int
	move    *travel
	step    navStepKind
	hopAt   time.Time // the last ctrl+o
	hop     bool      // the next push is one
	hopIdx  int       // the entry it made
	backAt  time.Time // an in-app Back the browser has not answered yet
	note    string    // over the list: an address that leads nowhere
}

const (
	hopWindow  = 2 * time.Second // ctrl+o again within it is the same step
	navTimeout = 2 * time.Second // no answer to a move: the browser had no such entry
	maxIndex   = 10000

	noSuchPlace = "That address leads to nothing here."
)

// SetHistory has the app use h, the browser's. New gives it one in memory.
func (a *App) SetHistory(h History) {
	a.nav = navState{h: h, hopIdx: -1}
	h.Listen(a.navPop)
}

// canBack: the app has a step of its own to go back.
func (a *App) canBack() bool { return a.nav.ready && a.nav.cur > 0 }

// Back is the browser's back, for the Back buttons in the app and Escape. On
// the first screen it only ever closes something: it never leaves koto.
func (a *App) Back() {
	a.navSync()
	n := &a.nav
	switch {
	case n.move != nil || a.now().Sub(n.backAt).Abs() < navTimeout:
		// A second tap before the browser answered the first could leave koto.
	case a.canBack():
		n.backAt = a.now()
		n.h.Go(-1)
	case a.inboxOpen:
		a.CloseInbox()
	default:
		a.mobileChat, a.mSheet = false, false
	}
}

// ---- what shows ----

// layers are the open ones, in the order they lie on each other unless the
// history knows better (screen).
func (a *App) layers() []layer {
	var out []layer
	add := func(open bool, kind, key string, reopen func()) {
		if open {
			out = append(out, layer{kind, key, reopen})
		}
	}
	thread := !a.mobile || a.mobileChat
	tab := a.MobileTab()
	add(a.mobile && !a.mobileChat && tab != "chats", "tab", tab, func() { a.mobileTab = tab })
	add(!a.mobile && a.panelOpen, "panel", "", func() { a.panelOpen = true })
	add(thread && a.termOpen, "term", "", func() {
		if !a.termOpen {
			a.ToggleShell()
		}
	})
	add(a.mobile && a.mobileChat && a.mSheet, "sheet", "", func() { a.mSheet = true })
	add(thread && a.attachMenu && a.hasAttachMenu(), "attach", "", nil)
	add(a.groupMenuShows(), "groups", "", nil)
	add(a.statsMenuShows(), "statsmenu", "", nil)
	add(a.inboxOpen, "inbox", "", a.returnToInbox)
	add(!a.mobile && a.sessMenu, "menu", "", nil)
	if v := a.view; v != nil && a.viewOpen {
		add(true, "viewer", v.group+"/"+v.path, v.again)
	}
	add(a.newSess.open, "new", "", nil)
	add(a.delSess.open, "delete", "", nil)
	add(a.clr.open, "clear", "", nil)
	if f := a.conf; f != nil && f.open {
		add(true, "conf", "", nil)
		add(f.picking() != "", "pick", f.picking(), nil)
	}
	add(a.mode.open, "mode", "", nil)
	add(a.mode.ask, "modeask", "", nil)
	add(a.confirmOpen, "confirm", "", nil)
	return out
}

// returnToInbox shows the inbox as it was left, its filter too.
func (a *App) returnToInbox() {
	a.inboxBack = true
	a.OpenInbox()
}

// closeLayer closes l. For a dialog that is its Cancel.
func (a *App) closeLayer(l layer) {
	switch l.kind {
	case "tab":
		a.mobileTab = ""
	case "panel":
		a.panelOpen = false
	case "term":
		if a.termOpen {
			a.ToggleShell()
		}
	case "sheet":
		a.mSheet = false
	case "attach":
		a.attachMenu = false
	case "groups":
		a.closeGroupMenu()
	case "statsmenu":
		a.statsMenu = false
	case "inbox":
		a.CloseInbox()
	case "menu":
		a.sessMenu = false
	case "viewer":
		a.closeViewer()
	case "new":
		a.newSess.open = false
	case "delete":
		a.delSess.open = false
	case "clear":
		a.clr.open = false
	case "conf":
		a.conf = nil
	case "pick":
		if a.conf != nil {
			clear(a.conf.pick)
		}
	case "mode":
		a.mode.open = false
	case "modeask":
		a.mode.ask = false
	case "confirm":
		a.confirmOpen = false
	}
}

// screen is the place that shows now.
func (a *App) screen() navPlace {
	p := navPlace{list: a.mobile && !a.mobileChat, ref: a.selected}
	open := a.layers()
	if n := &a.nav; n.cur < len(n.entries) {
		e := n.entries[n.cur].navPlace
		if !a.mobile && e.list && e.ref == p.ref {
			p.list = true // still the first screen
		}
		for _, l := range e.layers {
			if i := slices.IndexFunc(open, l.is); i >= 0 {
				p.layers = append(p.layers, open[i])
				open = slices.Delete(open, i, i+1)
			}
		}
	}
	p.layers = append(p.layers, open...)
	return p
}

func (a *App) sameBase(p, q navPlace) bool {
	if a.mobile && (p.list || q.list) {
		return p.list == q.list
	}
	return p.ref == q.ref
}

func (a *App) samePlace(p, q navPlace) bool {
	return a.sameBase(p, q) && slices.EqualFunc(p.layers, q.layers, layer.is)
}

// ---- the history follows the screen ----

// navSync brings the history in line with the screen, as far as it can before
// the browser answers.
func (a *App) navSync() {
	n := &a.nav
	if !a.loaded || !a.hasSel || a.width == 0 {
		return
	}
	if !n.ready {
		a.navInit()
	}
	for range 32 {
		if n.move != nil {
			if a.now().Sub(n.move.since).Abs() < navTimeout {
				return
			}
			n.move = nil
			n.put(a.screen())
		}
		if !a.navStep() {
			break
		}
	}
	n.step, n.hop = navAuto, false
}

// navStep makes one change to the history; false: nothing is left to do.
func (a *App) navStep() bool {
	n := &a.nav
	s, e := a.screen(), n.entries[n.cur].navPlace
	if a.mobile && n.cur == 0 && !e.list {
		// The phone's first step is the list, whatever it was opened at.
		n.put(navPlace{list: true, ref: a.selected})
		return true
	}
	if a.sameBase(s, e) {
		same := 0
		for same < len(s.layers) && same < len(e.layers) && s.layers[same].is(e.layers[same]) {
			same++
		}
		if same == len(s.layers) && same == len(e.layers) {
			return false
		}
		n.turn(a.now(), len(e.layers)-same, s, same+1)
		return true
	}
	if s.list {
		n.travel(a.now(), 0, false)
		return true
	}
	drop := len(e.layers)
	switch in := e.inboxAt(); {
	case n.step != navAuto && in >= 0:
		drop -= in + 1 // back from a session opened out of the inbox is the inbox
	case a.mobile && e.list:
	case n.step == navPush && !a.mobile:
	case n.step == navAuto && !a.mobile:
		// The session is gone and its group's default one shows: the same step.
		for i := max(0, n.cur-len(e.layers)); i <= n.cur; i++ {
			n.entries[i].list, n.entries[i].ref = false, s.ref
		}
		n.put(navPlace{ref: s.ref, layers: e.layers})
		return true
	default: // on the phone back from a session is always the list
		drop++
	}
	if n.hop && n.step == navPush {
		n.hopIdx = n.cur - drop + 1
	}
	n.turn(a.now(), drop, s, 0)
	return true
}

// turn takes drop entries off and puts s on, from its first layers on: 0 is
// its base alone.
func (n *navState) turn(now time.Time, drop int, s navPlace, from int) {
	switch {
	case from > len(s.layers):
		n.travel(now, n.cur-drop, true)
		return
	case drop > 1:
		n.travel(now, n.cur-drop+1, false) // the rest once it is there
		return
	}
	for i := from; i <= len(s.layers); i++ {
		p := s.base()
		p.layers = slices.Clone(s.layers[:i])
		if drop == 1 && i == from {
			n.put(p)
			continue
		}
		if !n.h.Push(p.entry(n.cur + 1)) {
			n.entries[n.cur] = navEntry{s, true} // the browser refuses more for now
			return
		}
		n.cur++
		n.entries = append(n.entries[:n.cur], navEntry{p, true})
	}
}

// put replaces the current entry. What was ahead of it no longer fits.
func (n *navState) put(p navPlace) {
	n.h.Replace(p.entry(n.cur))
	n.entries = append(n.entries[:n.cur], navEntry{p, true})
}

func (n *navState) travel(now time.Time, to int, pure bool) {
	to = max(to, 0)
	if to == n.cur {
		return
	}
	n.move = &travel{to: to, pure: pure, origin: n.cur, since: now}
	n.h.Go(to - n.cur)
}

func (n *navState) reach(i int) {
	for len(n.entries) <= i {
		n.entries = append(n.entries, navEntry{})
	}
}

// ---- the screen follows the history ----

// firstRef is what shows once the list has loaded: what the address names, or
// the first session.
func (a *App) firstRef() Ref {
	if e := a.nav.h.Current(); !a.nav.ready {
		if p, ok := a.resolve(e.Address); ok && !p.list && p.inboxAt() < 0 {
			return p.ref
		}
	}
	return a.groups[0].sessions[0].ref
}

// resolve is the place an address names, if it is one of this daemon's.
func (a *App) resolve(addr string) (navPlace, bool) {
	kind, ref := parseAddress(addr)
	switch kind {
	case addressList:
		return a.home(), true
	case addressInbox:
		p := a.screen().base()
		p.layers = []layer{{"inbox", "", a.returnToInbox}}
		return p, a.CanInbox()
	case addressSession:
		ref, ok := a.liveRef(ref)
		return navPlace{ref: ref}, ok
	}
	return navPlace{}, false
}

// home is the list, on the desktop with the first session.
func (a *App) home() navPlace {
	p := navPlace{list: true, ref: a.selected}
	for _, g := range a.groups {
		for _, s := range g.sessions {
			if !s.s.Gone {
				p.ref = s.ref
				return p
			}
		}
	}
	return p
}

// liveRef is ref as the daemon lists it: a session, or a goal's.
func (a *App) liveRef(ref Ref) (Ref, bool) {
	g := a.groupNode(ref.Group)
	if g == nil {
		return ref, false
	}
	for _, s := range g.sessions {
		if !s.s.Gone && sessionName(s.ref.Session) == sessionName(ref.Session) {
			return s.ref, true
		}
	}
	for _, s := range g.sessions {
		for _, gl := range s.s.Goals {
			if ref.Session == goalPrefix+gl.Name {
				return ref, true
			}
		}
	}
	return ref, false
}

// navInit takes up the history as the page finds it: a first visit, a link, a
// bookmark, or a reload in the middle of it.
func (a *App) navInit() {
	n := &a.nav
	n.ready = true
	e := n.h.Current()
	p, ok := a.resolve(e.Address)
	if !e.Ours || e.Index < 0 || e.Index > maxIndex {
		e.Index, e.Depth = 0, 0
	}
	n.reach(e.Index)
	n.cur = e.Index
	if !ok {
		p = a.home()
		defer func() { n.note = noSuchPlace }()
	}
	if e.Depth > 0 && e.Depth <= e.Index {
		// What was open over the session is gone with the page.
		a.navShow(p)
		n.entries[n.cur] = navEntry{a.screen(), true}
		n.travel(a.now(), n.cur-e.Depth, true)
		return
	}
	if n.cur == 0 && len(p.layers) > 0 {
		n.put(p.base()) // the inbox by its address: under it is the list
		n.entries[0].list = true
		n.h.Replace(n.entries[0].entry(0))
	} else {
		n.put(p)
	}
	a.navShow(p)
}

// navPop is popstate: the history is at e now. UI thread.
func (a *App) navPop(e HistoryEntry) {
	n := &a.nav
	n.backAt = time.Time{}
	if !n.ready {
		return // navInit reads where it is
	}
	if !e.Ours || e.Index < 0 || e.Index > maxIndex {
		a.navTyped(e)
		return
	}
	n.reach(e.Index)
	mv := n.move
	n.move = nil
	if mv != nil && mv.to == e.Index {
		from := n.cur
		n.cur = e.Index
		if n.entries[n.cur].known {
			return
		}
		p, ok := a.placeAt(n.cur, e)
		switch {
		case !ok && mv.pure:
			a.navArrive(e, from, -1)
			return
		case !ok:
			p = a.home()
		case mv.pure && !a.samePlace(p, a.screen()):
			a.navShow(p)
		}
		n.entries[n.cur] = navEntry{p, true}
		return
	}
	if e.Index == n.cur {
		return
	}
	origin, dir := n.cur, 1
	if e.Index < n.cur {
		dir = -1
	}
	if mv != nil && mv.to < 0 {
		origin = mv.origin
	}
	n.cur = e.Index
	a.navArrive(e, origin, dir)
}

// navArrive shows the current entry, reached in direction dir from origin. One
// that has nothing to show, or what shows already, is passed over.
func (a *App) navArrive(e HistoryEntry, origin, dir int) {
	n := &a.nav
	p, ok := a.placeAt(n.cur, e)
	if !ok && n.cur == 0 {
		p, ok = a.home(), true
		n.put(p)
	}
	if ok && !a.samePlace(p, a.screen()) {
		n.entries[n.cur] = navEntry{p, true}
		a.navShow(p)
		return
	}
	to := n.cur + dir
	switch {
	case dir < 0 && n.cur == 0:
		n.entries[0] = navEntry{p, true}
		n.h.Go(-1) // leaves koto
		return
	case dir > 0:
		// Only known ones are sure to be there; without any, back to where the
		// user was.
		for to < len(n.entries) {
			if q, ok := a.placeAt(to, HistoryEntry{Depth: 1}); ok && !a.samePlace(q, a.screen()) {
				break
			}
			to++
		}
		if to == len(n.entries) {
			n.travel(a.now(), origin, false)
			return
		}
	}
	n.move = &travel{to: -1, origin: origin, since: a.now()}
	n.h.Go(to - n.cur)
}

// placeAt is entry i's place, if it can be shown. e is what the browser has of
// it, for one from before a reload.
func (a *App) placeAt(i int, e HistoryEntry) (navPlace, bool) {
	en := a.nav.entries[i]
	if !en.known {
		if e.Depth > 0 {
			return navPlace{}, false
		}
		return a.resolve(e.Address)
	}
	p := en.navPlace
	if _, ok := a.liveRef(p.ref); !ok {
		if !p.list {
			return p, false
		}
		p.ref = a.home().ref
	}
	open := a.layers()
	for _, l := range p.layers {
		if l.reopen == nil && !slices.ContainsFunc(open, l.is) {
			return p, false
		}
	}
	return p, true
}

// navTyped is an address typed or followed in the open page: the browser made
// an entry of its own for it, which becomes the app's next step.
func (a *App) navTyped(e HistoryEntry) {
	n := &a.nav
	n.move, n.step = nil, navAuto
	n.cur++
	n.reach(n.cur)
	p, ok := a.resolve(e.Address)
	if !ok {
		p = a.home()
		if !a.mobile {
			p = a.screen().base()
		}
	}
	n.put(p)
	a.navShow(p)
	if !ok {
		n.note = noSuchPlace
	}
}

// navShow puts p on the screen. It selects, opens and closes, nothing else:
// no address and no step of the history sends, answers, creates or deletes.
func (a *App) navShow(p navPlace) {
	n := &a.nav
	n.hopIdx, n.step, n.hop, n.note = -1, navAuto, false, ""
	if a.mobile {
		a.mobileChat = !p.list
	}
	if !(a.mobile && p.list) && p.ref != a.selected {
		a.show(p.ref)
	}
	open := a.layers()
	for i := len(open) - 1; i >= 0; i-- {
		if !slices.ContainsFunc(p.layers, open[i].is) {
			a.closeLayer(open[i])
		}
	}
	for _, l := range p.layers {
		if !slices.ContainsFunc(open, l.is) && l.reopen != nil {
			l.reopen()
		}
	}
}

// HistoryNote is the line over the list about an address that leads nowhere.
func (a *App) HistoryNote() string { return strings.TrimSpace(a.nav.note) }
