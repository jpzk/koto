package shell

// groupconfig.go: the form that changes a group's configuration, from the
// session's menu or its panel, with the fields and rules of the TUI's
// edit-group dialog (tui/editgroup.go). Only what was changed is sent. A
// field the daemon did not report stays locked: saving it could overwrite a
// value nobody saw.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// confField is one field of the form.
type confField struct {
	key, label string
	opts       []string          // its values; none: free text
	risky      map[string]string // the values that open the VM up, and how
	restart    bool              // applies when the VM starts
	note       string            // shown once it is changed
	hint       string            // of a text field
}

// confFields has the order, values and restart flags of tui/groupopts.go.
var confFields = []confField{
	{key: "provider", label: "Provider", opts: []string{"claudesdk", "venice", "openai", "minimax"}, note: "From the next turn on."},
	{key: "model", label: "Model", note: "From the next turn on."},
	{key: "effort", label: "Effort", opts: []string{"", "low", "medium", "high", "xhigh", "max"}, note: "From the next turn on."},
	{key: "network", label: "Network", opts: []string{"none", "wan", "lan", "full"}, restart: true, risky: map[string]string{
		"wan": "Reaches the public internet.", "lan": "Reaches the host's LAN.", "full": "Reaches the internet and the host's LAN."}},
	{key: "size", label: "VM size", opts: []string{"small", "medium", "large", "xlarge"}, restart: true},
	{key: "root", label: "Root", opts: []string{"no", "yes"}, restart: true, risky: map[string]string{"yes": "Sudo without a password in the VM."}},
	{key: "autostart", label: "Autostart", opts: []string{"no", "yes"}, note: "From the daemon's next start on."},
	{key: "kvm", label: "Nested KVM", opts: []string{"no", "yes"}, restart: true, risky: map[string]string{"yes": "The guest gets hardware virtualization."}},
	{key: "ports", label: "Ports", restart: true, hint: "8080, 3000"},
	{key: "allow", label: "Allow list", note: "Applies at once, within what Network allows.", hint: "*.github.com, 10.0.0.0/8"},
}

// otherModel in the model's select opens a field for an id. It has a space,
// which no id has.
const otherModel = "other model"

const configTimeout = 30 * time.Second

var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

// groupConf is the open form.
type groupConf struct {
	open, loading, busy bool
	group               string
	orig                map[string]string  // as the daemon has it; a missing key is locked
	val                 map[string]*string // as the form has it
	other               string             // the id typed for otherModel
	providers           []string           // with a login; nil: not known, all are offered
	models              []backend.Model    // of the provider shown
	modelsErr           string
	restart             bool // saved before, the restart it needs is still to come
	err, errAt          string
	pick                map[string]*bool // the lists of values, by field: open or not
}

// picking is the field whose list of values is open, "" for none.
func (f *groupConf) picking() string {
	for _, d := range confFields {
		if p := f.pick[d.key]; p != nil && *p {
			return d.key
		}
	}
	return ""
}

func (a *App) configBackend() backend.ConfigBackend {
	cb, _ := a.be.(backend.ConfigBackend)
	return cb
}

// EditGroup opens the form for group. UI thread.
func (a *App) EditGroup(group string) {
	cb := a.configBackend()
	if cb == nil || a.group(group) == nil {
		return
	}
	f := &groupConf{open: true, loading: true, group: group, val: map[string]*string{}, pick: map[string]*bool{}}
	for _, d := range confFields {
		f.val[d.key] = new(string)
	}
	a.conf = f
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, configTimeout)
		defer cancel()
		got, err := cb.GroupConfig(ctx, group)
		a.post(func() {
			a.tel.fail(telemetry.ConfigFailed, err)
			if a.conf != f {
				return
			}
			f.loading = false
			if err != nil {
				f.err = callText(err)
				return
			}
			f.orig, f.providers = got.Values, got.Providers
			for k, p := range f.val {
				*p = f.orig[k]
			}
			a.loadModels(f)
		})
	}()
}

// loadModels asks for the models of the provider the form shows.
func (a *App) loadModels(f *groupConf) {
	p := *f.val["provider"]
	f.models, f.modelsErr = nil, ""
	if p == "" {
		return
	}
	cb := a.configBackend()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, configTimeout)
		defer cancel()
		ms, err := cb.Models(ctx, f.group, p)
		a.post(func() {
			if a.conf != f || *f.val["provider"] != p {
				return // closed, or another provider by now
			}
			if f.models = ms; err != nil {
				f.modelsErr = "No list of models: " + callText(err)
			}
		})
	}()
}

