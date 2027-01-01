package shell

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// fakeTab is a browser tab: the page before koto, koto's entries, and moves
// that happen later, each with a popstate, as window.history has them. A
// reload keeps it and starts a new App on it.
type fakeTab struct {
	entries []tabEntry
	cur     int
	queue   []int
	popped  func()
	left    bool     // the user is on the page before koto
	urls    []string // every URL that was ever in an entry of koto
	refuse  bool     // pushState throws, as Safari's does when called too often
}

type tabEntry struct {
	url          string // "" is another site's page
	index, depth int
	ours         bool
}

func newFakeTab(url string) *fakeTab {
	return &fakeTab{entries: []tabEntry{{}, {url: url}}, cur: 1, urls: []string{url}}
}

func (f *fakeTab) URL() (page, fragment string) {
	page, fragment, _ = strings.Cut(f.entries[f.cur].url, "#")
	return
}

func (f *fakeTab) State() (int, int, bool) {
	e := f.entries[f.cur]
	return e.index, e.depth, e.ours
}

func (f *fakeTab) SetState(push bool, index, depth int, ours bool, url string) bool {
	if f.refuse {
		return false
	}
	if push {
		f.entries = append(f.entries[:f.cur+1], tabEntry{})
		f.cur++
	}
	f.entries[f.cur] = tabEntry{url, index, depth, ours}
	f.urls = append(f.urls, url)
	return true
}

func (f *fakeTab) Go(n int) { f.queue = append(f.queue, n) }

// deliver performs the oldest move asked for.
func (f *fakeTab) deliver() bool {
	if len(f.queue) == 0 {
		return false
	}
	to := f.cur + f.queue[0]
	f.queue = f.queue[1:]
	if to < 0 || to >= len(f.entries) || to == f.cur {
		return true
	}
	f.cur = to
	if f.left = f.entries[to].url == ""; !f.left {
		f.popped()
	}
	return true
}

// spyBackend notes every call that changes something.
type spyBackend struct {
	*mock.Mock
	did *[]string
}

func (s spyBackend) note(what string) { *s.did = append(*s.did, what) }

func (s spyBackend) Send(context.Context, string, string, string, *backend.Image) error {
	s.note("send")
	return nil
}
func (s spyBackend) Steer(context.Context, string, string, string) error { s.note("steer"); return nil }
func (s spyBackend) Interrupt(context.Context, string, string) error {
	s.note("interrupt")
	return nil
}
func (s spyBackend) InboxAct(context.Context, backend.InboxAct) error { s.note("inbox"); return nil }
func (s spyBackend) CreateSession(context.Context, string, string) (backend.Created, error) {
	s.note("create")
	return backend.Created{}, nil
}
func (s spyBackend) DeleteSession(context.Context, string, string, bool) error {
	s.note("delete")
	return nil
}
func (s spyBackend) PinGroup(context.Context, string, bool) error {
	s.note("pin")
	return nil
}
func (s spyBackend) PinSession(context.Context, string, string, bool) error {
	s.note("pin")
	return nil
}
func (s spyBackend) SetGroupConfig(context.Context, string, map[string]string, bool) (backend.ConfigSaved, error) {
	s.note("config")
	return backend.ConfigSaved{}, nil
}

type navHarness struct {
	*harness
	tab    *fakeTab
	did    *[]string
	opened *[]string
	now    time.Time
}

var navSizes = []struct {
	name string
	w, h int
}{{"desktop", 1440, 900}, {"phone", 390, 844}}

// openTab loads koto in tab: a first visit, or a reload if it was there.
func openTab(t *testing.T, tab *fakeTab, w, hh int) *navHarness {
	t.Helper()
	did, opened := []string{}, []string{}
	h := &navHarness{harness: &harness{t: t, q: make(chan func(), 4096)}, tab: tab, did: &did, opened: &opened,
		now: time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)}
	be := spyBackend{mock.New(mock.Options{Now: func() time.Time { return h.now }, Files: map[string]backend.File{
		"main/notes/x.md":         {Data: []byte("hello viewer"), Mime: "text/markdown"},
		"researcher/notes/y.md":   {Data: []byte("hello viewer"), Mime: "text/markdown"},
		"main/notes/picture.png":  {Data: pngBytes(t, 40, 30), Mime: "image/png"},
		"builder/notes/unread.md": {Data: []byte("hello viewer"), Mime: "text/markdown"},
	}}), &did}
	h.app = New(be, func(fn func()) { h.q <- fn })
	h.app.clock = func() time.Time { return h.now }
	h.app.SetOpener(func(u string, _ bool) { opened = append(opened, u) })
	h.app.SetLocator(func(func(Position, error)) {})
	th, _ := NewTabHistory(tab, func(fn func()) { fn() }, nil)
	tab.popped, tab.queue = th.Popped, nil
	h.app.SetHistory(th)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.tt = ui.NewTester(h.app.View, w, hh)
	h.app.Start(ctx)
	h.drainUntil("the tree", func() bool { return h.app.loaded && h.app.hasSel })
	h.settleNav()
	return h
}

