//go:build !js

package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Rows of the list's tree (shell.SnapRow) and the boxes of marked elements
// (shell.Snapshot.Rects), which the flows here click and tap.
type treeRow struct {
	Key    string `json:"key"`
	Depth  int    `json:"depth"`
	Kind   string `json:"kind"`
	Chip   string `json:"chip"`
	Folded bool   `json:"folded"`
}

type newForm struct {
	Group string `json:"group"`
	Name  string `json:"name"`
	Error string `json:"error"`
	Busy  bool   `json:"busy"`
}

// confForm is the form of a group's configuration: what the daemon has and what
// a save would send.
type confForm struct {
	Group   string            `json:"group"`
	Loading bool              `json:"loading"`
	Has     map[string]string `json:"has"`
	Set     map[string]string `json:"set"`
	Restart bool              `json:"restart"`
	Error   string            `json:"error"`
}

type deleteForm struct {
	Ref   string   `json:"ref"`
	Live  []string `json:"live"`
	Error string   `json:"error"`
	Busy  bool     `json:"busy"`
}

func (s state) row(key string) *treeRow {
	if s.App == nil {
		return nil
	}
	for i := range s.App.Tree {
		if s.App.Tree[i].Key == key {
			return &s.App.Tree[i]
		}
	}
	return nil
}

// find waits until the marked element name is drawn, scrolls down to it, and
// returns its box once it holds still. The render loop idles: a pointer move
// draws the next frame.
func (c *cdp) find(name string) ([4]float64, error) {
	var last [4]float64
	for dl := time.Now().Add(45 * time.Second); time.Now().Before(dl); {
		if err := c.act(`window.__kotoE2E.measureLayout()`); err != nil {
			return last, err
		}
		for i := range 2 {
			if _, err := c.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": 2 + i, "y": 2}); err != nil {
				return last, err
			}
			time.Sleep(150 * time.Millisecond)
		}
		st, err := c.state()
		if err != nil {
			return last, err
		}
		if st.App == nil {
			continue
		}
		r := st.App.Rects[name]
		if r[2] > 0 && r[3] > 0 && r == last {
			if h, err := c.eval(`innerHeight`); err != nil {
				return r, err
			} else if h, _ := h.(float64); r[1]+r[3] > h {
				if _, err := c.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": r[0] + r[2]/2, "y": h / 2, "deltaX": 0, "deltaY": 300}); err != nil {
					return r, err
				}
				continue
			}
			return r, nil
		}
		last = r
	}
	return last, fmt.Errorf("%s is not on the screen (last box %v)", name, last)
}

// hit clicks, or with touch taps, the middle of the marked element name.
func (c *cdp) hit(name string, touch bool) error {
	r, err := c.find(name)
	if err != nil {
		return err
	}
	logf("%s at %v", name, r)
	return c.press(r[0]+r[2]/2, r[1]+r[3]/2, touch)
}

func (c *cdp) reload() error {
	if _, err := c.call("Page.reload", map[string]any{"ignoreCache": true}); err != nil {
		return err
	}
	time.Sleep(time.Second) // the old page's state is not the new one's
	_, err := c.until("the app after the reload", 60*time.Second, func(s state) bool {
		return s.Screen == "app" && s.App != nil && s.App.Loaded && len(s.App.Tree) > 0 && s.App.Link == "bridge connected"
	})
	return err
}

// The rows of the goal the session web sets (daemon half, "SETGOAL").
const (
	goalRow = "o/tg/ship"
	webRow  = "s/tg/web"
)

// noJob fails if a row of the tree is a background job's: the client hides
// them (shell showJobs).
func (s state) noJob() error {
	for _, r := range s.App.Tree {
		if strings.HasPrefix(r.Key, "job/") {
			return fmt.Errorf("the tree shows the job %s", r.Key)
		}
	}
	return nil
}