// providerChanged: a model belongs to its provider, so another one starts
// with its default, and the group's own with the group's model.
func (a *App) providerChanged(f *groupConf) {
	*f.val["model"], f.other = "", ""
	if *f.val["provider"] == f.orig["provider"] {
		*f.val["model"] = f.orig["model"]
	}
	a.loadModels(f)
}

func (f *groupConf) locked(key string) bool {
	_, ok := f.orig[key]
	return !ok
}

// value is field key as it would be sent, or what is wrong with it.
func (f *groupConf) value(key string) (string, error) {
	v := *f.val[key]
	switch {
	case key == "model" && v == otherModel:
		if v = strings.TrimSpace(f.other); v == "" {
			return "", errors.New("Enter a model id.")
		}
		if !modelRE.MatchString(v) {
			return "", errors.New("A model id has letters, digits and . _ : / @ + - only.")
		}
	case key == "ports":
		return portList(v)
	case key == "allow":
		return commaList(v), nil
	}
	return v, nil
}

// changes is what a save sends and whether the VM must start again for it;
// at names a field with a bad value.
func (f *groupConf) changes() (set map[string]string, restart bool, at string, err error) {
	set, restart = map[string]string{}, f.restart
	for _, d := range confFields {
		if f.locked(d.key) {
			continue
		}
		v, err := f.value(d.key)
		if err != nil {
			return nil, false, d.key, err
		}
		if v != f.orig[d.key] {
			set[d.key] = v
			restart = restart || d.restart
		}
	}
	return set, restart, "", nil
}

// portList is "8080, 3000" as "8080,3000", by the TUI's rules.
func portList(s string) (string, error) {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1024 || n > 65535 {
			return "", fmt.Errorf("%s is not a port from 1024 to 65535.", p)
		}
		if p = strconv.Itoa(n); slices.Contains(out, p) {
			return "", fmt.Errorf("Port %s is there twice.", p)
		}
		out = append(out, p)
	}
	if len(out) > 32 {
		return "", errors.New("At most 32 ports.")
	}
	return strings.Join(out, ","), nil
}

func commaList(s string) string {
	var out []string
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return strings.Join(out, ",")
}

// groupWork is what a restart of group's VM cuts off.
func (a *App) groupWork(group string) (work []string) {
	n := a.groupNode(group)
	if n == nil || !n.g.Running {
		return nil
	}
	for _, s := range n.sessions {
		if a.sessionWorking(s.ref) {
			work = append(work, "the turn in "+sessionName(s.ref.Session))
		}
		for _, j := range s.s.Jobs {
			if j.Status == "running" {
				work = append(work, "job "+j.ID)
			}
		}
	}
	return work
}

// firstFew is "a, b, c and 4 more".
func firstFew(s []string) string {
	if len(s) > 4 {
		return strings.Join(s[:3], ", ") + fmt.Sprintf(" and %d more", len(s)-3)
	}
	return strings.Join(s, ", ")
}

// saveGroup sends what the form changed. A VM that is stopped takes it when
// it starts and is left alone.
func (a *App) saveGroup() {
	f := a.conf
	if f == nil || f.busy || f.loading {
		return
	}
	set, restart, at, err := f.changes()
	if err != nil {
		f.err, f.errAt = err.Error(), at
		return
	}
	restart = restart && a.vmUp(f.group)
	if len(set) == 0 && !restart {
		return
	}
	f.busy, f.err, f.errAt = true, "", ""
	cb := a.configBackend()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, deleteTimeout) // as long: the bridge waits 3 minutes for a VM
		defer cancel()
		got, err := cb.SetGroupConfig(ctx, f.group, set, restart)
		a.post(func() {
			a.tel.fail(telemetry.ConfigFailed, err)
			f.busy = false
			mine := a.conf == f && f.open
			switch {
			case err == nil && mine:
				a.conf = nil
			case err != nil && !mine:
				a.errText = "configure " + f.group + ": " + callText(err)
			case err != nil:
				f.failed(set, restart, got, err)
			}
		})
	}()
}

// failed keeps the form open. What was saved all the same is the daemon's
// now, and a restart that did not happen is still to come.
func (f *groupConf) failed(set map[string]string, restart bool, got backend.ConfigSaved, err error) {
	if f.err = callText(err); errors.Is(err, context.DeadlineExceeded) {
		f.err = "No answer in time. Open the form again to see what was saved."
	}
	if !got.Saved {
		if _, sent := set["allow"]; sent && strings.Contains(f.err, "allow") {
			f.errAt = "allow"
		}
		return
	}
	for k, v := range set {
		if now, ok := got.Values[k]; ok && (k != "model" || v != "") { // "" comes back as the default's name
			v = now
		}
		f.orig[k] = v
	}
	f.restart = restart && !got.Restarted
}