// settleNav draws and lets the browser answer until nothing moves.
func (h *navHarness) settleNav() {
	h.t.Helper()
	if h.tab.left {
		return
	}
	h.frames(2)
	for i := 0; h.tab.deliver(); i++ {
		if i > 50 {
			h.t.Fatalf("the history does not come to rest at %s, entries %+v", h.where(), h.tab.entries)
		}
		if h.tab.left {
			return
		}
		h.frames(2)
	}
	if n := &h.app.nav; n.move != nil || n.entries[n.cur].entry(n.cur) != h.app.nav.h.Current() || !h.app.samePlace(n.entries[n.cur].navPlace, h.app.screen()) {
		h.t.Fatalf("at rest the history is at %+v, the screen %s, the app thinks %+v (move %+v)", h.app.nav.h.Current(), h.where(), n.entries[n.cur], n.move)
	}
}

// where names what shows: "list" (phone) or the session, then what is over it.
func (h *navHarness) where() string {
	if h.tab.left {
		return "gone"
	}
	p := h.app.screen()
	s := p.ref.String()
	if p.list && h.app.mobile {
		s = "list"
	}
	for _, l := range p.layers {
		s += " " + l.kind
	}
	return s
}

func (h *navHarness) at(what, want string) {
	h.t.Helper()
	h.settleNav()
	if got := h.where(); got != want {
		h.t.Fatalf("%s: at %q, want %q; entries %+v, at %d", what, got, want, h.tab.entries, h.tab.cur)
	}
}

func (h *navHarness) back()    { h.tab.Go(-1); h.settleNav() }
func (h *navHarness) forward() { h.tab.Go(1); h.settleNav() }

// follow is a link or an address typed into the open page.
func (h *navHarness) follow(fragment string) {
	page, _ := h.tab.URL()
	url := page + "#" + fragment
	h.tab.entries = append(h.tab.entries[:h.tab.cur+1], tabEntry{url: url})
	h.tab.cur++
	h.tab.popped()
	h.settleNav()
}

func (h *navHarness) reload() *navHarness {
	h.t.Helper()
	w, hh := 1440, 900
	if h.app.mobile {
		w, hh = 390, 844
	}
	return openTab(h.t, h.tab, w, hh)
}

func (h *navHarness) nothingDone() {
	h.t.Helper()
	if len(*h.did)+len(*h.opened) > 0 {
		h.t.Errorf("the backend was asked to %q, opened %q", *h.did, *h.opened)
	}
}

var (
	navHome   = Ref{"main", "default"}
	navTriage = Ref{"main", "triage"}
	navSignal = Ref{"researcher", "btc-signal"}
)

// pick opens a session as a tap on its row does.
func (h *navHarness) pick(ref Ref) {
	h.app.Select(ref)
	if h.app.mobile {
		h.app.OpenChat()
	}
}

// navDo are the user's steps, by name.
var navDo = map[string]func(h *navHarness){
	"signal":   func(h *navHarness) { h.pick(navSignal) },
	"triage":   func(h *navHarness) { h.pick(navTriage) },
	"home":     func(h *navHarness) { h.pick(navHome) },
	"inbox":    func(h *navHarness) { h.app.ToggleInbox() },
	"viewer":   func(h *navHarness) { h.app.ClickLink("notes/y.md") },
	"terminal": func(h *navHarness) { h.app.ToggleShell() },
	"panel":    func(h *navHarness) { h.app.TogglePanel() },
	"sheet":    func(h *navHarness) { h.app.OpenSheet() },
	"attach":   func(h *navHarness) { h.click("Attach") },
	"menu":     func(h *navHarness) { h.click("Session menu") },
	"stats":    func(h *navHarness) { h.app.MobileTabSet("stats") },
	"pick":     func(h *navHarness) { h.click("Show: All groups") },
	"new":      func(h *navHarness) { h.app.NewSession("main") },
	"delete":   func(h *navHarness) { h.app.AskDelete(navSignal) },
	"conf":     func(h *navHarness) { h.app.EditGroup("researcher") },
	"confirm":  func(h *navHarness) { h.app.ClickLink("http://example.com/") },
	"note":     func(h *navHarness) { h.app.Select(navTriage); h.app.inboxBack = true; h.app.OpenChat() },
}

