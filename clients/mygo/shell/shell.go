// Package shell is the koto MyGo client's UI: a tree of groups, sessions,
// goals and jobs on the left, the selected session's chat on the right, a
// message bar, a ctx/usage chip and a status line, mirroring koto-tui.
//
// All state lives in App and is only touched on the UI thread. Backend
// calls run on goroutines and hand their results back through post, which
// the window wires to mygo.Window.Update and tests to a queue they drain.
package shell

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// Ref names one session.
type Ref struct{ Group, Session string }

// String is "group/session"; the daemon's default session ("") shows as
// "default", as in koto-tui.
func (r Ref) String() string { return r.Group + "/" + sessionName(r.Session) }

// sessionName is how a session is shown: "" is the default session.
func sessionName(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

type sessionNode struct {
	ref Ref
	s   backend.Session
}

type groupNode struct {
	g        backend.Group
	sessions []*sessionNode
}

// item is a chat entry: a message, or a tool call (T == "tool").
type item struct {
	backend.Event
	toolOpen bool
	thumb    *thumb          // a sent image, for a user msg with image_mime
	slots    []*picSlot      // an agent message's images, in order (chatimage.go)
	videos   []*videoSlot    // and its videos (chatvideo.go)
	voice    []float32       // the bars of a message that was spoken (voice.go)
	kept     kept            // what its text parsed to (chatlog.go)
	row      rowBox          // where its row of the log is
	looked   int             // how much of its text was looked through for images (findImages)
	names    bool            // that much may name an image
	grows    strings.Builder // Text while deltas come (grow)
}

type chat struct {
	items    []*item
	byID     map[string]*item
	usage    backend.Event
	hasUse   bool
	turn     string
	streamID string          // assistant message being streamed in the running turn
	sentImgs []backend.Image // images sent, waiting for their echo
	stats    backend.Stats   // live indicators (EvStats)
	tokHist  []float64       // the group's tok/s, one sample per stats frame
	hasStats bool
	statsAt  time.Time  // when stats came; zero: before the connection dropped
	usageAt  time.Time  // the same of usage
	ctxStats bool       // the context fill of stats is newer than usage's
	speedAt  time.Time  // of the last tokHist sample
	queue    queueState // what waits for the running turn (queue.go)
	// rows are the log's rows of the first rowsOf items (logRows).
	rows   []logRow
	rowsOf int
	rowsOK bool
	// loaded: its transcript came (transcript.go). slow: it takes long enough
	// to say so. histErr is why it did not come, as shown.
	loaded, slow bool
	histErr      string
	older        olderPages
	// pics: a message has images, whose places are kept (placeUnbuilt).
	pics bool
}

// App is the UI state.
type App struct {
	be   backend.Backend
	post func(func())
	ctx  context.Context

	groups   []*groupNode
	loaded   bool
	selected Ref
	hasSel   bool
	chats    map[Ref]*chat
	draft    string
	// composerBox is where the message box was last frame (Snapshot).
	composerBox ui.Rect
	// caretEnd puts the caret behind the draft once (unsend).
	caretEnd bool
	// keyboard follows the phone's on-screen keyboard (keepKeyboard).
	keyboard touchKeyboard
	// usageLine is the usage line as last drawn, usageW the window width it
	// was laid out for.
	usageLine []SnapText
	usageW    float32
	fleet     fleet // stats.go
	limits    limits
	host      host
	// groupStats are the groups' numbers by name, statsPick the group that the
	// Stats view shows, "" for all, and statsMenu its open menu.
	groupStats  map[string]*groupStats
	statsPick   string
	statsMenu   bool
	statsScroll dragScroll
	watched     []backend.SessionRef // what the Stats view asked for
	chatStats   int8                 // the open chat's numbers: 0 nothing said yet, 1 wanted, -1 not (watchStats)
	errText     string
	sidebarW    float32

	subRef    Ref
	subCancel context.CancelFunc
	link      string // backend / connection state for the status line
	logout    func() // status line menu "Log out"; nil hides the menu
	menuOpen  bool

	// Mobile layout (window narrower than MobileWidth): one panel at a
	// time, the tree or the chat, and app-level drag-to-scroll.
	mobile     bool
	mobileChat bool
	treeScroll dragScroll
	chatScroll dragScroll

	// Links: the file viewer, and a URL waiting for confirmation.
	view        *fileView
	viewOpen    bool
	confirmURL  string
	confirmOpen bool
	confirmWhy  []string // why it asks
	confirmBox  ui.Rect  // its Open button last frame (Snapshot)
	opener      func(url string, gesture bool)
	tap         linkTap
	links       []SnapLink // the links drawn in this frame

	// Images: the attachment in the composer, its last error, and the
	// file picker (nil where there is none).
	attach        *attachment
	attachErr     string
	picker        Picker
	camera        Picker                        // phone: "Camera" next to the file picker
	attachMenu    bool                          // the attach menu is open: file, camera, location
	place         *place                        // the place in the composer (place.go)
	videoKit      VideoKit                      // nil: pictures only (attachvideo.go)
	makeSmaller   shrinkFunc                    // attach.go
	checking      *videoCheck                   // a picked file that is looked at
	uploading     *upload                       // the video on its way
	locate        Locator                       // nil: no location in the attach menu
	inbox         []backend.InboxItem           // the operator inbox (EvInbox)
	inboxOpen     bool                          // the inbox view shows (center column, or the phone's screen)
	inboxBox      ui.Rect                       // the inbox view last frame (Snapshot, layout tests)
	inboxHits     map[string]map[string]ui.Rect // its cards' buttons last frame (Snapshot)
	inboxScroll   dragScroll                    // the list's scroll, kept while the view is closed
	inboxOrder    []string                      // the cards as last drawn, and the one held in place (inboxHold)
	inboxAnchor   string
	inboxAnchorY  float32
	inboxText     map[string]*string    // typed text per item key (askDraft)
	inboxSent     map[string]*inboxSent // answers under way, by item key (inbox_answer.go)
	inboxFull     map[string]bool       // tool inputs opened in full
	inboxNotice   string                // about an item that is gone, below the list
	inboxAt       map[string]cardAt     // where each card was last frame (inboxWatch); nil until laid out
	inboxAtNext   map[string]cardAt
	inboxListY    float32
	inboxKind     string // the inbox filter: type, severity, group, "" all (inbox_filter.go)
	inboxSev      string
	inboxOnly     string
	inboxMore     bool // phone: severity and group are open
	inboxBack     bool // a session was opened out of the inbox: coming back keeps the filters
	inboxClearing bool
	inboxChips    map[string]ui.Rect // the chips, the other-groups line and Clear last frame (Snapshot)
	inboxChipX    ui.ScrollState
	inboxChipAt   time.Time            // when the chips were last dragged
	inboxRows     map[string]time.Time // phone: the rows opened to a card, and when (inbox_swipe.go)
	inboxSwipe    inboxSwipe           // the finger on the list
	inboxLater    *[]backend.InboxItem // a snapshot that waits until the finger is off its row
	inboxUndo     inboxUndoing         // notes dismissed, not sent yet

	// Images of agent messages (chatimage.go): the pictures that hold
	// pixels and their bytes, the loads under way, the ones near the screen
	// in this frame, the frame's number; when the log opened and what it
	// held last frame.
	imgShown  []*picture
	imgBytes  int
	imgBusy   int
	imgNear   []*picture
	imgFrame  uint64
	logOpened time.Time
	logStep   [2]int

	// The platform's video player and what it has open (chatvideo.go).
	player VideoPlayer
	video  *video

	// Hooks for the e2e driver and tests: a link click for the next frame
	// (ClickLink), a confirmed http URL to open, the last frame's width.
	pendingLink *LinkSpan
	pendingOpen string
	width       float32

	// zoom is the content zoom (ctrl/cmd + - 0, pinch); deskChat the
	// desktop chat log's scroll, for zooming around the pointer.
	zoom     *Zoom
	deskChat dragScroll
	// logFrame counts the frames of the chat log; parses the messages parsed
	// for it, for the tests.
	logFrame uint64
	parses   int

	// The shared terminal (term.go): shown instead of the chat while
	// termOpen; term is attached to the selected session's tmux session.
	term              *termPane
	termOpen          bool
	termAttachPending bool
	termFocus         bool
	termSplit         float32 // desktop: chat width, percent
	termSplitM        float32 // mobile: chat height, percent

	// activity is every group's live phase (indicators.go); clock, when
	// set, stands in for time.Now in tests.
	activity map[string]actInfo
	clock    func() time.Time

	// Desktop layout (desk.go): the sidebar hidden, the right panel shown,
	// the sidebar's search.
	hideSide  bool
	panelOpen bool // the right panel (context, lineage); closed by default

	// The session tree (tree.go): the opened rows, latest last, and where
	// they are kept; the order last shown, kept while treeHeld.
	opened    []string
	store     Store
	treeOrder map[string][]string
	treeHeld  bool
	// listPressed: a finger is on a row of the phone's list.
	listPressed bool

	// Sessions created and deleted here (sessions.go).
	newSess    newSession
	delSess    delSession
	clr        clrSession
	clearing   map[Ref]bool // the clears under way, their dialog open or not
	changes    map[Ref]*change
	born       map[Ref]float64 // when a session was created here: without messages it is as recent as that
	settle     func(time.Duration) <-chan time.Time
	conf       *groupConf // the open configuration form (groupconfig.go), else nil
	focusDraft bool       // the message box takes the focus in the next frame
	// Messages that did not go and wait for an empty message box (takeBack);
	// queueScroll is the scroll of the waiting prompts.
	kept        map[Ref][]refused
	queueScroll dragScroll

	search string

	// Mobile layout (view_mobile.go): the bottom tab, the search field
	// shown, the context sheet.
	mobileTab string // "" (chats), "stats" or "settings"
	mSearch   bool
	mSheet    bool

	voice voiceState // voice messages (voice.go)

	mode modeState // the change of a session's mode (sessmode.go)

	menu groupMenu // the phone's group and its menu (groupmenu.go)
	pins pinState  // pins.go

	nav      navState // the browser's history (nav.go)
	sessMenu bool     // the desktop header's session menu is open

	rects      map[string][4]float32 // layout marks of the last frame (MeasureLayout, layout.go)
	statusNeed float32               // the width the desktop header's status needs (Snapshot)
	tel        measure               // telemetry.go
}

// New returns the UI state for be. post must run fn on the UI thread and
// then redraw.
func New(be backend.Backend, post func(func())) *App {
	a := &App{be: be, post: post, ctx: context.Background(), chats: map[Ref]*chat{}, sidebarW: sidebarWidth, link: "mock backend", chatScroll: dragScroll{follow: true}, deskChat: dragScroll{follow: true}, zoom: NewZoom(nil), termSplit: 50, termSplitM: 45, activity: map[string]actInfo{}, imgFrame: 1, settle: time.After, makeSmaller: backend.Image.Smaller}
	a.SetHistory(newMemHistory())
	return a
}

// SetZoom has the app use z, shared with the login screen and kept in its
// Store. New gives it a zoom in memory.
func (a *App) SetZoom(z *Zoom) {
	if z != nil {
		a.zoom = z
	}
}

// Zoom is the app's zoom.
func (a *App) Zoom() *Zoom { return a.zoom }

// zoomAnchor keeps the content under the pointer in place in the scroll
// container shown under it as the zoom goes from one to to.
func (a *App) zoomAnchor(x, y, from, to float32) {
	switch a.Layout() {
	case "desktop-inbox", "mobile-inbox":
		a.inboxScroll.zoomed(x, y, from, to)
	case "desktop":
		a.deskChat.zoomed(x, y, from, to)
	case "mobile-chat":
		a.chatScroll.zoomed(x, y, from, to)
	case "mobile-tree":
		a.treeScroll.zoomed(x, y, from, to)
	}
}

// Start loads the tree in the background and selects the session the address
// names, else the first one.
// Cancelling ctx ends every subscription.
func (a *App) Start(ctx context.Context) {
	a.ctx = ctx
	a.probeVoice()
	go func() {
		groups, err := a.be.Groups(ctx)
		a.post(func() {
			if err != nil {
				a.errText = err.Error()
				a.tel.fail(telemetry.LoadFailed, err)
				return
			}
			a.setGroups(groups)
			if !a.hasSel && len(a.groups) > 0 && len(a.groups[0].sessions) > 0 {
				a.show(a.firstRef())
			} else if !a.hasSel {
				a.tel.usable() // there is no session to open
			}
		})
	}()
}

// setGroups replaces the groups. UI thread.
func (a *App) setGroups(groups []backend.Group) {
	had := map[string]bool{}
	for _, g := range a.groups {
		had[g.g.Name] = true
	}
	was := a.Sessions()
	nodes := make([]*groupNode, 0, len(groups))
	for _, g := range groups {
		g.Sessions = a.heldModes(g.Name, a.amend(g))
		n := &groupNode{g: g}
		for _, s := range g.Sessions {
			n.sessions = append(n.sessions, &sessionNode{ref: Ref{g.Name, s.Name}, s: s})
		}
		nodes = append(nodes, n)
	}
	// main first, as koto-tui roots its tree at main with the peers below.
	sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].g.Name == "main" && nodes[j].g.Name != "main" })
	a.groups, a.loaded = nodes, true
	a.inboxFilterGone(had)
	a.statsGroupsGone()
	for _, ref := range was {
		if a.group(ref.Group) != nil && !strings.HasPrefix(ref.Session, goalPrefix) && !a.listed(ref) {
			a.forgetSession(ref)
		}
	}
}

