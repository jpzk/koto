//go:build !js

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"time"
)

// The location flows: the device's position is emulated, the permission is
// the browser's own, and every tap is raw input where the last frame drew
// the button.

// watchGeo records what the page asks the browser's geolocation, from its
// first script on, and each window.open instead of opening a tab: the map
// is a page on the internet.
const watchGeo = `window.__geo = [];
for (const name of ["getCurrentPosition", "watchPosition"]) {
  const real = Geolocation.prototype[name];
  Geolocation.prototype[name] = function (ok, fail, opt) {
    window.__geo.push(name + " " + JSON.stringify(opt));
    return real.call(this, ok, fail, opt);
  };
}
window.__maps = [];
window.open = function (u) { window.__maps.push(String(u)); return null; };`

// The emulated place, and how it is sent.
const (
	geoLat, geoLon, geoAcc = 52.5200066, 13.404954, 11.6
	geoExact               = "52.52001, 13.40495 ±12 m"
	geoApprox              = "52.52, 13.40 ±1 km"
	geoAsk                 = `getCurrentPosition {"enableHighAccuracy":true,"maximumAge":0,"timeout":15000}`
)

func (c *cdp) geoSetting(setting string) error {
	origin, _, _ := strings.Cut(strings.TrimPrefix(*appURL, "http://"), "/")
	_, err := c.call("Browser.setPermission", map[string]any{"permission": map[string]any{"name": "geolocation"}, "setting": setting, "origin": "http://" + origin})
	return err
}

func (c *cdp) geoEmulate() error {
	_, err := c.call("Emulation.setGeolocationOverride", map[string]any{"latitude": geoLat, "longitude": geoLon, "accuracy": geoAcc})
	return err
}

// strList is a page's array of strings.
func (c *cdp) strList(expr string) (out []string, err error) {
	v, err := c.eval("JSON.stringify(" + expr + ")")
	if err != nil {
		return nil, err
	}
	s, _ := v.(string)
	return out, json.Unmarshal([]byte(s), &out)
}

// asked wants the page to have asked for the position n times, once each.
func (c *cdp) asked(when string, n int) error {
	got, err := c.strList("window.__geo")
	if err != nil {
		return err
	}
	for _, g := range got {
		if g != geoAsk {
			return fmt.Errorf("%s: the page called %s, want %s", when, g, geoAsk)
		}
	}
	if len(got) != n {
		return fmt.Errorf("%s: the page asked for the position %d times, want %d", when, len(got), n)
	}
	return nil
}

func (c *cdp) pressButton(name string, touch bool) error {
	x, y, err := c.button(name)
	if err != nil {
		return err
	}
	return c.press(x, y, touch)
}

// tapLocation opens the attach menu and picks Location.
func (c *cdp) tapLocation(touch bool) error {
	if err := c.pressButton("attach", touch); err != nil {
		return err
	}
	return c.pressButton("location", touch)
}

func (c *cdp) placeIs(want string) error {
	_, err := c.until(fmt.Sprintf("the location chip %q", want), 20*time.Second, func(s state) bool { return s.App != nil && s.App.Place == want })
	return err
}

// chipFits wants the chip's buttons inside the window, 44 high on touch.
func (c *cdp) chipFits(w int, touch bool) error {
	for _, name := range []string{"place-remove", "place-exact", "place-approx"} {
		if _, _, err := c.button(name); err != nil {
			return err
		}
		st, err := c.state()
		if err != nil {
			return err
		}
		if r := st.App.Rects["composer/"+name]; r[0] < 0 || r[0]+r[2] > float64(w) || touch && r[3] < 44 {
			return fmt.Errorf("%s at %v in a window %d wide", name, r, w)
		}
	}
	return nil
}