// Every chain, walked down by the user's steps and back up by the browser, by
// the app's own Back and by Escape: each back is one step, none is dead, and
// after the last one only the browser leaves koto.
func TestBackWalksUp(t *testing.T) {
	const h0, sig = "main/default", "researcher/btc-signal"
	for _, c := range []struct {
		size  string
		steps string
		want  []string // from the first screen on
	}{
		{"phone", "signal viewer", []string{"list", sig, sig + " viewer"}},
		{"phone", "signal sheet conf", []string{"list", sig, sig + " sheet", sig + " sheet conf"}},
		{"phone", "signal sheet delete", []string{"list", sig, sig + " sheet", sig + " sheet delete"}},
		{"phone", "signal attach", []string{"list", sig, sig + " attach"}},
		{"phone", "signal confirm", []string{"list", sig, sig + " confirm"}},
		{"phone", "signal terminal inbox", []string{"list", sig, sig + " term", sig + " term inbox"}},
		{"phone", "new", []string{"list", "list new"}},
		{"phone", "stats", []string{"list", "list tab"}},
		{"phone", "stats pick", []string{"list", "list tab", "list tab statsmenu"}},
		{"phone", "inbox", []string{"list", "list inbox"}},
		{"phone", "inbox note viewer", []string{"list", "list inbox", "main/triage", "main/triage viewer"}},
		{"phone", "signal inbox note", []string{"list", sig, sig + " inbox", "main/triage"}},
		{"desktop", "signal viewer", []string{h0, sig, sig + " viewer"}},
		{"desktop", "viewer", []string{h0, h0 + " viewer"}},
		{"desktop", "signal triage home", []string{h0, sig, "main/triage", h0}},
		{"desktop", "signal panel conf", []string{h0, sig, sig + " panel", sig + " panel conf"}},
		{"desktop", "panel terminal inbox", []string{h0, h0 + " panel", h0 + " panel term", h0 + " panel term inbox"}},
		{"desktop", "signal menu", []string{h0, sig, sig + " menu"}},
		{"desktop", "signal attach", []string{h0, sig, sig + " attach"}},
		{"desktop", "signal delete", []string{h0, sig, sig + " delete"}},
		{"desktop", "new", []string{h0, h0 + " new"}},
		{"desktop", "inbox confirm", []string{h0, h0 + " inbox", h0 + " inbox confirm"}},
		{"desktop", "signal inbox note viewer", []string{h0, sig, sig + " inbox", "main/triage", "main/triage viewer"}},
	} {
		for _, how := range []string{"browser", "app", "escape"} {
			w, hh := 1440, 900
			if c.size == "phone" {
				w, hh = 390, 844
			}
			t.Run(c.size+"/"+strings.ReplaceAll(c.steps, " ", ",")+"/"+how, func(t *testing.T) {
				h := openTab(t, newFakeTab("/?mock=1"), w, hh)
				h.at("opened", c.want[0])
				for i, s := range strings.Fields(c.steps) {
					navDo[s](h)
					h.at(s, c.want[i+1])
					if got := len(h.tab.entries); got != i+3 {
						t.Fatalf("%s: %d entries, want one for each step: %+v", s, got-1, h.tab.entries)
					}
				}
				for i := len(c.want) - 2; i >= 0; i-- {
					switch {
					case how == "browser":
						h.back()
					case how == "escape" && !strings.HasSuffix(h.where(), "term"): // Escape is the guest's there
						h.tt.Key(0, ui.KeyEscape)
					default:
						h.app.Back()
					}
					h.at(fmt.Sprintf("%s back from %q", how, c.want[i+1]), c.want[i])
				}
				if how != "browser" {
					h.app.Back()
					h.tt.Key(0, ui.KeyEscape)
					h.at("on the first screen", c.want[0])
				}
				h.back()
				h.at("the last back", "gone")
				h.nothingDone()
			})
		}
	}
}

