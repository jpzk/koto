package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// stalled prints what a page does that has drawn no frame for a while: whether
// it is shown, whether it asked for a frame and got one, whether the pointer
// reaches it, whether the GPU process answers, and what its main thread runs.
func (c *cdp) stalled(what string) {
	v, err := c.eval(`(async () => {
const within = (p, ms) => Promise.race([p, new Promise(r => setTimeout(() => r("none in " + ms + " ms"), ms))])
const app = document.querySelector("canvas"), was = {...window.__seen}
const t = performance.now()
const raw = await within(new Promise(r => window.__raf(() => r("after " + Math.round(performance.now() - t) + " ms"))), 5000)
const g = document.createElement("canvas").getContext("webgl2"), s = performance.now()
if (g) { g.clear(g.COLOR_BUFFER_BIT); g.readPixels(0, 0, 1, 1, g.RGBA, g.UNSIGNED_BYTE, new Uint8Array(4)) }
const gpu = g ? "answers in " + Math.round(performance.now() - s) + " ms" : "no context"
const own = app && app.getContext("webgl2")
return JSON.stringify({visibility: document.visibilityState, focus: document.hasFocus(), seen: was, "a frame asked for now": raw, gpu, "app's context lost": own ? own.isContextLost() : "no WebGL"})
})()`)
	fmt.Printf("stall %s: %v %v\n", what, v, err)
	at := c.cpuTime()
	fmt.Printf("stall %s: main thread %s\n", what, c.profile(5*time.Second))
	fmt.Printf("stall %s: %.0f ms of CPU in scripts in those 5 s\n", what, c.cpuTime()-at)
}

// profile is where the main thread's time goes in d: the functions with the
// most samples.
func (c *cdp) profile(d time.Duration) string {
	for _, m := range []string{"Profiler.enable", "Profiler.start"} {
		if _, err := c.call(m, nil); err != nil {
			return err.Error()
		}
	}
	time.Sleep(d)
	r, err := c.call("Profiler.stop", nil)
	if err != nil {
		return err.Error()
	}
	var v struct {
		Profile struct {
			Nodes []struct {
				CallFrame struct{ FunctionName string }
				HitCount  int
			}
		}
	}
	if err := json.Unmarshal(r, &v); err != nil {
		return err.Error()
	}
	all, hits := 0, map[string]int{}
	for _, n := range v.Profile.Nodes {
		all += n.HitCount
		hits[n.CallFrame.FunctionName] += n.HitCount
	}
	var names []string
	for n := range hits {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int { return hits[b] - hits[a] })
	var out []string
	for _, n := range names[:min(6, len(names))] {
		out = append(out, fmt.Sprintf("%s %d %%", n, 100*hits[n]/max(1, all)))
	}
	return strings.Join(out, ", ")
}