// locationFlow is the feature at one size, over the mock.
func locationFlow(w, h int, touch bool) (string, error) {
	c, err := newPage(*cdpBase)
	if err != nil {
		return "", err
	}
	defer func() { _, _ = c.call("Page.close", nil) }()
	for _, m := range []string{"Page.bringToFront", "Runtime.enable", "Page.enable"} {
		if _, err := c.call(m, nil); err != nil {
			return "", err
		}
	}
	if _, err := c.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": watchGeo}); err != nil {
		return "", err
	}
	name := map[bool]string{true: "mobile", false: "desktop"}[touch]
	shot := func(what string) func() error {
		return func() error { _, err := c.shot("location-"+what+"-"+name+".png", time.Second); return err }
	}
	act := func(js string) func() error { return func() error { return c.act(js) } }
	press := func(button string) func() error { return func() error { return c.pressButton(button, touch) } }
	place := func(want string) func() error { return func() error { return c.placeIs(want) } }
	asked := func(when string, n int) func() error { return func() error { return c.asked(when, n) } }
	setting := func(s string) func() error { return func() error { return c.geoSetting(s) } }
	locate := func() error { return c.tapLocation(touch) }
	js := func(src string) func() error { return func() error { _, err := c.eval(src); return err } }
	sent := func(s state) (out string) {
		for _, m := range s.App.Messages {
			if m.Role == "user" && strings.Contains(m.Text, "[location: ") {
				out = m.Text
			}
		}
		return out
	}
	steps := []func() error{
		setting("granted"), // so that a read without a tap would work, and show
		c.geoEmulate,
		func() error { return c.openMock("", w, h, touch) },
		act(`window.__kotoE2E.measureLayout()`),
		act(`window.__kotoE2E.select("main","default")`),
		func() error { return c.focusComposer(touch) },
		func() error { return c.typeText("hi") },
		press("attach"),
		func() error { _, _, err := c.button("location"); return err },
		shot("menu"),
		asked("before the tap on Location", 0),
		press("location"),
		place(geoExact),
		asked("after the tap", 1),
		func() error { return c.chipFits(w, touch) },
		shot("exact"),
		press("place-approx"),
		place(geoApprox),
		shot("approx"),
		press("place-exact"),
		place(geoExact),
		func() error {
			st, err := c.state()
			if err == nil && (sent(st) != "" || st.App.Draft != "hi") {
				err = fmt.Errorf("before Send: draft %q, sent %q", st.App.Draft, sent(st))
			}
			return err
		},
		press("place-remove"),
		place(""),
		// Again, and send it with the text, approximate.
		locate,
		place(geoExact),
		press("place-approx"),
		place(geoApprox),
		press("send"),
		func() error {
			st, err := c.until("the sent message", 15*time.Second, func(s state) bool { return sent(s) != "" })
			if err == nil && !regexp.MustCompile(`^hi\n\[location: 52\.52, 13\.40 ±1 km, \d{4}-\d\d-\d\dT\d\d:\d\dZ\]$`).MatchString(sent(st)) {
				err = fmt.Errorf("sent %q", sent(st))
			}
			if err == nil && (st.App.Place != "" || st.App.Draft != "") {
				err = fmt.Errorf("after Send: place %q, draft %q", st.App.Place, st.App.Draft)
			}
			return err
		},
		func() error {
			_, err := c.until("the turn to end", 30*time.Second, func(s state) bool { return !s.App.Running })
			return err
		},
		// The block asks before the map opens.
		func() error {
			const url = "https://www.openstreetmap.org/?mlat=52.52&mlon=13.40#map=12/52.52/13.40"
			x, y, err := c.linkAt(geoApprox, url)
			if err == nil {
				err = shot("block")()
			}
			if err == nil {
				err = c.press(x, y, touch)
			}
			if err != nil {
				return err
			}
			if _, err = c.until("the dialog", 10*time.Second, func(s state) bool { return s.App.Confirm == url && s.App.ConfirmBtn[2] > 0 }); err != nil {
				return err
			}
			if err = shot("ask")(); err != nil {
				return err
			}
			if maps, err := c.strList("window.__maps"); err != nil || len(maps) != 0 {
				return fmt.Errorf("before the answer: opened %q (%v)", maps, err)
			}
			st, err := c.state()
			if err != nil {
				return err
			}
			b := st.App.ConfirmBtn
			if err := c.press(b[0]+b[2]/2, b[1]+b[3]/2, touch); err != nil {
				return err
			}
			time.Sleep(time.Second)
			if maps, err := c.strList("window.__maps"); err != nil || len(maps) != 1 || maps[0] != url {
				return fmt.Errorf("after Open: opened %q (%v), want %s", maps, err, url)
			}
			return nil
		},
		// Refused, then allowed and tried again.
		setting("denied"),
		locate,
		place("denied"),
		shot("denied"),
		setting("granted"),
		c.geoEmulate,
		press("place-retry"),
		place(geoExact),
		press("place-remove"),
		// The device has no position.
		func() error { _, err := c.call("Emulation.setGeolocationOverride", map[string]any{}); return err },
		locate,
		place("unavailable"),
		press("place-remove"),
		c.geoEmulate,
		asked("over all taps", 5),
		// What the emulation cannot do: a timeout, an answer that comes after
		// the session changed, a page that is not secure.
		js(`navigator.geolocation.getCurrentPosition = (ok, fail) => setTimeout(() => fail({code: 3}), 50)`),
		locate,
		place("timeout"),
		press("place-remove"),
		js(`navigator.geolocation.getCurrentPosition = (ok) => { window.__late = () => ok({timestamp: Date.now(), coords: {latitude: 1, longitude: 2, accuracy: 3}}) }`),
		locate,
		place("asking"),
		act(`window.__kotoE2E.select("researcher","btc-signal")`),
		place(""),
		js(`window.__late()`),
		func() error { time.Sleep(time.Second); return c.placeIs("") },
		act(`window.__kotoE2E.select("main","default")`),
		func() error { time.Sleep(time.Second); return c.placeIs("") },
		js(`Object.defineProperty(window, "isSecureContext", {value: false, configurable: true})`),
		locate,
		place("insecure"),
	}
	for i, step := range steps {
		if err := step(); err != nil {
			_, _ = c.shot("fail-location-"+name+".png", 0)
			return "", fmt.Errorf("step %d: %w", i+1, err)
		}
	}
	return fmt.Sprintf("%dx%d: no read before the tap on Location, then one fresh getCurrentPosition per tap; chip exact and approximate, removed, sent on Send only; the map asks first; denied and retry, unavailable, timeout, late answer after a session switch dropped, no secure page", w, h), nil
}