// goalJobFlow: a session's agent sets a goal, the goal's session starts a job
// in the guest. A fresh browser shows the groups only; opened by the chevrons
// the tree has group > session > goal, and the job nowhere.
func (c *cdp) goalJobFlow() (string, error) {
	if st, err := c.state(); err != nil {
		return "", err
	} else if st.App == nil || st.row("g/tg") == nil || !st.row("g/tg").Folded || st.row(webRow) != nil {
		return "", fmt.Errorf("a fresh browser does not come with tg folded")
	}
	if err := c.act(`window.__kotoE2E.send("SETGOAL please")`); err != nil {
		return "", err
	}
	if err := c.hit("fold/g/tg", false); err != nil {
		return "", err
	}
	if _, err := c.until("web with something under it", 60*time.Second, func(s state) bool { r := s.row(webRow); return r != nil && r.Folded }); err != nil {
		return "", err
	}
	if err := c.hit("fold/"+webRow, false); err != nil {
		return "", err
	}
	st, err := c.until("the goal in the tree", 60*time.Second, func(s state) bool { return s.row(goalRow) != nil })
	if err != nil {
		return "", err
	}
	var path []string
	for i, key := range []string{"g/tg", webRow, goalRow} {
		r := st.row(key)
		if r == nil || r.Depth != i {
			return "", fmt.Errorf("row %s is %+v, want depth %d; tree %+v", key, r, i, st.App.Tree)
		}
		path = append(path, key)
	}
	for _, r := range st.App.Tree {
		if strings.Contains(r.Key, "goal-ship") {
			return "", fmt.Errorf("the goal's session has a row elsewhere too: %+v", st.App.Tree)
		}
	}
	return strings.Join(path, " > "), st.noJob()
}

