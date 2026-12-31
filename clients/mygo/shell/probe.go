package shell

import (
	"maps"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// Snapshot is the UI state as the e2e driver reads it (window.__kotoState
// under the e2e build tag) and tests assert it: no OCR of the canvas.
type Snapshot struct {
	Layout     string      `json:"layout"`
	Width      float32     `json:"width"`
	Zoom       float32     `json:"zoom"`
	Link       string      `json:"link"`
	Loaded     bool        `json:"loaded"`
	Groups     []SnapGroup `json:"groups"`
	Selected   string      `json:"selected"`
	Running    bool        `json:"running"`
	Draft      string      `json:"draft"`
	Composer   [4]float32  `json:"composer"`    // the message box, x y w h in window DIPs (last frame)
	Inbox      [4]float32  `json:"inbox"`       // the inbox view, x y w h in window DIPs (last frame); zero when closed
	InboxItems []SnapInbox `json:"inbox_items"` // what the inbox holds, open or not
	InboxOnly  string      `json:"inbox_only"`  // the inbox's filters, "" all: group, type, severity
	InboxKind  string      `json:"inbox_kind,omitempty"`
	InboxSev   string      `json:"inbox_sev,omitempty"`
	InboxNote  string      `json:"inbox_note"` // the notice under its list
	// InboxChips is where the filter's controls were last frame: "group/"
	// (All), "group/<name>", "type/decide", "sev/high" and the like, "more"
	// (phone: opens severity and group), "elsewhere", "reset" and "clear".
	InboxChips  map[string][4]float32 `json:"inbox_chips,omitempty"`
	UsageLine   []SnapText            `json:"usage_line"` // the texts under the message box
	Messages    []SnapMessage         `json:"messages"`
	Queue       []SnapQueued          `json:"queue,omitempty"` // the prompts that wait, then the one that starts
	Thumbs      int                   `json:"thumbs"`
	Viewer      string                `json:"viewer"`
	ViewerPath  string                `json:"viewer_path"`
	ViewerMime  string                `json:"viewer_mime"`
	Confirm     string                `json:"confirm"`
	ConfirmBtn  [4]float32            `json:"confirm_btn"`      // its Open button
	Links       []SnapLink            `json:"links"`            // the links drawn, x y w h in content DIPs (last frame)
	New         *SnapNew              `json:"new,omitempty"`    // the open new-session form
	Delete      *SnapDelete           `json:"delete,omitempty"` // the open delete dialog
	Clear       *SnapDelete           `json:"clear,omitempty"`  // the open clear dialog
	Conf        *SnapConf             `json:"conf,omitempty"`   // the open configuration form
	Attached    string                `json:"attached"`
	Place       string                `json:"place"`           // the location chip: "asking", why there is none, or the place as it goes
	Voice       *SnapVoice            `json:"voice,omitempty"` // voice messages, where there is an engine
	AttachErr   string                `json:"attach_error"`
	AttachStill bool                  `json:"attach_still"`     // the attachment has its preview picture
	Upload      *SnapUpload           `json:"upload,omitempty"` // the video on its way
	Error       string                `json:"error"`
	NavNote     string                `json:"nav_note"` // over the list: an address that leads nowhere
	Usage       map[string]any        `json:"usage,omitempty"`
	Status      string                `json:"status"`      // the selected session's header status (state.go rule)
	StatusNeed  float32               `json:"status_need"` // the width the desktop header's status needs
	Cards       []SnapCard            `json:"cards"`       // every session, whatever is folded
	Tree        []SnapRow             `json:"tree"`        // the list's rows, top down (empty while a search shows)
	Pinned      []string              `json:"pinned"`      // the pinned sessions, first pinned first
	Group       string                `json:"group"`       // phone: the group the list shows
	GroupMenu   []string              `json:"group_menu"`  // phone: the groups in the open menu, top down
	// Rects are the marked elements' boxes, x y w h in content DIPs, only
	// after MeasureLayout (layout.go).
	Rects map[string][4]float32 `json:"rects,omitempty"`
}

// SnapVoice is what voice messages are at: the seconds of the one being spoken,
// and those on their way.
type SnapVoice struct {
	Recording bool     `json:"recording"`
	Locked    bool     `json:"locked"`
	Full      bool     `json:"full"` // at the limit: it waits for Send or Cancel
	Seconds   float64  `json:"seconds"`
	Hint      string   `json:"hint"`
	Notes     []string `json:"notes"`
}

// SnapNew is the new-session form.
type SnapNew struct {
	Group string `json:"group"`
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
	Busy  bool   `json:"busy,omitempty"`
}

// SnapConf is the configuration form: what the daemon has, and what a save
// would send.
type SnapConf struct {
	Group   string            `json:"group"`
	Loading bool              `json:"loading,omitempty"`
	Busy    bool              `json:"busy,omitempty"`
	Has     map[string]string `json:"has"`
	Set     map[string]string `json:"set"`
	Restart bool              `json:"restart,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// SnapDelete is the delete or the clear dialog; Live is what keeps the session in use.
type SnapDelete struct {
	Ref   string   `json:"ref"`
	Live  []string `json:"live,omitempty"`
	Error string   `json:"error,omitempty"`
	Busy  bool     `json:"busy,omitempty"`
}

// SnapInbox is an inbox item; Buttons is where its card's buttons were last
// frame, by action (allow, deny, opt/1, answer, dismiss, session, ...), while
// the view shows.
type SnapInbox struct {
	Kind    string                `json:"kind"`
	ID      string                `json:"id"`
	Group   string                `json:"group"`
	Session string                `json:"session"`
	Title   string                `json:"title"`
	Status  string                `json:"status,omitempty"` // of an answer: "sending", what was decided, or "failed: why"
	Buttons map[string][4]float32 `json:"buttons,omitempty"`
}

// SnapLink is a drawn link, or one of its runs; Box is around all its lines.
type SnapLink struct {
	Text   string     `json:"text"`
	Target string     `json:"target"`
	Box    [4]float32 `json:"box"`
}

// SnapText is a drawn text: its box, x y w h in window DIPs (last frame),
// and the width its font needs. A smaller box cuts it.
type SnapText struct {
	Text string     `json:"text"`
	Box  [4]float32 `json:"box"`
	Need float32    `json:"need"`
}

// SnapGroup is a tree group and its session names.
type SnapGroup struct {
	Name     string   `json:"name"`
	Sessions []string `json:"sessions"`
}

// SnapMessage is a chat entry of the selected session.
type SnapMessage struct {
	T         string `json:"t"`
	Role      string `json:"role,omitempty"`
	Text      string `json:"text"`
	ImageMime string `json:"image_mime,omitempty"`
	Thumb     bool   `json:"thumb,omitempty"`
	// Images are the message's images: loading, shown or failed.
	Images []SnapImage `json:"images,omitempty"`
	Videos []SnapVideo `json:"videos,omitempty"`
}

// SnapQueued is a waiting prompt of the selected session.
type SnapQueued struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Image    bool   `json:"image,omitempty"`
	Starting bool   `json:"starting,omitempty"`
}

// SnapImage is an image of an agent message; Box is where it was last
// frame, x y w h in content DIPs.
type SnapImage struct {
	Path   string     `json:"path"`
	State  string     `json:"state"`
	Reason string     `json:"reason,omitempty"`
	Box    [4]float32 `json:"box"`
	Retry  [4]float32 `json:"retry"` // the Retry button of a failed one
}

// SnapRow is a row of the list's tree that shows: its key (g/group,
// s/group/session, o/group/goal, j/group/session, job/<parent key>/<id>), how
// deep it is, its status and whether it is folded.
type SnapRow struct {
	Key    string `json:"key"`
	Depth  int    `json:"depth"`
	Kind   string `json:"kind,omitempty"`
	Chip   string `json:"chip,omitempty"`
	Folded bool   `json:"folded,omitempty"`
	Queued int    `json:"queued,omitempty"` // the prompts that wait, folded in what it hides too
}

// SnapVideo is a video of an agent message: idle, loading, playing, paused,
// ended or failed. The boxes are x y w h in content DIPs, last frame.
type SnapVideo struct {
	Path   string     `json:"path"`
	State  string     `json:"state"`
	Reason string     `json:"reason,omitempty"`
	Box    [4]float32 `json:"box"` // the tile, or the picture once open
	Toggle [4]float32 `json:"toggle"`
	Seek   [4]float32 `json:"seek"`
	Mute   [4]float32 `json:"mute"`
	Pos    float64    `json:"pos"`
	Dur    float64    `json:"dur"`
	Muted  bool       `json:"muted"`
	Hidden bool       `json:"hidden"` // scrolled away or under a dialog
}

// SnapCard is one session, in a row or not: its bucket, status and open
// decisions.
type SnapCard struct {
	Ref     string `json:"ref"`
	Title   string `json:"title"`
	Bucket  string `json:"bucket"` // working / settled
	Kind    string `json:"kind"`   // rowStatus kind: decision running goal age new
	Chip    string `json:"chip"`
	Pending int    `json:"pending,omitempty"`
	Meta    string `json:"meta,omitempty"` // the group's model · effort as the row shows it (ModelEffort)
}

// SnapUpload is the video on its way, in bytes.
type SnapUpload struct {
	Sent int64 `json:"sent"`
	Size int64 `json:"size"`
}

// Snapshot returns the state the last frame showed. UI thread.
func (a *App) Snapshot() Snapshot {
	s := Snapshot{Rects: a.rects, Layout: a.Layout(), Width: a.width, Zoom: a.zoom.Value(), Link: a.link, Loaded: a.loaded, Running: a.running(),
		Draft: a.draft, Thumbs: a.ThumbCount(), Viewer: a.ViewerState(), Attached: a.Attached(), Place: a.placeState(),
		AttachErr: a.attachErr, Error: a.errText, NavNote: a.HistoryNote(), Composer: [4]float32{a.composerBox.X, a.composerBox.Y, a.composerBox.W, a.composerBox.H}}
	s.Voice = a.snapVoice()
	s.AttachStill = a.attach != nil && a.attach.bmp != nil
	if u := a.uploading; u != nil {
		s.Upload = &SnapUpload{u.sent, u.size}
	}
	s.UsageLine = append(s.UsageLine, a.usageLine...)
	s.Links = append(s.Links, a.links...)
	if a.inboxOpen {
		s.Inbox = [4]float32{a.inboxBox.X, a.inboxBox.Y, a.inboxBox.W, a.inboxBox.H}
		s.InboxKind, s.InboxSev = a.inboxKind, a.inboxSev
		s.InboxOnly, s.InboxNote, s.InboxChips = a.inboxOnly, a.inboxNotice, map[string][4]float32{}
		for name, r := range a.inboxChips {
			s.InboxChips[name] = [4]float32{r.X, r.Y, r.W, r.H}
		}
	}
	for _, it := range a.inbox {
		si := SnapInbox{Kind: it.Kind, ID: it.ID, Group: it.Group, Session: it.Session, Title: it.Title}
		if st := a.inboxSent[inboxKey(it)]; st != nil {
			switch {
			case st.busy:
				si.Status = "sending"
			case st.err != "":
				si.Status = "failed: " + st.err
			default:
				si.Status = st.done
			}
		}
		if a.inboxOpen {
			si.Buttons = map[string][4]float32{}
			for name, r := range a.inboxHits[inboxKey(it)] {
				si.Buttons[name] = [4]float32{r.X, r.Y, r.W, r.H}
			}
		}
		s.InboxItems = append(s.InboxItems, si)
	}
	if f := a.newSess; f.open {
		s.New = &SnapNew{f.group, f.name, f.err, f.busy}
	}
	if d := a.delSess; d.open {
		s.Delete = &SnapDelete{d.ref.String(), a.liveWork(d.ref), d.err, d.busy}
	}
	if d := a.clr; d.open {
		s.Clear = &SnapDelete{d.ref.String(), a.busyWith(d.ref), d.err, a.clearing[d.ref]}
	}
	if f := a.conf; f != nil && f.open {
		set, restart, _, err := f.changes()
		msg := f.err
		if err != nil {
			msg = err.Error()
		}
		s.Conf = &SnapConf{f.group, f.loading, f.busy, maps.Clone(f.orig), set, restart && a.vmUp(f.group), msg}
	}
	if a.confirmOpen {
		s.Confirm = plainAddress(a.confirmURL)
		s.ConfirmBtn = [4]float32{a.confirmBox.X, a.confirmBox.Y, a.confirmBox.W, a.confirmBox.H}
	}
	if v := a.view; v != nil {
		s.ViewerPath, s.ViewerMime = v.path, v.mime
	}
	for _, g := range a.groups {
		sg := SnapGroup{Name: g.g.Name, Sessions: []string{}}
		for _, n := range g.sessions {
			sg.Sessions = append(sg.Sessions, n.ref.Session)
		}
		s.Groups = append(s.Groups, sg)
	}
	if a.hasSel {
		s.Selected = a.selected.String()
		s.Status, _ = a.SessionStatus(a.selected)
		s.StatusNeed = a.statusNeed
	}
	for _, cd := range a.cards() {
		kind, txt := a.rowStatus(cd)
		b := "settled"
		if cd.st.Working() {
			b = "working"
		}
		s.Cards = append(s.Cards, SnapCard{Ref: cd.s.ref.String(), Title: cd.title, Bucket: b, Kind: kind, Chip: txt, Pending: cd.st.Pending,
			Meta: ModelEffort(a.group(cd.s.ref.Group))})
	}
	s.Tree = a.shownRows()
	for _, n := range a.pinnedSessions() {
		s.Pinned = append(s.Pinned, n.ref.String())
	}
	if a.mobile {
		s.Group = a.shownGroup()
	}
	if a.groupMenuShows() {
		s.GroupMenu = append(s.GroupMenu, a.menu.order...)
	}
	if ch := a.current(); ch != nil {
		for _, it := range ch.items {
			m := SnapMessage{T: it.T, Role: it.Role, Text: shownText(it), ImageMime: it.ImageMime,
				Thumb: it.thumb != nil && it.thumb.bmp != nil}
			if it.T == backend.EvTool {
				m.Text = it.Name + " " + it.Summary
			}
			m.Images = snapImages(it)
			m.Videos = a.snapVideos(it)
			s.Messages = append(s.Messages, m)
		}
		for _, p := range ch.queue.list {
			s.Queue = append(s.Queue, SnapQueued{p.ID, p.Text, p.Image, false})
		}
		if p := ch.queue.start; p != nil {
			s.Queue = append(s.Queue, SnapQueued{p.ID, p.Text, p.Image, true})
		}
		if ch.hasUse {
			s.Usage = map[string]any{"ctx_pct": ch.usage.CtxPct, "tokens_in": ch.usage.TokensIn}
		}
	}
	return s
}

// SetDraft replaces the composer text. UI thread.
func (a *App) SetDraft(s string) { a.draft = s }

// Submit sends the composer (Send, or Steer while a turn runs) as the
// Send button does. UI thread.
func (a *App) Submit() { a.submit() }

// ClickLink follows target as a click on it in the chat does: an https URL
// opens with OpenExternal, http asks first, a workspace path opens the
// viewer. The click happens on the next frame, which has a ui.Context.
// It reports whether target is a link at all. UI thread.
func (a *App) ClickLink(target string) bool {
	sp := DetectLinks(target)
	if len(sp) != 1 || sp[0].Kind == LinkPlain {
		return false
	}
	a.pendingLink = &sp[0]
	return true
}

// ConfirmLink answers the http confirmation: open or cancel. UI thread.
func (a *App) ConfirmLink(open bool) {
	if !a.confirmOpen {
		return
	}
	if open {
		u := a.confirmURL
		a.openURL(u, false)
	}
	a.confirmURL, a.confirmOpen = "", false
}

// CloseViewer closes the file viewer. UI thread.
func (a *App) CloseViewer() { a.closeViewer() }

// runPending performs the clicks queued by ClickLink and ConfirmLink.
func (a *App) runPending(c *ui.Context) {
	if sp := a.pendingLink; sp != nil {
		a.pendingLink = nil
		a.followLink(*sp, sp.Text, false)
	}
	if u := a.pendingOpen; u != "" {
		a.pendingOpen = ""
		c.OpenURL(u)
	}
}

// TogglePanel shows or hides the desktop right panel as the top bar's
// Context panel button does. UI thread.
func (a *App) TogglePanel() { a.panelOpen = !a.panelOpen }

// OpenSheet opens the mobile thread's context sheet as the action pill's
// Context button does. UI thread.
func (a *App) OpenSheet() { a.mSheet = true }

// MobileTabSet switches the mobile list screen's tab bar (chats, stats,
// settings) as a tap on the tab does. UI thread.
func (a *App) MobileTabSet(t string) { a.mobileTab = t }

// OpenAll opens every row of the tree that holds others, as a tap on each
// chevron does. UI thread.
func (a *App) OpenAll() {
	var walk func(n *treeNode)
	walk = func(n *treeNode) {
		if n.hasChildren() && a.folded(n.key) {
			a.toggleFold(n.key)
		}
		for _, k := range n.kids {
			walk(k)
		}
	}
	for _, g := range a.groups {
		walk(a.buildTree(g))
	}
}

// StretchUndo gives dismissals d more to be undone, for pictures of a slow
// headless browser. Only the e2e build calls it.
func (a *App) StretchUndo(d time.Duration) { a.inboxUndo.more = d }