// locationDaemonFlow sends a place exact and approximate through koto-web
// and the daemon, and compares what the guest got as its prompt.
func locationDaemonFlow(c *cdp) (string, error) {
	if err := c.geoSetting("granted"); err != nil {
		return "", err
	}
	if err := c.geoEmulate(); err != nil {
		return "", err
	}
	if err := c.act(`window.__kotoE2E.measureLayout()`); err != nil {
		return "", err
	}
	var out []string
	for _, v := range []struct{ name, where string }{{"exact", geoExact}, {"approximate", geoApprox}} {
		if _, err := c.until("an idle chat", 45*time.Second, func(s state) bool { return !s.App.Running }); err != nil {
			return "", err
		}
		steps := []func() error{
			func() error { return c.act(fmt.Sprintf("window.__kotoE2E.setDraft(%q)", v.name)) },
			func() error { return c.tapLocation(false) },
			func() error { return c.placeIs(geoExact) },
			func() error {
				if v.name == "exact" {
					return nil
				}
				return c.pressButton("place-approx", false)
			},
			func() error { return c.placeIs(v.where) },
			func() error { return c.pressButton("send", false) },
		}
		for i, step := range steps {
			if err := step(); err != nil {
				return "", fmt.Errorf("%s, step %d: %w", v.name, i+1, err)
			}
		}
		got, err := waitReceived("location", v.name, 1)
		if err != nil {
			return "", err
		}
		stamp, ok := strings.CutPrefix(got.Got, v.name+"\n[location: "+v.where+", ")
		at, terr := time.Parse("2006-01-02T15:04Z]", stamp)
		if off := time.Since(at); !ok || terr != nil || off < 0 || off > 5*time.Minute {
			return "", fmt.Errorf("%s: the guest got %q, want one line with %s and the time", v.name, got.Got, v.where)
		}
		out = append(out, fmt.Sprintf("%q", got.Got))
		if _, err := c.until("the location block", 30*time.Second, func(s state) bool {
			for _, l := range s.App.Links {
				if l.Text == v.where {
					return true
				}
			}
			return false
		}); err != nil {
			return "", err
		}
	}
	if _, err := c.until("the last turn to end", 45*time.Second, func(s state) bool { return !s.App.Running }); err != nil {
		return "", err
	}
	return "the guest's prompts: " + strings.Join(out, ", "), nil
}

// locationOnly runs the mock flows alone on the e2e build in dir.
func locationOnly(dir string) error {
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	*appURL = srv.URL + "/"
	locationFlows()
	return nil
}

func locationFlows() {
	detail, err := locationFlow(1440, 900, false)
	flow("location-desktop", err, detail)
	detail, err = locationFlow(390, 844, true)
	flow("location-mobile", err, detail)
}
