package main

import (
	"fmt"
	"time"
)

// inboxScenes shoots the inbox over mock.MixedInbox (?mock=1&inbox=mixed) on
// both sizes. Unless plain, also its filters, and on the phone rows swiped by
// real touches: a note away and back by Undo, a decision open and not answered.
func inboxScenes(base, url string, plain bool) {
	const w, h = 390, 844
	d := page(base, url, 1440, 900, false)
	d.act(`inbox()`)
	d.draw()
	d.shot("inbox-desktop.png", 1440, 900)
	m := page(base, url, w, h, true)
	m.act(`inbox()`)
	m.draw()
	m.shot("inbox-phone.png", w, h)
	if plain {
		return
	}

	d.chip("type/note", false)
	d.chip("sev/high", false)
	d.chip("group/builder", false)
	d.until("three filters", func(s snap) bool { return s.App.InboxSev == "high" && s.App.InboxOnly == "builder" })
	d.shot("inbox-desktop-filters.png", 1440, 900)

	m.chip("more", true)
	m.chip("sev/high", true)
	m.shot("inbox-phone-filters.png", w, h)
	m.chip("elsewhere", true)
	m.chip("more", true)

	// A note to the left: held past the threshold, then let go.
	m.draw()
	n := len(m.state().App.InboxItems)
	m.act(`stretchUndo()`) // a loaded machine takes longer than 5 s for a picture
	up := m.swipe("mx4", -190)
	m.shot("inbox-phone-swipe.png", w, h)
	up()
	m.until("the undo bar", func(s snap) bool { return s.App.InboxChips["undo"][2] > 0 && s.item("mx4").Buttons["row"][2] == 0 })
	m.shot("inbox-phone-undo.png", w, h)
	m.chip("undo", true)
	time.Sleep(6 * time.Second) // longer than the undo time
	m.draw()
	if s := m.state(); len(s.App.InboxItems) != n || s.item("mx4").Buttons["row"][2] == 0 {
		fail("the undone note did not come back: %+v", s.App.InboxItems)
	}

	// A decision, all the way: its buttons show and nothing was answered.
	m.swipe("mx1", -260)()
	s := m.until("the buttons of the swiped decision", func(s snap) bool { return s.item("mx1").Buttons["allow"][2] > 0 })
	if len(s.App.InboxItems) != n {
		fail("a swipe answered a decision")
	}
	m.shot("inbox-phone-decision.png", w, h)
	time.Sleep(6 * time.Second)
	if s := m.state(); len(s.App.InboxItems) != n || s.item("mx1").Status != "" {
		fail("a swipe answered a decision: %+v", s.App.InboxItems)
	}
	fmt.Println("inbox swipes ok: undo brought the note back, the swiped decision is unanswered")
}

// draw makes frames: the render loop idles, and places are the last frame's.
func (c *cdp) draw() {
	for i := range 3 {
		c.mouse("mouseMoved", float64(2+i), 2, nil)
		time.Sleep(200 * time.Millisecond)
	}
}

func (s snap) item(id string) (it snapItem) {
	for _, x := range s.App.InboxItems {
		if x.ID == id {
			return x
		}
	}
	return it
}

// chip clicks or taps one of the inbox's controls once it holds still.
func (c *cdp) chip(name string, touch bool) {
	r := c.still("the control "+name, func(s snap) [4]float64 { return s.App.InboxChips[name] })
	x, y := r[0]+r[2]/2, r[1]+r[3]/2
	if touch {
		c.touch("touchStart", x, y)
		c.touch("touchEnd", x, y)
	} else {
		for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
			c.mouse(typ, x, y, map[string]any{"button": "left", "buttons": 1, "clickCount": 1})
		}
	}
	c.draw()
}

// still waits until a place is there and did not change for longer than a
// moved row ignores taps.
func (c *cdp) still(what string, at func(snap) [4]float64) (last [4]float64) {
	since := time.Now()
	c.until(what, func(s snap) bool {
		c.draw()
		if r := at(s); r != last {
			last, since = r, time.Now()
		}
		return last[2] > 0 && time.Since(since) > time.Second
	})
	return last
}

// swipe puts a finger on item id's row and moves it by dx; the finger lifts
// with the returned call.
func (c *cdp) swipe(id string, dx float64) (up func()) {
	r := c.still("the row of "+id, func(s snap) [4]float64 { return s.item(id).Buttons["row"] })
	x, y := r[0]+r[2]/2-dx/2, r[1]+r[3]/2
	c.touch("touchStart", x, y)
	const n = 10
	for i := 1; i <= n; i++ {
		time.Sleep(30 * time.Millisecond)
		c.touch("touchMove", x+dx*float64(i)/n, y)
	}
	return func() { c.touch("touchEnd", x+dx, y) }
}

func (c *cdp) touch(typ string, x, y float64) {
	at := []map[string]any{}
	if typ != "touchEnd" {
		at = append(at, map[string]any{"x": x, "y": y})
	}
	if _, err := c.call("Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": at}); err != nil {
		fail("%s: %v", typ, err)
	}
}