// foldFlow folds the session that set the goal, reloads the page and finds it
// still folded, showing that work goes on in it ("goal" while its own turn is
// over); then opens it, reloads and finds it still open.
func (c *cdp) foldFlow(touch bool) (string, error) {
	toggle := func(want bool) (state, error) {
		if err := c.hit("fold/"+webRow, touch); err != nil {
			return state{}, err
		}
		is := func(s state) bool {
			r := s.row(webRow)
			return r != nil && r.Folded == want && (s.row(goalRow) == nil) == want
		}
		what := fmt.Sprintf("%s folded=%v", webRow, want)
		if _, err := c.until(what, 10*time.Second, is); err != nil {
			return state{}, err
		}
		if err := c.reload(); err != nil {
			return state{}, err
		}
		return c.until(what+" after the reload", 20*time.Second, func(s state) bool {
			return is(s) && (!want || s.row(webRow).Kind == "running" || s.row(webRow).Kind == "goal")
		})
	}
	st, err := toggle(true)
	if err != nil {
		return "", err
	}
	chip := st.row(webRow).Chip
	if _, err := c.shot(map[bool]string{false: "desktop", true: "mobile"}[touch]+"-folded.png", time.Second); err != nil {
		return "", err
	}
	if st, err = toggle(false); err != nil {
		return "", err
	}
	if err := st.noJob(); err != nil {
		return "", err
	}
	if err := c.hit("line/"+goalRow, touch); err != nil {
		return "", err
	}
	want := map[bool]string{false: "desktop", true: "mobile-chat"}[touch]
	if _, err := c.until("the goal's session", 15*time.Second, func(s state) bool { return s.App.Selected == "tg/goal-ship" && s.App.Layout == want }); err != nil {
		return "", err
	}
	if touch {
		if err := c.act(`window.__kotoE2E.back()`); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("session folded, reloaded, still folded with %q; opened, reloaded, still open; the goal's row opens tg/goal-ship", chip), nil
}

// sessionFlow creates session name from the "+" on the group's row, writes
// to it, reloads, deletes it through the panel and the dialog, and reloads.
// All input is real clicks or taps and keys. The daemon half checks after
// (checkDeleted) that nothing of it is left and web is whole.
func (c *cdp) sessionFlow(name string, touch bool) (string, error) {
	where := map[bool]string{false: "desktop", true: "mobile"}[touch]
	chat := map[bool]string{false: "desktop", true: "mobile-chat"}[touch]
	ref, key, note := "tg/"+name, "s/tg/"+name, "note from "+name
	says := func(s state, role, text string) bool {
		return slices.ContainsFunc(s.App.Messages, func(m message) bool { return m.Role == role && strings.Contains(m.Text, text) })
	}

	// create
	plus := "plus/tg"
	if touch {
		plus = "m/new" // the phone shows one group, tg
	}
	if err := c.hit(plus, touch); err != nil {
		return "", err
	}
	if _, err := c.until("the form", 10*time.Second, func(s state) bool { return s.App.New != nil && s.App.New.Group == "tg" }); err != nil {
		return "", err
	}
	if _, err := c.find("new/create"); err != nil {
		return "", err
	}
	if err := c.typeText(name); err != nil { // the field has the focus
		return "", err
	}
	if _, err := c.until("the name typed", 10*time.Second, func(s state) bool { return s.App.New != nil && s.App.New.Name == name }); err != nil {
		return "", err
	}
	if _, err := c.shot(where+"-create.png", time.Second); err != nil {
		return "", err
	}
	if err := c.hit("new/create", touch); err != nil {
		return "", err
	}
	if _, err := c.until(ref+" selected", 20*time.Second, func(s state) bool {
		return s.App.New == nil && s.App.Selected == ref && s.App.Layout == chat && s.row(key) != nil && s.App.Link == "bridge connected"
	}); err != nil {
		return "", err
	}

	// send, without clicking into the message box: it has the focus
	time.Sleep(500 * time.Millisecond)
	if err := c.enterSends(note, where); err != nil {
		return "", err
	}
	if _, err := c.until("the reply, in plan mode", 45*time.Second, func(s state) bool {
		return says(s, "assistant", *reply1+", mode=plan") && !s.App.Running
	}); err != nil {
		return "", err
	}

	// reload
	if err := c.reload(); err != nil {
		return "", err
	}
	if err := c.hit("row/"+ref, touch); err != nil {
		return "", err
	}
	if _, err := c.until("its history", 30*time.Second, func(s state) bool {
		return s.App.Selected == ref && s.App.Layout == chat && userCount(s, note) == 1 && says(s, "assistant", *reply1)
	}); err != nil {
		return "", err
	}

	// delete: first Cancel, then Delete
	open := `window.__kotoE2E.togglePanel()`
	if touch {
		open = `window.__kotoE2E.openSheet()`
	}
	if err := c.act(open); err != nil {
		return "", err
	}
	for _, button := range []string{"del/cancel", "del/delete"} {
		if err := c.hit("panel/delete", touch); err != nil {
			return "", err
		}
		if _, err := c.until("the dialog", 10*time.Second, func(s state) bool {
			d := s.App.Delete
			return d != nil && d.Ref == ref && len(d.Live) == 0
		}); err != nil {
			return "", err
		}
		if button == "del/delete" {
			if _, err := c.shot(where+"-delete.png", time.Second); err != nil {
				return "", err
			}
		}
		if err := c.hit(button, touch); err != nil {
			return "", err
		}
		if button == "del/cancel" {
			if _, err := c.until("the dialog closed, "+ref+" kept", 10*time.Second, func(s state) bool { return s.App.Delete == nil && s.row(key) != nil }); err != nil {
				return "", err
			}
		}
	}
	st, err := c.until(ref+" gone", 60*time.Second, func(s state) bool {
		return s.App.Delete == nil && s.row(key) == nil && s.App.Selected != ref
	})
	if err != nil {
		return "", err
	}
	to := st.App.Selected
	if !touch { // the panel is open since
		if err := c.act(open); err != nil {
			return "", err
		}
	}

	// reload: gone for good; its sibling and the group are not
	if err := c.reload(); err != nil {
		return "", err
	}
	time.Sleep(2 * time.Second) // for a late frame that would bring it back
	if st, err = c.state(); err != nil {
		return "", err
	}
	if st.row(key) != nil || strings.Contains(st.raw, ref) || !touch && st.row("g/tg") == nil || st.row(webRow) == nil {
		return "", fmt.Errorf("after the delete and a reload: tree %+v", st.App.Tree)
	}
	if err := c.hit("row/tg/web", touch); err != nil {
		return "", err
	}
	if _, err := c.until("the sibling's history", 30*time.Second, func(s state) bool {
		return s.App.Selected == "tg/web" && userCount(s, "hello") >= 1
	}); err != nil {
		return "", err
	}
	if touch {
		if err := c.act(`window.__kotoE2E.back()`); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%s: + -> form -> %s in plan mode, first message answered, kept over a reload; Cancel kept it, Delete removed it (then %s), gone after a reload; tg/web has its history", where, ref, to), nil
}

// configFlow changes tg's effort from one value to another in the form that
// the panel (the sheet on the phone) opens, and reads it back from the daemon
// after a reload. A change that restarts the VM needs a real one.
func (c *cdp) configFlow(from, to string, touch bool) (string, error) {
	where := map[bool]string{false: "desktop", true: "mobile"}[touch]
	open := func(want string) error {
		if err := c.act(`window.__kotoE2E.select("tg","web")`); err != nil {
			return err
		}
		panel := `window.__kotoE2E.togglePanel()`
		if touch {
			panel = `window.__kotoE2E.openSheet()`
		}
		if err := c.act(panel); err != nil {
			return err
		}
		if err := c.hit("panel/config", touch); err != nil {
			return err
		}
		st, err := c.until("tg's configuration", 30*time.Second, func(s state) bool { return s.App.Conf != nil && !s.App.Conf.Loading })
		if err != nil {
			return err
		}
		if f := st.App.Conf; f.Group != "tg" || f.Error != "" || f.Has["effort"] != want || len(f.Has) != 10 || len(f.Set) > 0 {
			return fmt.Errorf("form %+v, want tg with all 10 fields, effort %s and no change", *f, want)
		}
		return nil
	}
	if err := open(from); err != nil {
		return "", err
	}
	for _, name := range []string{"conf/effort", "conf/opt/effort/" + to} {
		if err := c.hit(name, touch); err != nil {
			return "", err
		}
	}
	if _, err := c.until("effort "+to+" chosen", 10*time.Second, func(s state) bool {
		f := s.App.Conf
		return f != nil && len(f.Set) == 1 && f.Set["effort"] == to && !f.Restart
	}); err != nil {
		return "", err
	}
	if _, err := c.shot(where+"-config.png", time.Second); err != nil {
		return "", err
	}
	if err := c.hit("conf/save", touch); err != nil {
		return "", err
	}
	if _, err := c.until("the form closed", 30*time.Second, func(s state) bool { return s.App.Conf == nil }); err != nil {
		return "", err
	}
	if err := c.reload(); err != nil {
		return "", err
	}
	if err := open(to); err != nil {
		return "", err
	}
	if err := c.hit("conf/cancel", touch); err != nil {
		return "", err
	}
	if _, err := c.until("the form closed", 10*time.Second, func(s state) bool { return s.App.Conf == nil }); err != nil {
		return "", err
	}
	if err := c.reload(); err != nil { // the panel or the sheet closes with it
		return "", err
	}
	return fmt.Sprintf("%s: the form read all 10 fields, effort %s -> %s saved without a restart, %s after a reload", where, from, to, to), nil
}

// treeFlows runs the flows of the tree on the desktop and on the phone.
func (c *cdp) treeFlows() error {
	var err error
	step := func(name string, fn func() (string, error)) {
		if err != nil {
			return
		}
		var detail string
		if detail, err = fn(); err != nil {
			_, _ = c.shot("fail-"+name+".png", 0)
		}
		flow(name, err, detail)
	}
	view := func(w, h int, dpr float64, mobile bool, layout string) error {
		if err := c.viewport(w, h, dpr, mobile); err != nil {
			return err
		}
		_, err := c.until("layout "+layout, 20*time.Second, func(s state) bool { return s.App != nil && int(s.App.Width) == w && s.App.Layout == layout })
		return err
	}
	if err := view(1280, 800, 1, false, "desktop"); err != nil {
		return err
	}
	if err := c.act(`window.__kotoE2E.select("tg","web")`); err != nil {
		return err
	}
	step("goal-job", c.goalJobFlow)
	step("fold-desktop", func() (string, error) { return c.foldFlow(false) })
	step("session-desktop", func() (string, error) { return c.sessionFlow("rev1", false) })
	step("config-desktop", func() (string, error) { return c.configFlow("high", "low", false) })
	if err == nil {
		if err = c.act(`window.__kotoE2E.back()`); err == nil {
			err = view(390, 844, 2, true, "mobile-tree")
		}
	}
	step("fold-mobile", func() (string, error) { return c.foldFlow(true) })
	step("session-mobile", func() (string, error) { return c.sessionFlow("rev2", true) })
	step("config-mobile", func() (string, error) { return c.configFlow("low", "max", true) })
	if err != nil {
		return err
	}
	// The goal's turn ends, and with its one iteration the goal: its row stays.
	step("goal-over", func() (string, error) {
		if err := c.act(`window.__kotoE2E.select("tg","web")`); err != nil {
			return "", err
		}
		if err := c.act(`window.__kotoE2E.send("RELEASE the goal")`); err != nil {
			return "", err
		}
		st, err := c.until("the goal exhausted", 60*time.Second, func(s state) bool {
			r := s.row(goalRow)
			return r != nil && r.Chip == "exhausted"
		})
		if err != nil {
			return "", err
		}
		return "goal " + st.row(goalRow).Chip + ", its running job not shown", st.noJob()
	})
	return err
}
