package shell

// inbox_answer.go: what happens between a tap on an inbox card and the card
// leaving. An answer is sent once: the card locks until the daemon says how
// it went, a failure unlocks it with the typed text still there, and nothing
// here ever sends an answer a second time by itself.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const (
	// inboxSettle is how long a card's buttons ignore taps after the list
	// moved it: the finger was on its way to what was there before.
	inboxSettle = 600 * time.Millisecond
	// inboxTimeout bounds the wait for the daemon's word on an answer; the
	// bridge gives up on the daemon after 15 s.
	inboxTimeout = 20 * time.Second
	// inboxLinger is how long an answered item may stay listed before its
	// card unlocks. The snapshot without it normally follows at once.
	inboxLinger = 10 * time.Second
)

// inboxSent is an answer on its way, or how it ended.
type inboxSent struct {
	busy bool   // sent, no word yet
	done string // what was decided; the card waits for the snapshot without it
	err  string // why it failed; the card is open again
	gone bool   // the item left the inbox before the word came
	text string // what was typed for it, if it is gone
	// swept: a note dismissed on the phone, off the list unless it fails.
	swept bool
	at    time.Time
}

func (s *inboxSent) locked() bool { return s != nil && (s.busy || s.done != "") }

// inboxAnswer sends act, the answer to it, unless one is under way. said is
// what the card shows once the daemon took it.
func (a *App) inboxAnswer(it backend.InboxItem, act backend.InboxAct, said string) {
	k := inboxKey(it)
	if a.inboxSent[k].locked() {
		return
	}
	st := &inboxSent{busy: true}
	if a.inboxSent == nil {
		a.inboxSent = map[string]*inboxSent{}
	}
	a.inboxSent[k], a.inboxNotice = st, ""
	a.inboxAct(act, func(err error) { a.inboxAnswered(it, st, said, err) })
}

// inboxAct sends act and hands the outcome to done on the UI thread.
func (a *App) inboxAct(act backend.InboxAct, done func(error)) {
	ib, ok := a.be.(backend.InboxBackend)
	if !ok {
		done(errors.New("this backend has no inbox"))
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, inboxTimeout)
		defer cancel()
		err := ib.InboxAct(ctx, act)
		a.post(func() { done(err) })
	}()
}

// inboxAnswered is the daemon's word on an answer.
func (a *App) inboxAnswered(it backend.InboxItem, st *inboxSent, said string, err error) {
	k := inboxKey(it)
	st.busy = false
	var old backend.AnsweredError
	switch {
	case err == nil:
		st.done = said
		// Sent and taken, so it is no draft any more (inboxReplaced: nor one
		// for the next plan).
		if p := a.inboxText[k]; a.inboxSent[k] == st || p != nil && strings.TrimSpace(*p) == st.text {
			delete(a.inboxText, k)
		}
	case errors.As(err, &old):
		st.done = "Already " + decisionText(it.Kind, old.Decision)
	default:
		st.err = err.Error()
	}
	if !st.gone {
		return
	}
	// The card is no longer there to say it.
	if a.inboxSent[k] == st {
		delete(a.inboxSent, k)
	}
	if err != nil {
		what := st.done
		if what == "" {
			what = "Failed: " + st.err
		}
		a.inboxNotice = what + ": " + shortTitle(it.Title)
		if st.text != "" {
			a.inboxNotice += ". Your text: " + st.text
		}
	}
}

// decisionText says what a decision (backend.AnsweredError) did to an item.
func decisionText(kind, dec string) string {
	switch kind + " " + dec {
	case "approval allow":
		return "allowed"
	case "approval deny":
		return "denied"
	case "ask allow":
		return "answered"
	case "ask deny":
		return "declined"
	case "plan allow":
		return "approved"
	case "plan deny", "plan replan":
		return "sent back"
	case "plan cancel":
		return "cancelled"
	}
	if dec == "timeout" {
		return "closed at its deadline"
	}
	return "answered (" + dec + ")"
}

// shortTitle is a title for a one line notice.
func shortTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 80 {
		return string(r[:79]) + "…"
	}
	return s
}

// setInbox takes a snapshot of the inbox: decisions first, the one that has
// waited longest on top, so a new one never pushes the others down; notes
// stay as the daemon lists them, newest first. While a finger is on one of the
// phone's rows the snapshot waits (inboxLift): nothing moves under it. UI thread.
func (a *App) setInbox(items []backend.InboxItem) {
	if a.inboxSwipe.down && a.inboxSwipe.row {
		a.inboxLater = &items
		return
	}
	old := a.inbox
	a.inbox = sortInbox(items)
	now := map[string]backend.InboxItem{}
	for _, it := range a.inbox {
		now[inboxKey(it)] = it
	}
	for _, it := range old {
		k := inboxKey(it)
		n, still := now[k]
		if !still {
			a.inboxGone(k, it)
		} else if it.Kind == "plan" && n.TS != it.TS {
			a.inboxReplaced(k)
		}
	}
}

// inboxReplaced: a plan that was sent back is up again, under the same goal
// id. The answer to the one before says nothing about it, and a tap that was
// on its way to that one must not land on this (inboxWatch: a new card).
// Text that was typed and not sent stays.
func (a *App) inboxReplaced(k string) {
	if st := a.inboxSent[k]; st != nil {
		st.gone = true
		if p := a.inboxText[k]; p != nil {
			st.text = strings.TrimSpace(*p)
		}
		delete(a.inboxSent, k)
	}
	delete(a.inboxAt, k)
}