// The Back buttons that are drawn are that step too.
func TestBackButtons(t *testing.T) {
	h := openTab(t, newFakeTab("/"), 390, 844)
	for _, s := range []string{"inbox", "note", "sheet"} {
		navDo[s](h)
		h.settleNav()
	}
	for _, want := range []string{"main/triage", "list inbox", "list"} {
		h.click("Back")
		h.at("Back", want)
	}
	navDo["signal"](h)
	h.settleNav()
	navDo["viewer"](h)
	h.settleNav()
	h.click("Back")
	h.at("the viewer's Back", "researcher/btc-signal")
	// Two taps before the browser answers are one step: a second one could
	// leave koto.
	h.app.Back()
	h.app.Back()
	h.at("a double tap", "list")

	h = openTab(t, newFakeTab("/"), 1440, 900)
	navDo["signal"](h)
	navDo["inbox"](h)
	h.settleNav()
	h.click("Back")
	h.at("the inbox's Back", "researcher/btc-signal")
	h.app.Back()
	h.at("Back", "main/default")
}

// Closing with the thing's own button leaves nothing in the history either.
func TestCloseIsBack(t *testing.T) {
	for _, c := range []struct{ open, button string }{
		{"new", "Cancel"}, {"delete", "Cancel"}, {"conf", "Cancel"}, {"confirm", "Cancel"}, {"viewer", "Close"}, {"inbox", ""}, {"panel", "Context panel"},
	} {
		h := openTab(t, newFakeTab("/"), 1440, 900)
		navDo["signal"](h)
		h.settleNav()
		navDo[c.open](h)
		h.settleNav()
		if c.button == "" { // the inbox button; its label is the view's title too
			h.app.ToggleInbox()
		} else {
			h.click(c.button)
		}
		h.at(c.open+" closed", "researcher/btc-signal")
		h.back()
		h.at(c.open+" closed, back", "main/default")
		h.back()
		h.at("and out", "gone")
		h.nothingDone()
	}
}

// Steps that are none: the same session again, updates, a new size.
func TestNoStepWithoutTheUser(t *testing.T) {
	for _, sz := range navSizes {
		h := openTab(t, newFakeTab("/"), sz.w, sz.h)
		navDo["signal"](h)
		h.settleNav()
		n := len(h.tab.entries)
		navDo["signal"](h)
		h.settleNav()
		h.app.setGroups(h.app.rawGroups())
		h.settleNav()
		h.app.SetLink("reconnecting")
		h.app.apply(h.app.current(), backend.Event{T: backend.EvMsg, ID: "z", Role: backend.RoleAssistant, Text: "more"})
		h.settleNav()
		h.tt.SetSize(sz.w-40, sz.h-200) // the keyboard opens
		h.settleNav()
		if len(h.tab.entries) != n {
			t.Errorf("%s: %d entries, were %d: %+v", sz.name, len(h.tab.entries), n, h.tab.entries)
		}
	}
}

// ctrl+o: a walk through the sessions is one step, a pause starts another.
func TestQuickSwitchesAreOneStep(t *testing.T) {
	h := openTab(t, newFakeTab("/"), 1440, 900)
	h.app.TogglePanel()
	h.settleNav()
	hop := func(wait time.Duration) {
		h.now = h.now.Add(wait)
		h.tt.Key(ui.Ctrl, ui.KeyO)
		h.settleNav()
	}
	hop(0)
	hop(time.Second)
	at := h.where()
	hop(5 * time.Second)
	if h.where() == at {
		t.Fatalf("ctrl+o stays at %s", at)
	}
	h.back() // the panel first
	h.back()
	h.at("back over the second walk", strings.TrimSuffix(at, " panel"))
	h.back()
	h.at("back over the first walk", "main/default")
	h.back()
	h.at("out", "gone")
}

// On the phone the step back from a session is the list, however many were
// opened one from the other.
func TestPhoneBackIsTheList(t *testing.T) {
	h := openTab(t, newFakeTab("/"), 390, 844)
	navDo["signal"](h)
	h.settleNav()
	navDo["sheet"](h)
	h.settleNav()
	h.click("goal btc-signal")
	h.at("the goal", "researcher/goal-btc-signal")
	h.back()
	h.at("back", "list")
	h.back()
	h.at("out", "gone")
}