// ---- drawing ----

// configRow is the panel's row that opens the form.
func (a *App) configRow(c *ui.Context) {
	if a.configBackend() == nil {
		return
	}
	group, m := a.selected.Group, a.metrics()
	label := "Configure " + group
	b := ui.ButtonBase(c.Key("panel/config")).Label(label).PaddingX(rowPad).MinHeight(max(btnH, a.touchMin())).
		Radius(radS).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(m.sub).SingleLine().Shrink(1).MinWidth(0)
	})
	if b.Hovered() {
		b.Background(c.Theme().SurfaceHover)
	}
	a.mark("panel/config", b)
	if b.Clicked() {
		a.EditGroup(group)
	}
}

func (a *App) groupForm(c *ui.Context) {
	f := a.conf
	if f == nil {
		return
	}
	if !f.open || a.group(f.group) == nil {
		a.conf = nil
		return
	}
	t := c.Theme()
	_, h := c.Size()
	ui.Modal(c.Key("groupconf"), &f.open, func() {
		a.dialogColumn(c, "conf", func() {
			ui.Text(c, "Configure "+f.group).FontSize(txtL).Bold().SingleLine()
			set, restart, at, bad := f.changes()
			switch {
			case f.loading:
				ui.Text(c, "Reading the configuration.").FontSize(txtM).TextColor(t.TextMuted)
			case f.orig != nil:
				// The title, what follows and the dialog's own edges keep
				// their room; the fields scroll in the rest.
				ui.Scroll(c.Key("fields")).MaxHeight(max(120, h-250)).Gap(sp2).AlignItems(ui.Stretch).Children(func() {
					for _, d := range confFields {
						_, changed := set[d.key]
						msg := ""
						if at == d.key {
							msg = bad.Error()
						}
						a.confRow(c, f, d, changed, msg)
					}
				})
			}
			up := a.vmUp(f.group)
			note, col := "", t.TextMuted
			switch work := a.groupWork(f.group); {
			case f.busy || !restart:
			case !up:
				note = "The VM is stopped. What it needs a start for applies then."
			case len(work) > 0:
				note, col = "The restart of the VM cuts off "+firstFew(work)+". Queued messages stay.", t.Warning
			default:
				note = "The VM restarts. Nothing is running in it."
			}
			if note != "" {
				a.mark("conf/note", ui.Text(c, note).FontSize(txtS).TextColor(col))
			}
			if f.err != "" && f.errAt == "" {
				a.mark("conf/error", ui.Text(c, f.err).FontSize(txtS).TextColor(t.Danger))
			}
			ok, cancel := "Save", "Cancel"
			if restart = restart && up; restart {
				if ok = "Save and restart"; len(set) == 0 {
					ok = "Restart"
				}
			}
			if f.busy {
				if ok, cancel = "Saving", "Close"; restart {
					ok = "Restarting"
				}
			}
			ui.Row(c).Gap(sp2).Justify(ui.End).Children(func() {
				if a.dialogButton(c, "conf/cancel", cancel, nil, false).Clicked() {
					f.open = false
				}
				off := f.busy || f.loading || bad != nil || len(set) == 0 && !restart
				if a.dialogButton(c, "conf/save", ok, &t.Accent, off).Clicked() {
					a.saveGroup()
				}
			})
		})
	})
}

// confRow is a field: its label and control, and a line under them if there
// is something to say. bad is what is wrong with its value.
func (a *App) confRow(c *ui.Context, f *groupConf, d confField, changed bool, bad string) {
	t, m := c.Theme(), a.metrics()
	v := f.val[d.key]
	ui.Column(c.Key("conf/" + d.key)).Gap(sp1).AlignItems(ui.Stretch).Shrink(0).Children(func() {
		ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
			wt := wtNormal
			if changed {
				wt = wtBold
			}
			ui.Text(c, d.label).FontSize(m.sub).FontWeight(wt).Width(88).Shrink(0).NoWrap()
			switch {
			case f.locked(d.key):
				ui.Text(c, "unknown").FontSize(m.sub).TextColor(t.TextMuted)
			case d.key == "model":
				a.confSelect(c, f, d, v, f.modelOptions())
			case d.opts != nil:
				opts := d.opts
				if d.key == "provider" && f.providers != nil {
					opts = slices.DeleteFunc(slices.Clone(opts), func(p string) bool {
						return p != f.orig["provider"] && !slices.Contains(f.providers, p)
					})
				}
				a.confSelect(c, f, d, v, opts)
			default:
				a.confInput(c, f, d.key, d.label, d.hint, v)
			}
		})
		if d.key == "model" && *v == otherModel {
			ui.Row(c).PaddingStart(88 + sp2).Children(func() { a.confInput(c, f, "other", "Model id", "model id", &f.other) })
		}
		note, col := "", t.TextMuted
		switch risk := d.risky[*v]; {
		case f.locked(d.key):
			note = "The daemon did not report it, so it cannot be changed here."
		case bad != "":
			note, col = bad, t.Danger
		case f.errAt == d.key:
			note, col = f.err, t.Danger
		case risk != "":
			if note = risk; changed {
				col = t.Warning
			}
		case changed && d.key == "ports" && commaList(*v) != "":
			note, col = "Opens these ports of the VM on the host.", t.Warning
		case changed && d.key == "allow" && commaList(*v) == "":
			note, col = "Without a list the VM reaches all that Network allows. Applies at once.", t.Warning
		case d.key == "model" && f.modelsErr != "":
			note = f.modelsErr
		case changed:
			note = d.note
		}
		if note != "" {
			ui.Row(c).PaddingStart(88 + sp2).Children(func() {
				a.mark("conf/note/"+d.key, ui.Text(c, note).FontSize(txtS).TextColor(col).Shrink(1).MinWidth(0))
			})
		}
	})
}

