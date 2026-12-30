package main

import "time"

// phoneChatScenes shoots what the phone's chat has around its messages: the
// line with the context, CPU, memory and disk (390 and 320 wide), the arrow back
// to the end (?long=100&turn=held) and the pictures the user sent (?images=1).
func phoneChatScenes(base, url string) {
	stats := func(name, more string, w, h int) {
		p := page(base, url+more, w, h, true)
		p.act(`select("main","default")`)
		p.until("the line under the message box", func(s snap) bool { return s.App != nil && len(s.App.UsageLine) > 0 })
		p.shot(name, w, h)
		_, _ = p.call("Page.close", nil)
	}
	stats("stats-phone.png", "", 390, 844)
	stats("stats-phone-320.png", "&usage=high", 320, 568)

	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"phone", 390, 844, true}, {"desktop", 1440, 900, false}} {
		w, h := float64(v.w), float64(v.h)
		p := page(base, url+"&long=100&turn=held", v.w, v.h, v.mobile)
		p.act(`select("main","long")`)
		p.until("the long chat", func(s snap) bool { return s.App != nil && len(s.App.Messages) >= 50 })
		p.act(`send("run it again")`)
		p.shot("arrow-"+v.name+"-end.png", v.w, v.h)
		for range 6 {
			p.mouse("mouseWheel", w*0.6, h*0.4, map[string]any{"deltaX": 0, "deltaY": -150})
			time.Sleep(300 * time.Millisecond)
		}
		p.shot("arrow-"+v.name+"-up.png", v.w, v.h)
		if v.mobile {
			p.click(stopX, stopY) // the turn ends with a line of its own, below
			p.shot("arrow-"+v.name+"-new.png", v.w, v.h)
			p.click(w-30, stopY-64)
			p.shot("arrow-"+v.name+"-back.png", v.w, v.h)
		}
		_, _ = p.call("Page.close", nil)

		p = page(base, url+"&images=1", v.w, v.h, v.mobile)
		p.act(`select("main","sent")`)
		p.until("the sent pictures", func(s snap) bool { return s.App != nil && len(s.App.Messages) >= 4 })
		time.Sleep(3 * time.Second) // they load; a build without them has none to wait for
		p.shot("sent-"+v.name+".png", v.w, v.h)
		_, _ = p.call("Page.close", nil)
	}
}

// Where the phone's message box has Stop while a turn runs.
const stopX, stopY = 304, 776

func (c *cdp) click(x, y float64) {
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		c.mouse(typ, x, y, map[string]any{"button": "left", "buttons": 1, "clickCount": 1})
	}
}