func TestForward(t *testing.T) {
	for _, sz := range navSizes {
		h := openTab(t, newFakeTab("/"), sz.w, sz.h)
		first := h.where()
		navDo["signal"](h)
		h.settleNav()
		navDo["viewer"](h)
		h.settleNav()
		h.back()
		h.back()
		h.at("back", first)
		h.forward()
		h.at("forward", "researcher/btc-signal")
		h.forward()
		h.at("forward to the file", "researcher/btc-signal viewer")
		h.back()
		// A dialog is not opened by forward.
		navDo["confirm"](h)
		h.settleNav()
		h.back()
		h.forward()
		h.at("forward to a dialog", "researcher/btc-signal")
		h.back()
		h.at("back again", first)
		h.nothingDone()
	}
}

// A session that is gone is passed over, in both directions, without a loop.
func TestHistorySkipsTheDeleted(t *testing.T) {
	drop := func(h *navHarness, ref Ref) {
		groups := h.app.rawGroups()
		for i := range groups {
			groups[i].Sessions = slices.DeleteFunc(groups[i].Sessions, func(s backend.Session) bool { return groups[i].Name == ref.Group && s.Name == ref.Session })
		}
		h.app.setGroups(groups)
		h.settleNav()
	}
	h := openTab(t, newFakeTab("/"), 1440, 900)
	navDo["triage"](h)
	h.settleNav()
	navDo["signal"](h)
	h.settleNav()
	drop(h, navTriage)
	h.back()
	h.at("back over the deleted one", "main/default")
	h.forward()
	h.at("forward over it", "researcher/btc-signal")
	h.app.setGroups(slices.DeleteFunc(h.app.rawGroups(), func(g backend.Group) bool { return g.Name == "builder" }))
	h.back()
	h.back()
	h.at("out", "gone")

	// home, triage, home: with triage gone, back from home leaves at once.
	h = openTab(t, newFakeTab("/"), 1440, 900)
	navDo["triage"](h)
	h.settleNav()
	navDo["home"](h)
	h.settleNav()
	drop(h, navTriage)
	h.back()
	h.at("no dead step", "gone")

	// The one shown goes: its group's default session takes its step.
	h = openTab(t, newFakeTab("/"), 1440, 900)
	navDo["triage"](h)
	h.settleNav()
	drop(h, navTriage)
	h.at("deleted while shown", "main/default")
	h.back()
	h.at("no dead step", "gone")

	h = openTab(t, newFakeTab("/"), 390, 844)
	navDo["triage"](h)
	h.settleNav()
	navDo["inbox"](h)
	h.settleNav()
	drop(h, navTriage)
	h.at("deleted under the inbox", "list inbox")
	h.back()
	h.at("back", "list")
	h.back()
	h.at("out", "gone")

	// A destroyed group.
	h = openTab(t, newFakeTab("/"), 1440, 900)
	navDo["signal"](h)
	h.settleNav()
	navDo["home"](h)
	h.settleNav()
	h.app.setGroups(slices.DeleteFunc(h.app.rawGroups(), func(g backend.Group) bool { return g.Name == "researcher" }))
	h.settleNav()
	h.back()
	h.at("group gone", "gone")
}

// A reload shows what the address says and back goes on from there.
func TestReloadRestores(t *testing.T) {
	const sig = "researcher/btc-signal"
	for _, c := range []struct {
		size, steps, address string
		want                 []string // after the reload, then back by back
	}{
		{"phone", "", "", []string{"list", "gone"}},
		{"phone", "signal", "/g/researcher/s/btc-signal", []string{sig, "list", "gone"}},
		{"phone", "signal viewer", "/g/researcher/s/btc-signal", []string{sig, "list", "gone"}},
		{"phone", "signal sheet conf", "/g/researcher/s/btc-signal", []string{sig, "list", "gone"}},
		{"phone", "signal inbox", "/inbox", []string{"list inbox", sig, "list", "gone"}},
		{"phone", "signal inbox confirm", "/inbox", []string{"list inbox", sig, "list", "gone"}},
		{"phone", "inbox note", "/g/main/s/triage", []string{"main/triage", "main/triage inbox", "list", "gone"}},
		{"desktop", "", "", []string{"main/default", "gone"}},
		{"desktop", "viewer", "", []string{"main/default", "gone"}},
		{"desktop", "signal", "/g/researcher/s/btc-signal", []string{sig, "main/default", "gone"}},
		{"desktop", "signal panel terminal", "/g/researcher/s/btc-signal", []string{sig, "main/default", "gone"}},
		{"desktop", "signal panel inbox", "/inbox", []string{"main/default inbox", sig, "main/default", "gone"}},
		{"desktop", "signal triage", "/g/main/s/triage", []string{"main/triage", sig, "main/default", "gone"}},
		{"desktop", "inbox", "/inbox", []string{"main/default inbox", "main/default", "gone"}},
	} {
		t.Run(c.size+"/"+strings.ReplaceAll(c.steps, " ", ","), func(t *testing.T) {
			w, hh := 1440, 900
			if c.size == "phone" {
				w, hh = 390, 844
			}
			h := openTab(t, newFakeTab("/?mock=1"), w, hh)
			for _, s := range strings.Fields(c.steps) {
				navDo[s](h)
				h.settleNav()
			}
			if page, got := h.tab.URL(); got != c.address || page != "/?mock=1" {
				t.Fatalf("address %q %q, want %q", page, got, c.address)
			}
			h = h.reload()
			h.at("reloaded", c.want[0])
			for _, want := range c.want[1:] {
				h.back()
				h.at("back", want)
			}
			h.nothingDone()
		})
	}
}

