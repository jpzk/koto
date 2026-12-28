package shell

// history.go: the browser's history as the shell uses it, and the addresses
// in it. An address is the page's fragment without the "#":
//
//	(empty)                    the list
//	/g/<group>                 a group's default session
//	/g/<group>/s/<session>     a session
//	/inbox                     the inbox
//
// Nothing else goes in: no text, no file path, no code. Whoever writes a link
// writes the fragment, so it is hostile input: parseAddress bounds it, and
// what it names only counts if the daemon lists it (App.resolve).

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HistoryEntry is one step of the history. Index and Depth are kept in the
// entry's state: which step it is, and how many steps down the next one is
// that its address alone can restore (0: this one).
type HistoryEntry struct {
	Address string
	Index   int
	Depth   int
	Ours    bool // written by the shell; false: a typed address or a link
}

// History is window.history, or a stand-in. UI thread only.
type History interface {
	Current() HistoryEntry
	// Push and Replace report whether the browser took the entry.
	Push(HistoryEntry) bool
	Replace(HistoryEntry) bool
	// Go moves n steps, as history.go: the listener hears where it ended,
	// maybe later. A step that does not exist is no move and is not heard of;
	// the one before the first leaves koto.
	Go(n int)
	// Listen sets who hears of every move (popstate).
	Listen(func(HistoryEntry))
}

// memHistory is the history where there is no browser: it moves at once, and
// going back from the first entry does nothing.
type memHistory struct {
	entries []HistoryEntry
	cur     int
	fn      func(HistoryEntry)
}

func newMemHistory() *memHistory { return &memHistory{entries: []HistoryEntry{{}}} }

func (m *memHistory) Current() HistoryEntry { return m.entries[m.cur] }

func (m *memHistory) Push(e HistoryEntry) bool {
	m.cur++
	m.entries = append(m.entries[:m.cur], e)
	return true
}

func (m *memHistory) Replace(e HistoryEntry) bool {
	m.entries[m.cur] = e
	return true
}

func (m *memHistory) Go(n int) {
	if to := m.cur + n; n != 0 && to >= 0 && to < len(m.entries) {
		m.cur = to
		if m.fn != nil {
			m.fn(m.entries[to])
		}
	}
}

func (m *memHistory) Listen(fn func(HistoryEntry)) { m.fn = fn }

const (
	inboxAddress = "/inbox"
	maxAddress   = 512
	maxName      = 128
)

// address is ref's address.
func address(ref Ref) string {
	s := "/g/" + url.PathEscape(ref.Group)
	if ref.Session != "" {
		s += "/s/" + url.PathEscape(ref.Session)
	}
	return s
}

type addressKind int

const (
	addressBad addressKind = iota
	addressList
	addressInbox
	addressSession
)

// parseAddress reads a fragment. A session's names are well formed, no more.
func parseAddress(s string) (addressKind, Ref) {
	switch {
	case len(s) > maxAddress:
		return addressBad, Ref{}
	case s == "" || s == "/":
		return addressList, Ref{}
	case s == inboxAddress:
		return addressInbox, Ref{}
	}
	p := strings.Split(s, "/")
	if len(p) != 3 && len(p) != 5 || p[0] != "" || p[1] != "g" || len(p) == 5 && p[3] != "s" {
		return addressBad, Ref{}
	}
	var ref Ref
	var ok bool
	if ref.Group, ok = addressName(p[2]); !ok {
		return addressBad, Ref{}
	}
	if len(p) == 5 {
		if ref.Session, ok = addressName(p[4]); !ok {
			return addressBad, Ref{}
		}
	}
	return addressSession, ref
}

// addressName unescapes a name, once.
func addressName(s string) (string, bool) {
	n, err := url.PathUnescape(s)
	if err != nil || n == "" || len(n) > maxName || !utf8.ValidString(n) {
		return "", false
	}
	for _, r := range n {
		if r == '/' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", false
		}
	}
	return n, true
}
