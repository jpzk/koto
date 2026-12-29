//go:build !js

package main

// inbox.go: decisions answered in the inbox view against the real daemon, on
// both sizes: an ask by option, by typed text and by decline from a chat
// session, a goal plan sent back and then approved, an ask from the goal's own
// session, and the group filter around them. Each answer is given with real
// input where the last frame drew the control, and is proven by what the
// ASKING side wrote down (received.jsonl, e2e/daemon_inbox_test.go.txt): the
// exact text, once.

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

var receivedFile = flag.String("received", "", "what the asking sides received (received.jsonl of the daemon half)")

// received is one line of the asking side's record.
type received struct {
	What, Name, Group, Session string
	OK, Answered, Pending      bool
	Got                        string
}

func readReceived() ([]received, error) {
	b, err := os.ReadFile(*receivedFile)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []received
	for _, l := range strings.Split(string(b), "\n") {
		var r received
		if l != "" && json.Unmarshal([]byte(l), &r) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// waitReceived waits until the asker of what and name wrote down n answers
// and returns the last; one more than n is an answer sent twice.
func waitReceived(what, name string, n int) (received, error) {
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		all, err := readReceived()
		if err != nil {
			return received{}, err
		}
		var got []received
		for _, r := range all {
			if r.What == what && r.Name == name {
				got = append(got, r)
			}
		}
		if len(got) > n {
			return received{}, fmt.Errorf("%s %s received %d times, want %d: %+v", what, name, len(got), n, got)
		}
		if len(got) == n {
			return got[n-1], nil
		}
		if time.Now().After(end) {
			return received{}, fmt.Errorf("the asker of %s %s received %d answers in 30s, want %d", what, name, len(got), n)
		}
	}
}

// inboxRun is one pass of the flows at one size.
type inboxRun struct {
	c          *cdp
	tag        string // desktop, mobile: also the names of its asks and goal
	from, view string // the layouts of the chat and of the inbox over it
	w, h       float64
	touch      bool
	typed      string // the free-text answer
}

// openInbox opens or closes the view.
func (r *inboxRun) openInbox(open bool) error {
	want := r.from
	if open {
		want = r.view
	}
	if st, err := r.c.state(); err != nil || st.App != nil && st.App.Layout == want {
		return err
	}
	if err := r.c.act(`window.__kotoE2E.inbox()`); err != nil {
		return err
	}
	_, err := r.c.until("layout "+want, 15*time.Second, func(s state) bool { return s.App != nil && s.App.Layout == want })
	return err
}

// prompt sends a message to tg's chat session, whose guest acts on it.
func (r *inboxRun) prompt(text string) error {
	if err := r.openInbox(false); err != nil {
		return err
	}
	st, err := r.c.until("an idle chat before "+text, 30*time.Second, func(s state) bool { return !s.App.Running })
	if err != nil {
		return err
	}
	n := userCount(st, text)
	if err := r.c.act(fmt.Sprintf("window.__kotoE2E.send(%q)", text)); err != nil {
		return err
	}
	_, err = r.c.until("the turn of "+text, 30*time.Second, func(s state) bool {
		m := s.App.Messages
		return userCount(s, text) > n && (s.App.Running || len(m) > 0 && m[len(m)-1].Role == "assistant")
	})
	return err
}

// find returns the open inbox item of kind whose title has the prefix.
func (s state) find(kind, title string) *inboxItem {
	for i := range s.App.InboxItems {
		if it := &s.App.InboxItems[i]; it.Kind == kind && strings.HasPrefix(it.Title, title) {
			return it
		}
	}
	return nil
}

// press waits until rect holds still (a card that just moved ignores taps, by
// design) and lies inside the inbox view, then clicks or taps its middle.
func (r *inboxRun) press(what string, rect func(state) [4]float64) error {
	var last [4]float64
	since := time.Now()
	st, err := r.c.until(what, 30*time.Second, func(s state) bool {
		b := rect(s)
		if b != last {
			last, since = b, time.Now()
		}
		return b[2] > 0 && b[3] > 0 && time.Since(since) > 900*time.Millisecond
	})
	if err != nil {
		return err
	}
	b, box := last, st.App.Inbox
	if box[0] < 0 || box[1] < 0 || box[0]+box[2] > r.w || box[1]+box[3] > r.h {
		return fmt.Errorf("the inbox view %v is outside %vx%v", box, r.w, r.h)
	}
	if b[0] < box[0] || b[0]+b[2] > box[0]+box[2] || b[1]+b[3] > box[1]+box[3] {
		return fmt.Errorf("%s at %v is outside the inbox view %v", what, b, box)
	}
	if r.touch && (b[2] < 43.5 || b[3] < 43.5) {
		return fmt.Errorf("%s is %vx%v, too small to tap", what, b[2], b[3])
	}
	return r.c.press(b[0]+b[2]/2, b[1]+b[3]/2, r.touch)
}

func (r *inboxRun) tap(kind, title, button string) error {
	return r.press(fmt.Sprintf("%s of the %s %q", button, kind, title), func(s state) [4]float64 {
		if it := s.find(kind, title); it != nil && it.Status == "" {
			return it.Buttons[button]
		}
		return [4]float64{}
	})
}

func (r *inboxRun) chip(name string) error {
	if r.touch && strings.HasPrefix(name, "group/") {
		// On the phone the groups are behind a button.
		if st, err := r.c.state(); err != nil {
			return err
		} else if st.App.InboxChips[name][2] == 0 {
			if err := r.chip("more"); err != nil {
				return err
			}
		}
	}
	return r.press("the inbox control "+name, func(s state) [4]float64 { return s.App.InboxChips[name] })
}

// unfold taps the phone's row of the item open to its card with the buttons.
func (r *inboxRun) unfold(kind, title string) error {
	if !r.touch {
		return nil
	}
	folded := false
	if _, err := r.c.until(fmt.Sprintf("the %s %q on the list", kind, title), 30*time.Second, func(s state) bool {
		it := s.find(kind, title)
		if it == nil || len(it.Buttons) == 0 {
			return false
		}
		_, folded = it.Buttons["row"]
		return true
	}); err != nil || !folded {
		return err
	}
	return r.tap(kind, title, "row")
}

// answer opens the inbox, answers the item by button (with text typed first)
// and waits until it left.
func (r *inboxRun) answer(kind, title, text, button string) error {
	if err := r.openInbox(true); err != nil {
		return err
	}
	if err := r.unfold(kind, title); err != nil {
		return err
	}
	if text != "" {
		if err := r.tap(kind, title, "text"); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
		if err := r.c.typeText(text); err != nil {
			return err
		}
	}
	return r.tap(kind, title, button)
}

func (r *inboxRun) waitGone(kind, title string) error {
	_, err := r.c.until(fmt.Sprintf("the %s %q to leave the inbox", kind, title), 20*time.Second, func(s state) bool { return s.find(kind, title) == nil })
	return err
}

// ask raises an ask in tg's chat session, answers it, and compares what the
// asker received.
func (r *inboxRun) ask(name, text, button string, answered bool, want string) error {
	name += " " + r.tag
	if err := r.prompt("ASK " + name); err != nil {
		return err
	}
	title := "ask " + name + ":"
	if err := r.answer("ask", title, text, button); err != nil {
		return err
	}
	return r.askGot(name, *group, title, answered, want)
}

func (r *inboxRun) askGot(name, g, title string, answered bool, want string) error {
	got, err := waitReceived("ask", name, 1)
	if err != nil {
		return err
	}
	if !got.OK || got.Pending || got.Group != g || got.Answered != answered {
		return fmt.Errorf("the asker received %+v, want group %s answered=%v", got, g, answered)
	}
	if answered && got.Got != want || !answered && !strings.HasPrefix(got.Got, want) {
		return fmt.Errorf("the asker received %q, want %q", got.Got, want)
	}
	return r.waitGone("ask", title)
}

// decisions runs the flows; the error is the first failure.
func (r *inboxRun) decisions() error {
	c := r.c
	pass := func(name, format string, a ...any) {
		flow(name+"-"+r.tag, nil, fmt.Sprintf(format, a...))
	}
	bad := func(name string, err error) error {
		_, _ = c.shot("fail-"+name+"-"+r.tag+".png", 0)
		flow(name+"-"+r.tag, err, "")
		return err
	}

	// ---- an ask of a chat session, three ways ------------------------------
	if err := r.ask("option", "", "opt/2", true, "production, both regions"); err != nil {
		return bad("ask-option", err)
	}
	pass("ask-option", "tapped the 2nd option -> asker received %q, once", "production, both regions")
	if err := r.ask("text", r.typed, "answer", true, r.typed); err != nil {
		return bad("ask-text", err)
	}
	pass("ask-text", "typed -> asker received %q, once", r.typed)
	if err := r.ask("decline", "", "decline", false, "the operator declined to decide now"); err != nil {
		return bad("ask-decline", err)
	}
	pass("ask-decline", "asker received answered=false, declined, once")

	// ---- two groups: the filter ---------------------------------------------
	goal, hold := "g-"+r.tag, "hold "+r.tag
	planTitle := "goal " + goal + ":"
	for _, p := range []string{"NOTES " + r.tag, "GOAL " + goal, "ASK " + hold} {
		if err := r.prompt(p); err != nil {
			return bad("filter", err)
		}
	}
	detail, err := r.filter(planTitle, "ask "+hold+":")
	if err != nil {
		return bad("filter", err)
	}
	pass("filter", "%s", detail)

	// ---- the plan, sent back and then approved ---------------------------------
	comment, note := "smaller steps for "+r.tag, "start with step one on "+r.tag
	first, err := waitReceived("plan", goal, 1)
	if err == nil && strings.Contains(first.Got, "PLAN REJECTED") {
		err = fmt.Errorf("the first plan turn already has a rejection")
	}
	if err == nil {
		err = r.answer("plan", planTitle, comment, "replan")
	}
	var again received
	if err == nil {
		again, err = waitReceived("plan", goal, 2)
	}
	if err == nil && (!strings.Contains(again.Got, "PLAN REJECTED") || !strings.Contains(again.Got, comment)) {
		err = fmt.Errorf("the second plan turn does not have the comment %q: %s", comment, trunc(again.Got, 3000))
	}
	if err != nil {
		return bad("plan-replan", err)
	}
	pass("plan-replan", "typed %q, Re-plan -> the goal's next plan turn was told exactly that", comment)

	if err = r.answer("plan", planTitle, note, "approve"); err == nil {
		again, err = waitReceived("work", goal, 1)
	}
	if err == nil && (!strings.Contains(again.Got, "OPERATOR STEER (authoritative)") || !strings.Contains(again.Got, note)) {
		err = fmt.Errorf("the work turn does not have the note %q: %s", note, trunc(again.Got, 3000))
	}
	if err != nil {
		return bad("plan-approve", err)
	}
	pass("plan-approve", "typed %q, Approve -> the goal's work turn ran, with the note as operator steer", note)

	// ---- an ask from the goal's session --------------------------------------------
	title := "ask " + goal + ":"
	button, text, want := "opt/1", "", "staging first"
	if r.touch {
		button, text, want = "answer", "mirror it", "mirror it"
	}
	if err = r.answer("ask", title, text, button); err == nil {
		err = r.askGot(goal, "peer", title, true, want)
	}
	if err != nil {
		return bad("goal-ask", err)
	}
	pass("goal-ask", "asked from peer/goal-%s -> asker received %q, once", goal, want)

	// ---- nothing left in peer; what waits in tg is still announced ----------------
	st, err := c.until("an empty peer", 10*time.Second, func(s state) bool {
		return s.App.InboxOnly == "peer" && s.App.InboxChips["elsewhere"][2] > 0
	})
	if err == nil && st.find("ask", "ask "+hold+":") == nil {
		err = fmt.Errorf("the ask of tg is gone")
	}
	if err == nil {
		_, _ = c.shot(r.tag+"-inbox-nothing.png", time.Second)
		err = r.chip("elsewhere")
	}
	if err == nil {
		_, err = c.until("all groups", 10*time.Second, func(s state) bool { return s.App.InboxOnly == "" })
	}
	if err == nil {
		err = r.answer("ask", "ask "+hold+":", "", "opt/3")
	}
	if err == nil {
		err = r.askGot(hold, *group, "ask "+hold+":", true, "neither")
	}
	if err != nil {
		return bad("elsewhere", err)
	}
	pass("elsewhere", "the line of other groups led to tg's ask, open all along; it received %q", "neither")
	return r.openInbox(false)
}

// filter shows peer only, clears its notes and checks that nothing of tg and
// no decision went with them. It leaves the filter on.
func (r *inboxRun) filter(planTitle, holdTitle string) (string, error) {
	c := r.c
	if err := r.openInbox(true); err != nil {
		return "", err
	}
	mine, theirs := "note "+r.tag+" one", "note "+r.tag+" "
	peers := func(s state) (n int) {
		for _, it := range s.App.InboxItems {
			if it.Kind == "note" && it.Group == "peer" && strings.HasPrefix(it.Title, theirs) {
				n++
			}
		}
		return
	}
	if _, err := c.until("a plan, an ask and three notes of two groups", 30*time.Second, func(s state) bool {
		return s.find("plan", planTitle) != nil && s.find("ask", holdTitle) != nil && s.find("note", mine) != nil && peers(s) == 2
	}); err != nil {
		return "", err
	}
	if _, err := c.shot(r.tag+"-inbox-all.png", 1500*time.Millisecond); err != nil {
		return "", err
	}
	if err := r.chip("group/peer"); err != nil {
		return "", err
	}
	if _, err := c.until("peer only, tg's ask announced", 10*time.Second, func(s state) bool {
		h, p := s.find("ask", holdTitle), s.find("plan", planTitle)
		return s.App.InboxOnly == "peer" && s.App.InboxChips["elsewhere"][2] > 0 && h != nil && len(h.Buttons) == 0 && p != nil && len(p.Buttons) > 0
	}); err != nil {
		return "", err
	}
	if _, err := c.shot(r.tag+"-inbox-filtered.png", 1500*time.Millisecond); err != nil {
		return "", err
	}
	if err := r.chip("clear"); err != nil {
		return "", err
	}
	if _, err := c.until("peer's notes cleared", 20*time.Second, func(s state) bool { return peers(s) == 0 }); err != nil {
		return "", err
	}
	time.Sleep(time.Second) // a wrong clear of the rest would show by now
	st, err := c.state()
	if err != nil {
		return "", err
	}
	if st.find("note", mine) == nil || st.find("plan", planTitle) == nil || st.find("ask", holdTitle) == nil {
		return "", fmt.Errorf("Clear in peer took more than peer's notes: %+v", st.App.InboxItems)
	}
	return "peer only: tg's ask announced; Clear took peer's 2 notes, tg's note, its ask and peer's plan stayed", nil
}

// unfoldInbox taps every row of the phone's inbox open that is on the screen.
func (c *cdp) unfoldInbox() error {
	row := func(s state) (r [4]float64) {
		if s.App == nil || s.App.Inbox[3] == 0 {
			return
		}
		for _, it := range s.App.InboxItems {
			if b := it.Buttons["row"]; b[2] > 0 && b[1]+b[3] < s.App.Inbox[1]+s.App.Inbox[3] {
				return b
			}
		}
		return
	}
	if _, err := c.until("the rows of the inbox", 20*time.Second, func(s state) bool { return row(s)[2] > 0 }); err != nil {
		return err
	}
	for range 20 {
		var last [4]float64
		since := time.Now()
		if _, err := c.until("the rows to hold still", 20*time.Second, func(s state) bool {
			if r := row(s); r != last {
				last, since = r, time.Now()
			}
			return time.Since(since) > 900*time.Millisecond
		}); err != nil {
			return err
		}
		if last[2] == 0 {
			return nil
		}
		if err := c.press(last[0]+last[2]/2, last[1]+last[3]/2, true); err != nil {
			return err
		}
	}
	return fmt.Errorf("the rows of the inbox do not open")
}