// A bookmark or a link in a new tab, before or after the login: the page was
// not koto's yet, the address is all there is.
func TestLinkOpens(t *testing.T) {
	for _, c := range []struct {
		size, fragment string
		want           []string
	}{
		{"desktop", "/g/researcher/s/btc-signal", []string{"researcher/btc-signal", "gone"}},
		{"desktop", "/g/main/s/default", []string{"main/default", "gone"}},
		{"desktop", "/g/main", []string{"main/default", "gone"}},
		{"desktop", "/g/researcher/s/goal-btc-signal", []string{"researcher/goal-btc-signal", "gone"}},
		{"desktop", "/inbox", []string{"main/default inbox", "main/default", "gone"}},
		{"phone", "/g/researcher/s/btc-signal", []string{"researcher/btc-signal", "list", "gone"}},
		{"phone", "/inbox", []string{"list inbox", "list", "gone"}},
		{"phone", "/", []string{"list", "gone"}},
	} {
		t.Run(c.size+c.fragment, func(t *testing.T) {
			w, hh := 1440, 900
			if c.size == "phone" {
				w, hh = 390, 844
			}
			h := openTab(t, newFakeTab("/#"+c.fragment), w, hh)
			h.at("opened", c.want[0])
			h.wantNot(noSuchPlace)
			for _, want := range c.want[1:] {
				h.back()
				h.at("back", want)
			}
			h.nothingDone()
		})
	}
}

var hostileFragments = []string{
	"/g/nope", "/g/main/s/nope", "/g/main/s/deleted-one", "/g//s/triage", "/g/main/s/", "/g/main/s/triage/x", "/g/main/x/triage",
	"/g/main/s/..%2F..%2Fetc", "/g/main/s/%00", "/g/main/s/%zz", "/g/main/s/tri%E2%80%AEage", "/g/main/s/%74%72iage%0a", "/g/main/s/triage?send=hi",
	"/g/main/s/<script>alert(1)</script>", "/inbox/allow/1", "/inbox?allow=1", "/new/main/x", "/delete/main/triage", "/send/hello",
	"javascript:alert(1)", "//evil.example", "g/main/s/triage", "/G/main", "/g/main/s/goal-nope", "/g/main/s/" + strings.Repeat("a", 5000), strings.Repeat("/g", 4000),
}

// What a stranger writes behind the # shows the list and a quiet note, and
// asks nothing of the daemon.
func TestHostileFragments(t *testing.T) {
	for _, sz := range navSizes {
		first := "main/default"
		if sz.name == "phone" {
			first = "list"
		}
		typed := openTab(t, newFakeTab("/"), sz.w, sz.h)
		before := typed.app.Sessions()
		for _, f := range hostileFragments {
			h := openTab(t, newFakeTab("/#"+f), sz.w, sz.h)
			h.at(fmt.Sprintf("%.60q", f), first)
			h.want(noSuchPlace)
			if _, got := h.tab.URL(); got != "" {
				t.Errorf("%.60q: the address is still %.60q", f, got)
			}
			h.nothingDone()
			h.back()
			h.at("back", "gone")

			typed.follow(f)
			if got := typed.where(); got != first {
				t.Errorf("%.60q typed: at %s", f, got)
			}
			typed.want(noSuchPlace)
		}
		typed.pump(20 * time.Millisecond)
		typed.nothingDone()
		if !slices.Equal(before, typed.app.Sessions()) || typed.app.dialogOpen() {
			t.Errorf("%s: the sessions or dialogs changed", sz.name)
		}
		typed.pick(navSignal)
		typed.settleNav()
		if typed.app.HistoryNote() != "" {
			t.Errorf("the note stays")
		}
	}
}