// modelOptions: the provider's default, the group's own model if the list
// does not have it, the list, and any other.
func (f *groupConf) modelOptions() []string {
	out := []string{""}
	if m := f.orig["model"]; m != "" && *f.val["provider"] == f.orig["provider"] {
		out = append(out, m)
	}
	for _, m := range f.models {
		if !slices.Contains(out, m.ID) {
			out = append(out, m.ID)
		}
	}
	return append(out, otherModel)
}

func (f *groupConf) optionText(key, v string) string {
	switch {
	case key == "model" && v == "":
		return "provider default"
	case v == "":
		return "default"
	}
	if key == "model" {
		for _, m := range f.models {
			if m.ID == v && m.Name != "" {
				return m.Name
			}
		}
	}
	return v
}

func (a *App) confInput(c *ui.Context, f *groupConf, key, label, hint string, v *string) {
	m := a.metrics()
	in := ui.TextInput(c.Key("in/"+key), v).Label(label).Placeholder(hint).FontSize(m.sub).
		MinHeight(max(btnH, a.touchMin())).Grow(1).Shrink(1).MinWidth(0).Disabled(f.busy)
	a.mark("conf/"+key, in)
	if in.Changed() {
		f.err, f.errAt = "", ""
	}
	if in.Submitted() {
		a.saveGroup()
	}
}

// confSelect is a field with a list of values.
func (a *App) confSelect(c *ui.Context, f *groupConf, d confField, v *string, opts []string) {
	t, m := c.Theme(), a.metrics()
	_, winH := c.Size()
	h := max(btnH, a.touchMin())
	if f.pick[d.key] == nil {
		f.pick[d.key] = new(bool)
	}
	sel := ui.SelectBaseOpen(c.Key("sel/"+d.key), v, f.pick[d.key])
	b := sel.Trigger
	text := f.optionText(d.key, *v)
	b.Label(d.label + ": " + text).Grow(1).Shrink(1).MinWidth(0).MinHeight(h).PaddingX(sp3).Gap(sp2).Radius(radS).
		AlignItems(ui.Center).Background(t.SurfaceHover).Disabled(f.busy).Children(func() {
		ui.Text(c, text).FontSize(m.sub).SingleLine().Grow(1).Shrink(1).MinWidth(0)
		ui.Icon(c, icChevDown).Width(iconS).Height(iconS).TextColor(t.TextMuted).Shrink(0)
	})
	a.mark("conf/"+d.key, b)
	sel.Popup(func(panel ui.Element) {
		panel.Padding(sp1).Radius(radS).Background(t.Background).Border(1, t.Border).MinWidth(b.Bounds().W).MaxWidth(a.width - 2*sp4)
		ui.Scroll(c).MaxHeight(max(4*h, winH/2)).AlignItems(ui.Stretch).Children(func() {
			for _, o := range opts {
				it := sel.Item(o).MinHeight(h).PaddingX(sp3).Radius(radS).AlignItems(ui.Center).Shrink(0)
				if it.Highlighted() || o == *v {
					it.Background(t.SurfaceHover)
				}
				it.Children(func() { ui.Text(c, f.optionText(d.key, o)).FontSize(m.sub).SingleLine().Shrink(1).MinWidth(0) })
				a.mark("conf/opt/"+d.key+"/"+o, it)
			}
		})
	})
	if b.Changed() {
		f.err, f.errAt = "", ""
		if d.key == "provider" {
			a.providerChanged(f)
		}
	}
}
