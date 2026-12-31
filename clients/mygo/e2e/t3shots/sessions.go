package main

import (
	"fmt"
	"time"
)

// hit clicks, or on the phone taps, the marked element name
// (shell.Snapshot.Rects), scrolling down to it if it must.
func (c *cdp) hit(name string, touch bool) {
	var last [4]float64
	for dl := time.Now().Add(2 * time.Minute); time.Now().Before(dl); { // a frame of this size takes seconds on a busy host
		c.act(`measureLayout()`)
		for i := range 2 { // the render loop idles: a pointer move draws a frame
			c.mouse("mouseMoved", float64(2+i), 2, nil)
			time.Sleep(150 * time.Millisecond)
		}
		r := c.state().App.Rects[name]
		if r[2] == 0 || r != last {
			last = r
			continue
		}
		v, _ := c.eval(`innerHeight`)
		if h, _ := v.(float64); r[1]+r[3] > h {
			c.mouse("mouseWheel", r[0]+r[2]/2, h/2, map[string]any{"deltaX": 0, "deltaY": 300})
			continue
		}
		x, y := r[0]+r[2]/2, r[1]+r[3]/2
		if touch {
			for _, p := range []struct {
				typ string
				at  []map[string]any
			}{{"touchStart", []map[string]any{{"x": x, "y": y}}}, {"touchEnd", []map[string]any{}}} {
				if _, err := c.call("Input.dispatchTouchEvent", map[string]any{"type": p.typ, "touchPoints": p.at}); err != nil {
					fail("tap %s: %v", name, err)
				}
			}
			return
		}
		for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
			c.mouse(typ, x, y, map[string]any{"button": "left", "buttons": 1, "clickCount": 1})
		}
		return
	}
	fail("%s is not on the screen (last box %v)", name, last)
}

func (c *cdp) mouse(typ string, x, y float64, more map[string]any) {
	ev := map[string]any{"type": typ, "x": x, "y": y}
	for k, v := range more {
		ev[k] = v
	}
	if _, err := c.call("Input.dispatchMouseEvent", ev); err != nil {
		fail("%s: %v", typ, err)
	}
}

// sessionScenes shoots the tree partly folded, main's open decision showing
// on its folded row, then the new-session form, the session's menu and the
// delete dialog, free and blocked, and the form of a group's configuration, at
// 1440x900 and 390x844.
func sessionScenes(base, url string) {
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"desktop", 1440, 900, false}, {"mobile", 390, 844, true}} {
		shot := func(p *cdp, what string) { p.shot(fmt.Sprintf("session-%s-%s.png", v.name, what), v.w, v.h) }
		p := page(base, url, v.w, v.h, v.mobile)
		plus := "plus/researcher"
		if v.mobile { // one group at a time
			plus = "m/new"
			p.hit("m/group", true)
			shot(p, "groups")
			p.hit("menu/researcher", true)
		} else {
			p.hit("fold/g/main", false)
		}
		p.hit("fold/o/researcher/btc-signal", v.mobile)
		p.mouse("mouseMoved", float64(v.w)/2, 2, nil)
		shot(p, "folded")

		p.hit(plus, v.mobile)
		p.until("the form", func(s snap) bool { return s.App.New != nil })
		time.Sleep(500 * time.Millisecond)
		if _, err := p.call("Input.insertText", map[string]any{"text": "review"}); err != nil {
			fail("insertText: %v", err)
		}
		shot(p, "create")
		p.hit("new/cancel", v.mobile)
		p.until("the form closed", func(s snap) bool { return s.App.New == nil })

		for _, s := range []struct{ session, what string }{{"sol-mev", "delete"}, {"btc-signal", "delete-blocked"}} {
			p := page(base, url, v.w, v.h, v.mobile)
			p.act(fmt.Sprintf(`select("researcher",%q)`, s.session))
			if v.mobile {
				p.act(`openSheet()`)
			} else {
				if s.what == "delete" {
					p.hit("top/more", false)
					shot(p, "menu")
					p.hit("top/more", false) // closes it
				}
				p.act(`togglePanel()`)
			}
			if v.mobile && s.what == "delete" {
				shot(p, "menu")
			}
			p.hit("panel/delete", v.mobile)
			p.until("the dialog", func(s snap) bool { return s.App.Delete != nil })
			shot(p, s.what)
		}

		p = page(base, url, v.w, v.h, v.mobile)
		p.act(`select("researcher","btc-signal")`)
		if v.mobile {
			p.act(`openSheet()`)
		} else {
			p.act(`togglePanel()`)
		}
		p.hit("panel/config", v.mobile)
		p.until("the configuration", func(s snap) bool { return s.App.Conf != nil && !s.App.Conf.Loading })
		p.hit("conf/network", v.mobile)
		p.until("its values", func(s snap) bool { return s.App.Rects["conf/opt/network/full"][2] > 0 })
		shot(p, "config-values")
		p.hit("conf/opt/network/full", v.mobile)
		p.until("full chosen", func(s snap) bool { return s.App.Conf != nil && s.App.Conf.Set["network"] == "full" })
		shot(p, "config")
	}
}
