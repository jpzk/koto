package shell

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// confCall is one save as the backend gets it.
type confCall struct {
	set     map[string]string
	restart bool
}

func confHarness(t *testing.T, w, h int, on func(group string, set map[string]string, restart bool) error) *harness {
	t.Helper()
	hs := newHarnessWith(t, mock.Options{Layout: true, OnConfig: on})
	hs.app.MeasureLayout()
	hs.tt.SetSize(w, h)
	hs.measure()
	return hs
}

func (h *harness) editGroup(group string) *groupConf {
	h.t.Helper()
	h.app.EditGroup(group)
	f := h.app.conf
	h.drainUntil("the configuration", func() bool { return !f.loading && (f.orig == nil || f.models != nil || f.modelsErr != "") })
	h.measure()
	return f
}

// choose picks an option of a field as the operator does.
func (h *harness) choose(label, key, value string) {
	h.t.Helper()
	if _, open := h.app.rects["conf/opt/"+key+"/"+value]; !open {
		h.click(label)
	}
	h.measure()
	r, ok := h.app.rects["conf/opt/"+key+"/"+value]
	if !ok {
		h.t.Fatalf("%s has no option %q; texts %q", key, value, h.tt.Texts())
	}
	h.tt.ClickAt(r[0]+r[2]/2, r[1]+r[3]/2)
	h.measure()
	if got := *h.app.conf.val[key]; got != value {
		h.t.Fatalf("%s is %q, want %q", key, got, value)
	}
}

// The form opens from the header's menu on the desktop and from the sheet on
// the phone, fits the window with every field, and scrolls between its title
// and its buttons, which stay on the screen.
func TestGroupFormFits(t *testing.T) {
	for _, sz := range layoutSizes {
		h := confHarness(t, sz.w, sz.h, nil)
		a := h.app
		a.Select(Ref{"infrastructure-nightly-sweeps", "default"})
		h.tt.Frame()
		if a.mobile {
			a.OpenChat()
			h.tt.Frame()
			h.click("Context")
			h.measure()
			if r := a.rects["panel/config"]; r[1]+r[3] > float32(sz.h) {
				h.tt.Wheel(160, 400, 0, 2000)
				h.tt.Advance(time.Second)
				h.measure()
			}
			h.click("Configure infrastructure-nightly-sweeps")
		} else {
			h.click("Session menu")
			h.tt.Frame()
			if err := h.tt.ChooseMenuItem("Configure infrastructure-nightly-sweeps"); err != nil {
				t.Fatalf("menu %q: %v", h.tt.Menu(), err)
			}
		}
		f := a.conf
		if f == nil || f.group != "infrastructure-nightly-sweeps" {
			t.Fatalf("%d: form %+v", sz.w, f)
		}
		h.drainUntil("the models", func() bool { return f.models != nil })
		// The tallest it gets: a risk or a note on many rows, and the warning.
		*f.val["network"], *f.val["root"], *f.val["kvm"], *f.val["model"], *f.val["ports"] = "full", "yes", "yes", otherModel, "80"
		f.err = strings.Repeat("the daemon said no ", 5)
		h.measure()
		if bad := h.layoutProblems(); len(bad) > 0 {
			t.Errorf("%d: %s", sz.w, strings.Join(bad, "\n"))
		}
		for name, r := range a.rects {
			if !strings.HasPrefix(name, "conf/") {
				continue
			}
			if r[0] < 0 || r[0]+r[2] > float32(sz.w) {
				t.Errorf("%d: %s spans %v to %v", sz.w, name, r[0], r[0]+r[2])
			}
			if name == "conf/save" || name == "conf/cancel" {
				if r[1]+r[3] > float32(sz.h) {
					t.Errorf("%d: %s ends at %v, below the window", sz.w, name, r[1]+r[3])
				}
			}
			if a.mobile && !strings.HasPrefix(name, "conf/note") && name != "conf/error" && r[3] < TouchTarget {
				t.Errorf("%d: %s is %v high", sz.w, name, r[3])
			}
		}
		for _, d := range confFields {
			if a.rects["conf/"+d.key][2] == 0 {
				t.Errorf("%d: no field %s", sz.w, d.key)
			}
		}
	}
}

