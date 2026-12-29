package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	longSizes  = flag.String("long-n", "100,1000,5000", "with -long: the entries of the conversations")
	longFrames = flag.Int("long-frames", 30, "with -long: how many frames are timed, or as many as five minutes give")
	longTrace  = flag.Bool("long-trace", false, "with -long: print each frame with its start, for a look at what it waited for")
)

// timeFrames times each animation frame's callback, all the client does for a
// frame, and the part of it inside WebGL calls: there the page waits for the
// GPU process, which draws in software in a headless browser. The slowest GL
// call is named. On a busy host wall time is mostly waiting: compare the CPU
// time (cpuTime).
const timeFrames = `(() => {
window.__frames = []
let gl = 0, worst = 0, name = ""
const proto = WebGL2RenderingContext.prototype
for (const k of Object.getOwnPropertyNames(proto)) {
  const d = Object.getOwnPropertyDescriptor(proto, k)
  if (typeof d.value !== "function" || k === "constructor") continue
  proto[k] = function (...a) {
    const s = performance.now(), r = d.value.apply(this, a), t = performance.now() - s
    gl += t
    if (t > worst) { worst = t; name = k }
    return r
  }
}
const raf = window.requestAnimationFrame.bind(window)
window.requestAnimationFrame = f => raf(t => {
  gl = worst = 0; name = ""
  const s = performance.now(); f(t)
  window.__frames.push([performance.timeOrigin + s, performance.now() - s, gl, worst, name])
})
})()`

// frame is one animation frame, times in ms.
type frame struct {
	at, wall, gl, worst float64 // at: Unix time; worst: the slowest GL call
	call                string
	cpu                 float64 // of the page's main thread, all its scripts
}

// longScenes measures a frame of the wasm build in the browser with long
// conversations (?mock=1&long=N), at rest (a pointer that moves draws them)
// and while a turn runs, and shoots the one of 5000 entries.
func longScenes(base, url string) {
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"desktop", 1440, 900, false}, {"phone", 390, 844, true}} {
		for _, s := range strings.Split(*longSizes, ",") {
			n, err := strconv.Atoi(s)
			if err != nil {
				fail("-long-n: %v", err)
			}
			p := page(base, fmt.Sprintf("%s&turn=held&long=%d", url, n), v.w, v.h, v.mobile)
			if _, err := p.eval(timeFrames); err != nil {
				fail("timer: %v", err)
			}
			p.act(`select("main","long")`)
			p.until("the long chat", func(s snap) bool { return s.App != nil && len(s.App.Messages) >= n/2 })
			run := func(state string, poke bool) {
				p.frames(3, poke)
				busy, stolen := procStat()
				fs := p.frames(*longFrames, poke)
				b, st := procStat()
				fmt.Printf("wasm frame %s %s n=%d: cpu-ms %s, steal %.0f %%, wall-ms %s, outside GL %s\n", v.name, state, n,
					spread(fs, func(f frame) float64 { return f.cpu }), 100*(st-stolen)/max(1, b-busy+st-stolen),
					spread(fs, func(f frame) float64 { return f.wall }), spread(fs, func(f frame) float64 { return f.wall - f.gl }))
				if *longTrace {
					for _, f := range fs {
						fmt.Printf("trace %s %s n=%d at %.0f cpu %.1f wall %.1f gl %.1f worst %.1f %s\n", v.name, state, n, f.at, f.cpu, f.wall, f.gl, f.worst, f.call)
					}
				}
			}
			run("idle", true)
			if n == 5000 {
				p.shot("long-"+v.name+".png", v.w, v.h)
			}
			p.act(`send("run it again")`)
			run("stream", false)
			_, _ = p.call("Page.close", nil)
		}
	}
}

// frames waits for n more frames, or five minutes. With poke the pointer
// moves, which draws them.
func (c *cdp) frames(n int, poke bool) (fs []frame) {
	if _, err := c.eval(`window.__frames.length = 0`); err != nil {
		fail("frames: %v", err)
	}
	if _, err := c.call("Performance.enable", map[string]any{"timeDomain": "threadTicks"}); err != nil {
		fail("cpu time: %v", err)
	}
	cpu := c.cpuTime()
	for dl, i := time.Now().Add(5*time.Minute), 0; len(fs) < n && time.Now().Before(dl); i++ {
		if poke {
			c.mouse("mouseMoved", float64(200+i%2), 300, nil)
		}
		time.Sleep(50 * time.Millisecond)
		v, err := c.eval(`window.__frames`)
		if err != nil {
			fail("frames: %v", err)
		}
		new := v.([]any)[len(fs):]
		if len(new) == 0 {
			continue
		}
		now := c.cpuTime()
		each := (now - cpu) / float64(len(new))
		cpu = now
		for _, f := range new {
			f := f.([]any)
			fs = append(fs, frame{f[0].(float64), f[1].(float64), f[2].(float64), f[3].(float64), f[4].(string), each})
		}
	}
	if len(fs) < 3 {
		fail("%d frames in five minutes, want %d", len(fs), n)
	}
	return fs
}

// cpuTime is the CPU time the page's main thread spent in scripts so far, in ms.
func (c *cdp) cpuTime() float64 {
	r, err := c.call("Performance.getMetrics", nil)
	if err != nil {
		fail("cpu time: %v", err)
	}
	var v struct {
		Metrics []struct {
			Name  string
			Value float64
		}
	}
	if err := json.Unmarshal(r, &v); err != nil {
		fail("cpu time: %v", err)
	}
	for _, m := range v.Metrics {
		if m.Name == "ScriptDuration" {
			return m.Value * 1000
		}
	}
	fail("no ScriptDuration in the metrics")
	return 0
}

// procStat is the time the CPUs of this machine worked, and the time its host
// gave to others while they wanted to (steal), in ticks.
func procStat() (busy, steal float64) {
	b, _ := os.ReadFile("/proc/stat")
	var user, nice, sys, idle, wait, irq, soft float64
	_, _ = fmt.Sscanf(string(b), "cpu %g %g %g %g %g %g %g %g", &user, &nice, &sys, &idle, &wait, &irq, &soft, &steal)
	return user + nice + sys + irq + soft, steal
}

// spread is the median of what of gives, with the middle half and the most.
func spread(fs []frame, of func(frame) float64) string {
	ms := make([]float64, len(fs))
	for i, f := range fs {
		ms[i] = of(f)
	}
	slices.Sort(ms)
	n := len(ms)
	return fmt.Sprintf("%.1f (%.1f to %.1f, most %.1f, %d frames)", ms[n/2], ms[n/4], ms[n*3/4], ms[n-1], n)
}