// An address followed in the open page is a step.
func TestTypedAddress(t *testing.T) {
	for _, sz := range navSizes {
		h := openTab(t, newFakeTab("/"), sz.w, sz.h)
		first := h.where()
		h.follow("/g/researcher/s/btc-signal")
		h.at("typed", "researcher/btc-signal")
		navDo["new"](h)
		h.settleNav()
		h.follow("/inbox")
		h.at("typed over a dialog", "researcher/btc-signal inbox")
		h.back()
		h.at("back", "researcher/btc-signal")
		h.back()
		h.at("back", first)
		h.nothingDone()
	}
}

func TestAddresses(t *testing.T) {
	for _, ref := range []Ref{{"main", ""}, {"main", "default"}, {"home", "goal-a-judge"}, {"a b", "ü/%#?&"}} {
		a := address(ref)
		if strings.ContainsAny(a, "#? ") {
			t.Errorf("%v: address %q", ref, a)
		}
		kind, got := parseAddress(a)
		if strings.Contains(ref.Session, "/") { // no session has such a name
			if kind != addressBad {
				t.Errorf("%q: %v %v, want bad", a, kind, got)
			}
			continue
		}
		if kind != addressSession || got != ref {
			t.Errorf("%q: %v %v, want %v", a, kind, got, ref)
		}
	}
}

func FuzzParseAddress(f *testing.F) {
	for _, s := range hostileFragments {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		kind, ref := parseAddress(s)
		if kind != addressSession {
			return
		}
		if k, again := parseAddress(address(ref)); k != addressSession || again != ref {
			t.Errorf("%q: %v, then %v %v", s, ref, k, again)
		}
	})
}

// The pairing code leaves the address before koto writes an entry, whatever
// else the fragment holds, and no entry ever has it.
func TestPairingCodeNeverInHistory(t *testing.T) {
	const code = "a3f9c1"
	for fragment, want := range map[string]string{
		"pair=" + code:             code,
		"x=1&pair=" + code:         code,
		"p%61ir=" + code:           code,
		"pair=" + code + ";x":      "", // malformed: no login, but it goes
		"pair=" + code + "&%zz":    "",
		"PAIR=" + code:             "",
		"/g/main/s/x?pair=" + code: "",
	} {
		tab := newFakeTab("/?mock=1#" + fragment)
		_, got := NewTabHistory(tab, func(fn func()) { fn() }, nil)
		if got != want {
			t.Errorf("%q: code %q, want %q", fragment, got, want)
		}
		if e := tab.entries[1]; len(tab.entries) != 2 || e.url != "/?mock=1" || e.ours {
			t.Errorf("%q: entries %+v before anything else ran", fragment, tab.entries)
		}
		tab.urls = tab.urls[1:] // the link itself
		for _, sz := range navSizes {
			h := openTab(t, tab, sz.w, sz.h)
			navDo["signal"](h)
			h.settleNav()
			navDo["inbox"](h)
			h.settleNav()
			h.follow("pair=" + code)
			h.back()
		}
		for _, e := range tab.entries {
			if strings.Contains(e.url, code) {
				t.Errorf("%q: an entry holds the code: %+v", fragment, tab.entries)
			}
		}
		for _, u := range tab.urls {
			if strings.Contains(u, code) {
				t.Errorf("%q: %q was written to the history", fragment, u)
			}
		}
	}

	// Followed in the open login page, the code still logs in.
	tab, codes := newFakeTab("/"), []string{}
	th, _ := NewTabHistory(tab, func(fn func()) { fn() }, func(c string) { codes = append(codes, c) })
	tab.entries = append(tab.entries, tabEntry{url: "/#pair=" + code})
	tab.cur++
	th.Popped()
	if _, f := tab.URL(); f != "" || !slices.Equal(codes, []string{code}) {
		t.Errorf("fragment %q, codes %q", f, codes)
	}
}