// Select shows a session in the chat pane and makes it the subscription.
// The bridge carries one subscription per socket, so switching sessions
// ends the previous one and re-subscribes; the replayed transcript merges
// by id into the chat already on screen. Picking a session, from wherever,
// leaves the inbox view. UI thread only.
func (a *App) Select(ref Ref) {
	a.CloseInbox()
	a.inboxBack = false
	a.nav.step, a.nav.hop, a.nav.note = navPush, false, ""
	a.showGroup(ref.Group)
	a.show(ref)
}

// show is Select without leaving the inbox: the first session, picked by
// the app once the tree loads.
func (a *App) show(ref Ref) {
	if !a.hasSel || a.selected != ref {
		a.errText = "" // it was about the one shown before
		a.pins.err = ""
		a.chatScroll = dragScroll{follow: true} // a new log opens at its end
		a.deskChat = dragScroll{follow: true}
		// An open terminal follows: the next frame attaches the new
		// session's tmux session, as koto-tui's /shell chases the cursor.
		a.detachShell()
		// A place is for the session it was asked in, and so is a late answer.
		a.place = nil
		a.queueScroll = dragScroll{}
	}
	a.selected, a.hasSel = ref, true
	if sn := a.node(ref); sn != nil {
		sn.s.Unread = 0
	}
	_, seen := a.chats[ref]
	ch := a.chatOf(ref)
	if a.subCancel != nil {
		if a.subRef == ref {
			return
		}
		a.subCancel()
		if old := a.chats[a.subRef]; old != nil {
			old.loseQueue()
		}
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.subRef, a.subCancel = ref, cancel
	a.tel.opening(ch, seen)
	a.awaitHistory(ctx, ch)
	go func() {
		events, err := a.be.Subscribe(ctx, ref.Group, ref.Session)
		if err != nil {
			a.post(func() {
				if ctx.Err() == nil { // else another session was picked since
					a.errText = err.Error()
					ch.loaded = true // nothing more comes
					a.tel.fail(telemetry.SubscribeFailed, err)
				}
			})
			return
		}
		for ev := range events {
			a.post(func() { a.apply(ch, ev) })
		}
	}()
}

// apply folds one event into a chat. A msg or tool with a known id updates
// the entry in place (the bridge re-sends a tool with its output, a final
// msg after the deltas, and the transcript after every resubscribe).
// Unknown kinds are ignored, as the contract asks. UI thread only.
func (a *App) apply(ch *chat, ev backend.Event) {
	_, dup := ch.byID[ev.ID]
	a.tel.event(ch, &ev, dup)
	switch ev.T {
	case backend.EvHistory:
		a.setHistory(ch, ev)
	case backend.EvMsg, backend.EvTool:
		if ev.QID != "" {
			a.queueArrived(ch, ev.QID)
		}
		if it, dup := ch.byID[ev.ID]; dup {
			it.Event = ev
			ch.rowsOK, it.looked = false, 0 // its kind or time may be another
			// The bridge may learn a user msg's image_mime only from the
			// line after the prompt, and re-send the msg with it.
			a.echoImage(ch, it)
			return
		}
		it := &item{Event: ev}
		ch.items = append(ch.items, it)
		ch.byID[ev.ID] = it
		a.echoImage(ch, it)
		a.voiceEcho(ch, it)
		if ev.T == backend.EvMsg && ev.Role == backend.RoleAssistant && ch.turn == backend.TurnRunning {
			ch.streamID = ev.ID
		}
	case backend.EvToolGrow:
		if it := ch.byID[ev.ID]; it != nil {
			it.Out = backend.GrowOut(it.Out, ev.Text)
		}
	case backend.EvDelta:
		if it := ch.byID[ev.ID]; it != nil {
			it.grow(ev.Text)
			return
		}
		// The bridge streams a reply as deltas before its final msg.
		it := &item{Event: backend.Event{T: backend.EvMsg, Group: ev.Group, Session: ev.Session,
			ID: ev.ID, Role: backend.RoleAssistant, Text: ev.Text}}
		ch.items = append(ch.items, it)
		ch.byID[ev.ID] = it
		ch.streamID = ev.ID
	case backend.EvInbox:
		a.setInbox(ev.Items)
	case backend.EvActivity:
		a.applyActivity(ev)
	case backend.EvStats:
		if ev.Stats != nil {
			a.setFleet(ev.Stats.TokSAll)
			a.setStats(ch, *ev.Stats)
			a.setGroupStats(ev.Group, *ev.Stats)
		}
	case backend.EvFleet:
		a.applyFleet(ev)
	case backend.EvQueue:
		a.setQueue(ch, ev)
	case backend.EvUsage:
		ch.usage, ch.hasUse, ch.usageAt, ch.ctxStats = ev, true, a.arrival(), false
	case backend.EvTurn:
		ch.turn = ev.State
		if ev.State != backend.TurnRunning {
			ch.streamID = ""
		}
	case backend.EvGroups:
		a.setGroups(ev.Groups)
	case backend.EvCleared:
		if ref := (Ref{ev.Group, ev.Session}); a.node(ref) != nil && !a.clearing[ref] {
			a.emptied(ref)
		}
	case backend.EvErr:
		a.errText = ev.Msg
	}
}

// submit sends the draft, or steers the turn while one runs, or has it wait
// for the turn (submitText). UI thread.
func (a *App) submit() {
	text := a.draft
	if a.submitText(text) {
		a.draft = ""
	}
}

// canSubmit reports whether the composer has something to send.
func (a *App) canSubmit() bool {
	return a.hasSel && !a.attachWaits() && (strings.TrimSpace(a.draft) != "" || a.attach != nil || a.placeReady())
}

// submitText sends text with the attached image and place, or steers the
// running turn with text and place; it reports whether it went. An image
// cannot steer: with one the message waits for the turn to end. UI thread.
func (a *App) submitText(text string) bool {
	if !a.hasSel || a.attachWaits() || (strings.TrimSpace(text) == "" && a.attach == nil && !a.placeReady()) {
		return false
	}
	ref := a.selected
	// Sending shows the end of the log, where the message lands.
	a.chatScroll.toEnd()
	a.deskChat.toEnd()
	steer := a.running() && a.attach == nil
	if !a.running() {
		a.tel.sending(a.chats[ref])
	}
	var img *backend.Image
	at := a.attach
	if at != nil {
		im := at.img
		img = &im
		a.attach, a.attachErr = nil, ""
		if ch := a.chats[ref]; ch != nil && at.video == nil {
			ch.sentImgs = append(ch.sentImgs, im)
		}
	}
	// The place goes as the last line of the text; one still asked for stays
	// behind, and its late answer is dropped.
	body, pl := text, (*place)(nil)
	if a.placeReady() {
		pl = a.place
		body = withPlace(text, newPlaceLine(pl.pos, pl.approx))
	}
	a.place = nil
	if at != nil && at.video != nil {
		a.sendVideo(ref, text, body, at, pl)
		return true
	}
	go func() {
		var err error
		if steer {
			err = a.be.Steer(a.ctx, ref.Group, ref.Session, body)
		} else {
			err = a.be.Send(a.ctx, ref.Group, ref.Session, body, img)
		}
		if err != nil {
			a.post(func() {
				a.errText = err.Error()
				a.unsend(ref, text, at, pl)
				a.tel.fail(telemetry.SendFailed, err)
				a.tel.notSent(a.chats[ref])
			})
		}
	}()
	return true
}

// unsend keeps what failed to go to ref for the message box, which has it
// back at once if that session shows and nothing new is begun there, else
// when both are so (takeBack). UI thread.
func (a *App) unsend(ref Ref, text string, at *attachment, pl *place) {
	if ch := a.chats[ref]; ch != nil && at != nil && at.video == nil {
		ch.sentImgs = slices.DeleteFunc(ch.sentImgs, func(im backend.Image) bool { return &im.Data()[0] == &at.img.Data()[0] })
	}
	if a.kept == nil {
		a.kept = map[Ref][]refused{}
	}
	a.kept[ref] = append(a.kept[ref], refused{text, at, pl})
	a.takeBack()
}

func (a *App) interrupt() {
	ref := a.selected
	go func() {
		if err := a.be.Interrupt(a.ctx, ref.Group, ref.Session); err != nil {
			a.post(func() { a.errText = err.Error(); a.tel.fail(telemetry.InterruptFailed, err) })
		}
	}()
}

// Sessions lists the daemon's sessions, group by group.
func (a *App) Sessions() []Ref {
	var out []Ref
	for _, g := range a.groups {
		for _, s := range g.sessions {
			if !s.s.Gone {
				out = append(out, s.ref)
			}
		}
	}
	return out
}

// NextSession selects the session after the selected one in that order,
// wrapping around, as ctrl+o does in koto-tui. Going on within hopWindow is
// one step of the history: back returns to where the walk began. UI thread only.
func (a *App) NextSession() {
	all := a.Sessions()
	if len(all) == 0 {
		return
	}
	next := all[0]
	if a.hasSel {
		for i, r := range all {
			if r == a.selected {
				next = all[(i+1)%len(all)]
				break
			}
		}
	}
	n, now := &a.nav, a.now()
	on := n.ready && n.hopIdx >= 0 && n.hopIdx == n.cur-len(n.entries[n.cur].layers) && now.Sub(n.hopAt) < hopWindow
	a.Select(next)
	n.hop, n.hopAt = true, now
	if on {
		n.step = navBurst
	}
}

func (a *App) groupNode(name string) *groupNode {
	for _, g := range a.groups {
		if g.g.Name == name {
			return g
		}
	}
	return nil
}

func (a *App) current() *chat {
	if !a.hasSel {
		return nil
	}
	return a.chats[a.selected]
}

func (a *App) running() bool {
	ch := a.current()
	return ch != nil && ch.turn == backend.TurnRunning
}

func (a *App) node(ref Ref) *sessionNode {
	for _, g := range a.groups {
		for _, s := range g.sessions {
			if s.ref == ref {
				return s
			}
		}
	}
	return nil
}

func (a *App) group(name string) *backend.Group {
	for _, g := range a.groups {
		if g.g.Name == name {
			return &g.g
		}
	}
	return nil
}

// kTokens renders 41200 as 41.2k.
func kTokens(n int) string {
	switch {
	case n >= 1000 && n%1000 == 0:
		return fmt.Sprintf("%dk", n/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

// CtxChip is the text of the ctx/usage chip of a "usage" event, as
// "ctx 21% | in 41.2k out 3.1k".
func CtxChip(u backend.Event) string {
	return fmt.Sprintf("ctx %.0f%% | in %s out %s", u.CtxPct, kTokens(u.TokensIn), kTokens(u.TokensOut))
}

// linkLost is the link state of a dropped connection.
const linkLost = "reconnecting"

// linkUp is the one of a connection to koto-web.
const linkUp = "bridge connected"

// SetLink sets the backend/connection part of the status line, such as
// "bridge connected" or "reconnecting". UI thread only.
func (a *App) SetLink(s string) {
	a.tel.link(s)
	if s == linkLost {
		a.loseStats()
		for _, ch := range a.chats {
			ch.loseQueue()
		}
	}
	if a.link == linkLost && s != linkLost {
		a.probeVoice() // it may be another koto-web now
		a.voice.line.Kick()
	}
	a.link = s
}

// SetLogout installs the status line menu's "Log out" action (POST /logout
// and back to the login screen). nil hides the menu. UI thread only.
func (a *App) SetLogout(fn func()) { a.logout = fn }

// MenuOpen reports whether the status line menu is open.
func (a *App) MenuOpen() bool { return a.menuOpen }