// inboxGone forgets an item that left the inbox. Text typed for it that was
// never sent is worth a word: someone else answered while it was written.
func (a *App) inboxGone(k string, it backend.InboxItem) {
	st := a.inboxSent[k]
	text := ""
	if p := a.inboxText[k]; p != nil {
		text = strings.TrimSpace(*p)
	}
	if text != "" && !st.locked() {
		a.inboxNotice = fmt.Sprintf("Closed elsewhere: %s. Your text was not sent: %s", shortTitle(it.Title), text)
	}
	delete(a.inboxText, k)
	delete(a.inboxFull, k)
	delete(a.inboxRows, k)
	a.inboxUndo.items = slices.DeleteFunc(a.inboxUndo.items, func(x backend.InboxItem) bool { return inboxKey(x) == k })
	if st == nil {
		return
	}
	st.gone, st.text = true, text
	delete(a.inboxSent, k)
}

// inboxState is the state of it's answer, nil for none. One that was taken
// but whose item stays listed opens again after a while.
func (a *App) inboxState(c *ui.Context, it backend.InboxItem) *inboxSent {
	st := a.inboxSent[inboxKey(it)]
	if st == nil || st.done == "" {
		return st
	}
	if st.at.IsZero() {
		st.at = c.Now()
	}
	if left := inboxLinger - c.Now().Sub(st.at); left > 0 {
		c.After(left)
		return st
	}
	st.done, st.err = "", "the daemon took the answer, but this still waits"
	return st
}

// inboxStatus is the card's line about its answer.
func (a *App) inboxStatus(c *ui.Context, st *inboxSent) {
	if st == nil {
		return
	}
	t := c.Theme()
	txt, col := st.done, t.TextMuted
	switch {
	case st.busy:
		txt = "Sending"
	case st.err != "":
		txt, col = "Failed: "+st.err, t.Danger
	}
	ui.Text(c, txt).FontSize(txtS).TextColor(col).MinWidth(0)
}

// inboxBehind reports whether a tool call waits behind an older one of its
// session: the daemon takes them strictly in order.
func (a *App) inboxBehind(it backend.InboxItem) bool {
	if it.Kind != "approval" {
		return false
	}
	for _, x := range a.inbox {
		if x.Kind == "approval" && x.Group == it.Group && x.Session == it.Session {
			return x.ID != it.ID
		}
	}
	return false
}

// cardAt is where a card was drawn last frame: on screen, in the list's
// content, and when the list last moved it.
type cardAt struct {
	y, content float32
	moved      time.Time
}

// inboxWatch notes where card k is, before its buttons are read: a card that
// is new, or that moved without the operator scrolling, ignores taps for
// inboxSettle. inboxHold keeps the cards in place where it can; this covers
// where it cannot (at the top, and what slides up into an answered card's
// place).
func (a *App) inboxWatch(c *ui.Context, k string, r ui.Rect, top float32, viewMoved bool) {
	if r.H <= 0 {
		return
	}
	at := cardAt{y: r.Y, content: r.Y - top}
	old, had := a.inboxAt[k]
	at.moved = old.moved
	switch {
	case !had && a.inboxAt != nil:
		at.moved = c.Now()
	case had && differs(at.y, old.y) && (viewMoved || differs(at.content, old.content)):
		at.moved = c.Now()
	}
	a.inboxAtNext[k] = at
}

func differs(a, b float32) bool { return a-b > 1 || b-a > 1 }

// inboxMoved reports whether card k moved, or its buttons were uncovered, so
// lately that a tap on it was aimed at something else.
func (a *App) inboxMoved(c *ui.Context, k string) bool {
	m := a.inboxAtNext[k].moved
	if o := a.inboxRows[k]; o.After(m) {
		m = o
	}
	return !m.IsZero() && c.Now().Sub(m) < inboxSettle
}

// sortInbox orders a snapshot for the view (setInbox says how).
func sortInbox(items []backend.InboxItem) []backend.InboxItem {
	var out, notes []backend.InboxItem
	for _, it := range items {
		if it.Kind == "note" {
			notes = append(notes, it)
		} else {
			out = append(out, it)
		}
	}
	slices.SortStableFunc(out, func(a, b backend.InboxItem) int {
		// Creation, then id: the daemon's order for a session's tool calls.
		if d := cmp.Compare(a.TS, b.TS); d != 0 {
			return d
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return append(out, notes...)
}

// toolInput is an approval's input for reading: "name: value" per field in
// the order the agent wrote them, strings unquoted so that a script reads as
// one; whatever is not a JSON object as it is. "" when it says no more than
// the summary already shown.
func toolInput(input, summary string) string {
	input = strings.TrimSpace(input)
	if input == "" || input == "{}" {
		return ""
	}
	d := json.NewDecoder(strings.NewReader(input))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return visible(input)
	}
	var b strings.Builder
	n, last := 0, ""
	for d.More() {
		name, err := d.Token()
		var raw json.RawMessage
		if err != nil || d.Decode(&raw) != nil {
			return visible(input) // cut short, or not JSON after all
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			var ind bytes.Buffer
			if json.Indent(&ind, raw, "", "  ") != nil {
				return visible(input)
			}
			s = ind.String()
		}
		n, last = n+1, s
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		sep := " "
		if strings.Contains(s, "\n") {
			sep = "\n"
		}
		fmt.Fprintf(&b, "%v:%s%s", name, sep, s)
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return visible(input)
	}
	if n == 1 && last == summary {
		return ""
	}
	return visible(b.String())
}

// visible spells out the characters that do not show, or that reorder what
// does (bidi marks): what the operator allows must be what he read.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) && !unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) {
			b.WriteRune(r)
			continue
		}
		fmt.Fprintf(&b, "\\u%04x", r)
	}
	return b.String()
}