// Only what differs from the daemon's configuration is sent, and the VM is
// restarted only if one of the changes needs it and it runs.
func TestGroupFormSendsChanges(t *testing.T) {
	for _, tc := range []struct {
		name, group string
		edit        map[string]string
		want        map[string]string // nil: nothing is sent
		restart     bool
		button      string
	}{
		{"nothing", "main", nil, nil, false, "Save"},
		{"effort", "main", map[string]string{"effort": "low"}, map[string]string{"effort": "low"}, false, "Save"},
		{"effort back to the default", "main", map[string]string{"effort": ""}, map[string]string{"effort": ""}, false, "Save"},
		{"network", "main", map[string]string{"network": "none"}, map[string]string{"network": "none"}, true, "Save and restart"},
		{"network and back", "main", map[string]string{"network": "wan"}, nil, false, "Save"},
		{"size, root, kvm", "main", map[string]string{"size": "large", "root": "yes", "kvm": "yes"},
			map[string]string{"size": "large", "root": "yes", "kvm": "yes"}, true, "Save and restart"},
		{"autostart", "main", map[string]string{"autostart": "yes"}, map[string]string{"autostart": "yes"}, false, "Save"},
		{"ports", "main", map[string]string{"ports": " 8080, 3000 "}, map[string]string{"ports": "8080,3000"}, true, "Save and restart"},
		{"spaces are no ports", "main", map[string]string{"ports": " , "}, nil, false, "Save"},
		{"allow", "main", map[string]string{"allow": "a.com , 10.0.0.1 - 10.0.0.9"}, map[string]string{"allow": "a.com,10.0.0.1 - 10.0.0.9"}, false, "Save"},
		{"a stopped VM is not started", "builder", map[string]string{"network": "none"}, map[string]string{"network": "none"}, false, "Save"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan confCall, 4)
			h := confHarness(t, 1440, 900, func(_ string, set map[string]string, restart bool) error {
				calls <- confCall{set, restart}
				return nil
			})
			f := h.editGroup(tc.group)
			for k, v := range tc.edit {
				*f.val[k] = v
			}
			h.measure()
			h.want(tc.button)
			h.app.saveGroup()
			if tc.want == nil {
				if f.busy || len(calls) > 0 {
					t.Fatal("a save without a change was sent")
				}
				return
			}
			h.drainUntil("the save", func() bool { return h.app.conf == nil })
			if got := <-calls; !maps.Equal(got.set, tc.want) || got.restart != tc.restart {
				t.Errorf("sent %+v, want %v restart %v", got, tc.want, tc.restart)
			}
		})
	}
}

// Clicks through the selects: another provider takes its default model along,
// and a risky value says what it opens.
func TestGroupFormSelects(t *testing.T) {
	for _, sz := range bothLayouts {
		t.Run(sz.name, func(t *testing.T) {
			calls := make(chan confCall, 1)
			h := confHarness(t, sz.w, sz.h, func(_ string, set map[string]string, restart bool) error {
				calls <- confCall{set, restart}
				return nil
			})
			f := h.editGroup("main")
			h.click("Provider: claudesdk")
			h.measure()
			for _, p := range []string{"venice", "minimax"} { // no login for them
				if _, ok := h.app.rects["conf/opt/provider/"+p]; ok {
					t.Errorf("%s is offered", p)
				}
			}
			h.choose("Provider: claudesdk", "provider", "openai")
			h.drainUntil("its models", func() bool { return len(f.models) == 1 })
			if *f.val["model"] != "" {
				t.Errorf("model %q stays with another provider", *f.val["model"])
			}
			h.measure()
			h.choose("Model: provider default", "model", "gpt-5.5")
			h.choose("Provider: openai", "provider", "claudesdk")
			if *f.val["model"] != "claude-opus-5" {
				t.Errorf("model %q, want the group's own back", *f.val["model"])
			}
			h.choose("Network: wan", "network", "full")
			h.want("Reaches the internet and the host's LAN.")
			h.click("Save and restart")
			h.drainUntil("the save", func() bool { return h.app.conf == nil })
			if got := <-calls; !maps.Equal(got.set, map[string]string{"network": "full"}) || !got.restart {
				t.Errorf("sent %+v", got)
			}
		})
	}
}

// Bad values are named under their field and never sent.
func TestGroupFormRefuses(t *testing.T) {
	h := confHarness(t, 390, 844, func(string, map[string]string, bool) error { t.Error("sent"); return nil })
	for _, tc := range []struct{ key, val, other, want string }{
		{"ports", "80", "", "80 is not a port from 1024 to 65535."},
		{"ports", "8080 x", "", "x is not a port from 1024 to 65535."},
		{"ports", "8080,08080", "", "Port 8080 is there twice."},
		{"model", otherModel, " ", "Enter a model id."},
		{"model", otherModel, "a b", "A model id has letters, digits and . _ : / @ + - only."},
	} {
		f := h.editGroup("main")
		*f.val[tc.key], f.other = tc.val, tc.other
		h.measure()
		h.want(tc.want)
		h.app.saveGroup()
		if f.busy {
			t.Errorf("%s %q: sent", tc.key, tc.val)
		}
	}
}

