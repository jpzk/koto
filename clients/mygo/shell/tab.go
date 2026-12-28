package shell

import (
	"net/url"
	"strings"
)

// tab.go: History over a browser tab. What needs the browser is behind Tab, so
// that the rest, the pairing code above all, runs in the tests.

// Tab is the part of window that TabHistory uses.
type Tab interface {
	// URL is the page's path with its query, and its fragment without "#".
	URL() (page, fragment string)
	// State is history.state, if the shell wrote it.
	State() (index, depth int, ours bool)
	// SetState is history.pushState or replaceState; ours false: no state.
	SetState(push bool, index, depth int, ours bool, url string) bool
	Go(n int) // history.go
}

// TabHistory is the browser's history as a History.
type TabHistory struct {
	tab    Tab
	post   func(func())
	onPair func(code string)
	fn     func(HistoryEntry)
}

// NewTabHistory takes a pairing link's code (#pair=<code>) off the address,
// before anything can add an entry, and returns it. A link followed in the open
// page loses its code the same way, which then goes to onPair. post runs a
// function on the UI thread.
func NewTabHistory(tab Tab, post func(func()), onPair func(code string)) (*TabHistory, string) {
	h := &TabHistory{tab: tab, post: post, onPair: onPair}
	return h, h.strip()
}

// Popped is the popstate event. Call it in the event: the address must be
// clean when it ends.
func (h *TabHistory) Popped() {
	code := h.strip()
	e := h.Current()
	h.post(func() {
		if code != "" && h.onPair != nil {
			h.onPair(code)
		}
		if h.fn != nil {
			h.fn(e)
		}
	})
}

// strip removes a pairing code from the entry that has it, by replacing it.
func (h *TabHistory) strip() string {
	page, fragment := h.tab.URL()
	code, carries := pairCode(fragment)
	if carries {
		h.tab.SetState(false, 0, 0, false, page)
	}
	return code
}

// pairCode returns the login code in a pairing link's fragment. carries is
// true for any fragment that may hold one, well formed or not.
func pairCode(fragment string) (code string, carries bool) {
	if q, err := url.ParseQuery(fragment); err == nil && q.Get("pair") != "" {
		return q.Get("pair"), true
	}
	plain, err := url.PathUnescape(fragment)
	if err != nil {
		plain = fragment
	}
	return "", strings.Contains(strings.ToLower(fragment+"\n"+plain), "pair=")
}

func (h *TabHistory) set(push bool, e HistoryEntry) bool {
	u, _ := h.tab.URL()
	if e.Address != "" {
		u += "#" + e.Address
	}
	return h.tab.SetState(push, e.Index, e.Depth, true, u)
}

func (h *TabHistory) Current() HistoryEntry {
	_, fragment := h.tab.URL()
	index, depth, ours := h.tab.State()
	return HistoryEntry{Address: fragment, Index: index, Depth: depth, Ours: ours}
}

func (h *TabHistory) Push(e HistoryEntry) bool     { return h.set(true, e) }
func (h *TabHistory) Replace(e HistoryEntry) bool  { return h.set(false, e) }
func (h *TabHistory) Go(n int)                     { h.tab.Go(n) }
func (h *TabHistory) Listen(fn func(HistoryEntry)) { h.fn = fn }
