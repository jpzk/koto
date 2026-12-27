package main

import (
	"strings"
)

// layoutScenes shoots the layout mock (?mock=1&list=long): the list, a
// thread and the right panel at 1440x900, 900x800 and 390x844.
// On the phone the Stats tab too.
func layoutScenes(base, url string) {
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"desktop", 1440, 900, false}, {"narrow", 900, 800, false}, {"mobile", 390, 844, true}} {
		p := page(base, url, v.w, v.h, v.mobile)
		p.shot("layout-"+v.name+"-list.png", v.w, v.h)
		p.act(`select("main","default")`)
		if v.mobile {
			p.until("mobile chat", func(s snap) bool { return s.App.Layout == "mobile-chat" })
		}
		p.shot("layout-"+v.name+"-thread.png", v.w, v.h)
		p.act(`select("researcher","btc-signal")`)
		if v.mobile {
			p.act(`openSheet()`)
		} else {
			p.until("desktop layout", func(s snap) bool { return strings.HasPrefix(s.App.Layout, "desktop") })
			p.act(`togglePanel()`)
		}
		p.shot("layout-"+v.name+"-panel.png", v.w, v.h)
		if v.mobile {
			// The Stats tab lists the sessions that have sent stats.
			p.act(`select("researcher","goal-btc-signal")`)
			p.act(`select("main","release-1.19.0-candidate-with-a-long-session-name")`)
			p.act(`back()`)
			p.act(`tab("stats")`)
			p.shot("layout-mobile-stats.png", v.w, v.h)
		}
	}
}