// A field the daemon did not report is locked and not sent, whatever is in it.
func TestGroupFormLocked(t *testing.T) {
	h := confHarness(t, 320, 640, nil)
	f := h.editGroup("main")
	delete(f.orig, "network")
	*f.val["network"] = "full"
	h.measure()
	h.want("unknown")
	h.wantNoLabel("Network: full")
	if set, restart, _, err := f.changes(); len(set) > 0 || restart || err != nil {
		t.Errorf("changes %v %v %v", set, restart, err)
	}
}

// The warning names what the restart cuts off.
func TestGroupFormWarnsOfWork(t *testing.T) {
	h := confHarness(t, 390, 844, nil)
	h.drainUntil("activity", func() bool { return len(h.app.activity) == 3 })
	f := h.editGroup("researcher")
	*f.val["effort"] = "low"
	h.measure()
	if r := h.app.rects["conf/note"]; r[2] != 0 {
		t.Error("a warning without a restart")
	}
	*f.val["size"] = "large"
	h.measure()
	h.want("The restart of the VM cuts off job Kq2b9xLm, the turn in goal-btc-signal, job Vn3xTz8e, job Hd5rWq1c. Queued messages stay.")
	f = h.editGroup("builder")
	*f.val["size"] = "large"
	h.measure()
	h.want("The VM is stopped. What it needs a start for applies then.")
}

// An error keeps the form with what was typed. If the values were saved and
// only the restart failed, that is what is left to do.
func TestGroupFormFails(t *testing.T) {
	h := confHarness(t, 390, 844, func(string, map[string]string, bool) error { return errors.New("allow: bad entry \"x y\"") })
	f := h.editGroup("main")
	*f.val["allow"] = "x y"
	h.app.saveGroup()
	h.drainUntil("the error", func() bool { return f.err != "" })
	h.want("allow: bad entry \"x y\"")
	if h.app.conf != f || f.busy || f.errAt != "allow" || *f.val["allow"] != "x y" || f.orig["allow"] != "" {
		t.Fatalf("form %+v", f)
	}

	f = h.editGroup("main")
	*f.val["size"], *f.val["model"] = "large", ""
	f.failed(map[string]string{"size": "large", "model": ""}, true,
		backend.ConfigSaved{Saved: true, Values: map[string]string{"size": "large", "model": "claude-opus-5"}}, errors.New("saved, but the restart failed: no KVM"))
	h.measure()
	h.want("saved, but the restart failed: no KVM")
	h.want("Restart")
	if set, restart, _, _ := f.changes(); len(set) != 0 || !restart {
		t.Errorf("left to do: %v, restart %v", set, restart)
	}
}

// Closed while it saves, the form says how that went in the error line; a
// second save cannot start meanwhile.
func TestGroupFormClosedWhileSaving(t *testing.T) {
	gate := make(chan struct{})
	calls := make(chan confCall, 4)
	h := confHarness(t, 1440, 900, func(_ string, set map[string]string, restart bool) error {
		calls <- confCall{set, restart}
		<-gate
		return errors.New("no")
	})
	f := h.editGroup("main")
	*f.val["effort"] = "low"
	h.app.saveGroup()
	h.app.saveGroup()
	h.measure()
	h.click("Close")
	h.measure()
	if h.app.conf != nil {
		t.Fatal("Close leaves the form open")
	}
	close(gate)
	h.drainUntil("the error", func() bool { return h.app.errText != "" })
	if h.app.errText != "configure main: no" || len(calls) != 1 {
		t.Errorf("error %q, %d calls", h.app.errText, len(calls))
	}
}

// The form's fields are the TUI's.
func TestGroupFormFields(t *testing.T) {
	var keys, restart []string
	for _, d := range confFields {
		if keys = append(keys, d.key); d.restart {
			restart = append(restart, d.key)
		}
	}
	if want := []string{"provider", "model", "effort", "network", "size", "root", "autostart", "kvm", "ports", "allow"}; !slices.Equal(keys, want) {
		t.Errorf("fields %q", keys)
	}
	if want := []string{"network", "size", "root", "kvm", "ports"}; !slices.Equal(restart, want) {
		t.Errorf("restart for %q", restart)
	}
}
