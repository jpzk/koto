package main

import (
	"fmt"
	"slices"
	"time"
)

// longScenes measures a frame of the wasm build in the browser with a
// conversation of 100, 1000 and 5000 entries (?mock=1&long=N), at rest (a
// pointer that moves draws them) and while a reply streams, and shoots the
// longest one. The time is that of the animation frame's callback, all the
// client does for a frame.
func longScenes(base, url string) {
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"desktop", 1440, 900, false}, {"phone", 390, 844, true}} {
		for _, n := range []int{100, 1000, 5000} {
			p := page(base, fmt.Sprintf("%s&long=%d", url, n), v.w, v.h, v.mobile)
			if _, err := p.eval(`window.__frames = []; (() => { const raf = window.requestAnimationFrame.bind(window)
window.requestAnimationFrame = f => raf(t => { const s = performance.now(); f(t); window.__frames.push(performance.now() - s) }) })()`); err != nil {
				fail("timer: %v", err)
			}
			p.act(`select("main","long")`)
			p.until("the long chat", func(s snap) bool { return s.App != nil && len(s.App.Messages) >= n/2 })
			p.frames(3, true)
			idle := p.frames(7, true)
			if n == 5000 {
				p.shot("long-"+v.name+".png", v.w, v.h)
			}
			p.act(`send("run it again")`)
			p.frames(2, false)
			stream := p.frames(7, false)
			fmt.Printf("wasm frame %s n=%d idle-ms %s stream-ms %s\n", v.name, n, spread(idle), spread(stream))
			_, _ = p.call("Page.close", nil)
		}
	}
}

// frames waits for n more frames and returns how long each took, in ms.
// With poke the pointer moves, which draws them.
func (c *cdp) frames(n int, poke bool) []float64 {
	if _, err := c.eval(`window.__frames.length = 0`); err != nil {
		fail("frames: %v", err)
	}
	for dl, i := time.Now().Add(4*time.Minute), 0; time.Now().Before(dl); i++ {
		if poke {
			c.mouse("mouseMoved", float64(200+i%2), 300, nil)
		}
		time.Sleep(100 * time.Millisecond)
		v, err := c.eval(`window.__frames`)
		if err != nil {
			fail("frames: %v", err)
		}
		var ms []float64
		for _, f := range v.([]any) {
			ms = append(ms, f.(float64))
		}
		if len(ms) >= n {
			return ms
		}
	}
	fail("no %d frames in 4 minutes", n)
	return nil
}

// spread is the median of ms with the least and the most.
func spread(ms []float64) string {
	slices.Sort(ms)
	return fmt.Sprintf("%.1f (%.1f to %.1f, %d frames)", ms[len(ms)/2], ms[0], ms[len(ms)-1], len(ms))
}