// Only names stand in an address: no text, no path, no question.
func TestAddressHoldsNoContent(t *testing.T) {
	for _, sz := range navSizes {
		h := openTab(t, newFakeTab("/"), sz.w, sz.h)
		for _, s := range []string{"signal", "viewer"} {
			navDo[s](h)
			h.settleNav()
		}
		h.back()
		h.app.SetDraft("a secret draft")
		for _, s := range []string{"inbox", "confirm"} {
			navDo[s](h)
			h.settleNav()
		}
		for _, u := range h.tab.urls {
			if !slices.Contains([]string{"/", "/#/inbox", "/#/g/researcher/s/btc-signal"}, u) {
				t.Errorf("%s: %q in the history", sz.name, u)
			}
		}
	}
}

// Drafts and typed answers outlive every step, back and forward.
func TestDraftsSurviveBack(t *testing.T) {
	for _, sz := range navSizes {
		h := openTab(t, newFakeTab("/"), sz.w, sz.h)
		h.drainUntil("the inbox", func() bool { return len(h.app.inbox) == 3 })
		var ask backend.InboxItem
		for _, it := range h.app.inbox {
			if it.Kind == "ask" {
				ask = it
			}
		}
		navDo["signal"](h)
		h.settleNav()
		h.click("Message")
		h.tt.Type("half a thought")
		navDo["inbox"](h)
		h.settleNav()
		*h.app.askDraft(ask) = "half an answer"
		for _, step := range []func(){h.back, h.forward, h.back, h.back, h.forward} {
			step()
			if h.app.draft != "half a thought" || *h.app.askDraft(ask) != "half an answer" {
				t.Fatalf("%s: at %s the draft is %q, the answer %q", sz.name, h.where(), h.app.draft, *h.app.askDraft(ask))
			}
		}
		h.nothingDone()
	}
}

// Back on a dialog is its Cancel, never its yes, also with the field filled
// in, the default button focused and the frame not drawn yet.
func TestBackCancelsDialogs(t *testing.T) {
	for _, sz := range navSizes {
		for _, d := range []string{"new", "delete", "conf", "confirm"} {
			h := openTab(t, newFakeTab("/"), sz.w, sz.h)
			navDo["signal"](h)
			h.settleNav()
			navDo[d](h)
			h.settleNav()
			if d == "new" {
				h.tt.Type("review")
			}
			if d == "conf" {
				h.drainUntil("the configuration", func() bool { return h.app.conf != nil && h.app.conf.orig != nil })
				*h.app.conf.val["size"] = "xlarge"
			}
			h.back()
			h.at(sz.name+": back on "+d, "researcher/btc-signal")
			h.forward()
			h.at("forward", "researcher/btc-signal")
			h.pump(20 * time.Millisecond)
			if h.app.dialogOpen() || h.app.node(navSignal) == nil {
				t.Errorf("%s %s: dialog %v", sz.name, d, h.app.dialogOpen())
			}
			h.nothingDone()
		}
	}
	// A list of values in the form closes before the form.
	h := openTab(t, newFakeTab("/"), 1440, 900)
	navDo["conf"](h)
	h.drainUntil("the configuration", func() bool { return h.app.conf != nil && h.app.conf.orig != nil })
	h.click("Provider: " + h.app.conf.optionText("provider", *h.app.conf.val["provider"]))
	h.at("the list", "main/default conf pick")
	h.back()
	h.at("back", "main/default conf")
	h.back()
	h.at("back", "main/default")
	h.nothingDone()
}

// Moves the browser does not make, or refuses, leave the app usable.
func TestBrowserSaysNo(t *testing.T) {
	h := openTab(t, newFakeTab("/"), 1440, 900)
	navDo["signal"](h)
	h.settleNav()
	h.tab.refuse = true
	navDo["triage"](h)
	h.frames(3)
	if h.app.selected != navTriage {
		t.Fatalf("selected %v", h.app.selected)
	}
	h.tab.refuse = false
	h.back()
	h.at("back", "main/default")

	// The browser dropped the entry the app wants to return to.
	h = openTab(t, newFakeTab("/"), 1440, 900)
	navDo["viewer"](h)
	h.settleNav()
	h.app.CloseViewer()
	h.frames(1)
	h.tab.queue = nil
	navDo["signal"](h)
	h.now = h.now.Add(navTimeout + time.Second)
	h.settleNav()
	h.at("on we go", "researcher/btc-signal")
}
