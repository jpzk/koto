package shell

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/qrscan"
)

// Login is the screen before the app: the camera scans the QR code of
// `koto web pair`, or the user enters the address and the code under it
// (docs/DESIGN.md, "Pairing"). UI thread only, but for what says otherwise.
//
// In the browser only this page's own koto-web is ever asked to log in. A code of
// another one goes there as a page of the browser, never as a request. An app has
// no page: SetServer has it log in where the fields say.

const (
	// refusedHint is after how many refused codes in a row the screen says to
	// make a new one. The bridge never tells a wrong code from a dead one.
	refusedHint = 3
	// scanAgain is how long a scanned code rests that could not be checked, by
	// a lost connection say. A refused one never goes twice: a few wrong tries
	// kill the code the bridge has.
	scanAgain = 3 * time.Second
	// passedFor is how long another koto's code must be out of the picture,
	// once the user said no to it, before it is asked about again.
	passedFor = 2 * time.Second
)

// Camera is the platform's camera and its live picture over the canvas.
type Camera interface {
	// Open asks for the camera and starts it. look gets a few pictures a
	// second, w by h gray values it must not keep; it takes its time, so it
	// does not run on the UI thread. failed says why there is no camera, or
	// none any more. After Close nothing is called for this Open.
	Open(look func(pix []byte, w, h int), failed func(CameraError))
	// Place shows the picture in box, cut to clip, both in content DIPs, at
	// the content zoom.
	Place(box, clip ui.Rect, zoom float32)
	Hide()
	// Close stops the camera itself, not just the picture.
	Close()
}

// CameraError is why there is no camera.
type CameraError string

// The reasons.
const (
	CameraDenied   CameraError = "denied"
	CameraMissing  CameraError = "missing"
	CameraBusy     CameraError = "busy"
	CameraInsecure CameraError = "insecure"
	CameraFailed   CameraError = "failed"
)

func (e CameraError) Error() string {
	switch e {
	case CameraDenied:
		return "The camera is blocked for this page. Allow it in the browser's site settings."
	case CameraMissing:
		return "No camera found."
	case CameraBusy:
		return "Another app is using the camera."
	case CameraInsecure:
		return "The camera needs a secure page: open koto over https or on localhost."
	}
	return "The camera did not start."
}

// Login is the login screen. submit posts a code to this page's koto-web, off
// the UI thread; done follows a good one.
type Login struct {
	submit func(ctx context.Context, code string) error
	post   func(func())
	done   func()
	now    func() time.Time

	camera Camera
	origin string           // this page's
	visit  func(url string) // leaves the page
	zoom   *Zoom

	typing bool   // the fields show, not the scanner
	why    string // why they do, if the user did not ask for them
	again  bool   // the camera may be tried (again)
	on     bool   // the camera is open
	run    int    // counts Opens: what an earlier one says is late

	address, code string
	err           string
	note          string // under the picture: what was scanned is no pairing code
	busy          bool
	link          bool // a pairing link's code is checked: no camera yet
	refused       int  // codes the bridge refused in a row
	stale         bool // the last one was scanned

	tried    map[string]time.Time // scanned codes, and until when they rest (zero: for good)
	ask      *PairLink            // another koto's code, waiting for the user
	passed   PairLink             // the last one the user said no to
	passedAt time.Time            // when it was last seen
	leaving  string               // the host the browser goes to
	in       bool                 // logged in: the camera stays off

	server func(ctx context.Context, origin, code string) error // an app's: pairs with origin
	unkept bool                                                 // an app's: the login ends with it
	back   func()                                               // an app's: to the login it still has

	scroll dragScroll
	field  ui.Rect // where the last frame drew the code field
}

// NewLogin returns the login screen with the fields; SetScanner gives it the
// camera. post runs fn on the UI thread and redraws.
func NewLogin(submit func(ctx context.Context, code string) error, post func(func()), done func()) *Login {
	return &Login{submit: submit, post: post, done: done, now: time.Now, typing: true, tried: map[string]time.Time{}, zoom: NewZoom(nil)}
}

// SetScanner opens the screen on the scanner. cam is nil where there is none
// (native builds). origin is this page's location.origin, visit goes to an
// address in place of this page, and zoom is the content zoom.
func (l *Login) SetScanner(cam Camera, origin string, visit func(url string), zoom *Zoom) {
	l.camera, l.origin, l.address, l.visit, l.zoom = cam, origin, origin, visit, zoom
	l.typing, l.again = cam == nil, cam != nil
	if cam == nil {
		l.why = "No camera here."
	}
}

// SetServer opens the screen of an app, on the fields: pair logs in at the
// address in them, address is the last one. kept is whether the login outlasts
// the app. back, if set, leaves the screen for the login the app still has.
func (l *Login) SetServer(address string, kept bool, pair func(ctx context.Context, origin, code string) error, back func()) {
	l.address, l.unkept, l.server, l.back = address, !kept, pair, back
	l.typing, l.again = true, false
}

// split takes a pairing link pasted into a field apart, so that the address it
// leads to is seen before the login.
func (l *Login) split() {
	for _, s := range []string{l.address, l.code} {
		if p, err := ParsePairLink(strings.TrimSpace(s)); err == nil {
			l.address, l.code = p.Origin, p.Code
			return
		}
	}
}

// Busy reports whether a code is being checked.
func (l *Login) Busy() bool { return l.busy }

// Err is the last error shown, if any.
func (l *Login) Err() string { return l.err }

// Scanning reports whether the camera is on.
func (l *Login) Scanning() bool { return l.on }

// Field is where the last frame drew the code field (e2e driver), zero while
// the scanner shows.
func (l *Login) Field() ui.Rect { return l.field }

// SetCode replaces the typed code.
func (l *Login) SetCode(s string) { l.code = s }

// loginCode returns the 6 hex digits in s, typed or pasted in any case, with
// spaces or a dash in the middle.
func loginCode(s string) (string, bool) {
	s = strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s))
	if len(s) == 7 && s[3] == '-' {
		s = s[:3] + s[4:]
	}
	return s, isCode(s)
}

// Submit logs in with the fields.
func (l *Login) Submit() {
	if l.busy {
		return
	}
	if l.server != nil {
		l.split()
	}
	code, ok := loginCode(l.code)
	if !ok {
		l.err = "The code is 6 characters, 0-9 and a-f, like a3f 9c1."
		return
	}
	if l.server != nil {
		origin, err := parseTyped(l.address)
		if err != nil {
			l.err = err.Error()
			return
		}
		l.address = origin
		l.submit = func(ctx context.Context, code string) error { return l.server(ctx, origin, code) }
		l.send(code)
		return
	}
	// This page's own address needs no https: the page is here already.
	if l.address != l.origin {
		origin, err := parseTyped(l.address)
		if err != nil {
			l.err = err.Error()
			return
		}
		if origin != l.origin {
			l.leave(PairLink{Origin: origin, Code: code})
			return
		}
	}
	l.send(code)
}

// Pair logs in with the code of the pairing link the page was opened with.
func (l *Login) Pair(code string) {
	if l.busy {
		return
	}
	code, ok := loginCode(code)
	if !ok {
		l.err = "This pairing link has no valid code."
		return
	}
	l.link, l.ask, l.leaving = true, nil, ""
	l.send(code)
}

// send has this page's koto-web check code.
func (l *Login) send(code string) {
	l.busy, l.err, l.note, l.stale = true, "", "", false
	scanned := !l.typing
	go func() {
		err := l.submit(context.Background(), code)
		l.post(func() {
			l.busy, l.link = false, false
			if err == nil {
				l.code, l.refused, l.in = "", 0, true
				l.stop()
				l.done()
				return
			}
			l.err = err.Error()
			l.tried[code] = l.now().Add(scanAgain)
			if errors.Is(err, backend.ErrBadCode) {
				l.tried[code] = time.Time{}
				l.refused++
				l.stale = scanned
			}
		})
	}()
}

// leave goes to another koto-web, which logs in with the code as from its own
// pairing link.
func (l *Login) leave(p PairLink) {
	l.stop()
	l.ask, l.err, l.note, l.code, l.leaving = nil, "", "", "", p.Host()
	if l.visit != nil {
		l.visit(p.Origin + "/#pair=" + p.Code)
	}
}

// ---- the scanner ----

// start opens the camera while the scanner shows.
func (l *Login) start() {
	if l.on || l.in || l.typing || l.link || l.leaving != "" || l.camera == nil {
		return
	}
	l.on = true
	l.run++
	run := l.run
	late := func(fn func()) {
		l.post(func() {
			if l.on && l.run == run {
				fn()
			}
		})
	}
	l.camera.Open(func(pix []byte, w, h int) {
		if text, ok := qrscan.Decode(pix, w, h); ok {
			late(func() { l.scanned(text) })
		}
	}, func(e CameraError) {
		late(func() {
			l.stop()
			l.typing, l.why, l.again, l.note = true, e.Error(), e != CameraInsecure, ""
		})
	})
}

func (l *Login) stop() {
	if l.on {
		l.on = false
		l.camera.Close()
	}
}

// scanned takes the text of a code in the picture. The same code comes again
// with every picture.
func (l *Login) scanned(text string) {
	if l.busy || l.ask != nil {
		return
	}
	p, err := ParsePairLink(text)
	if err != nil {
		l.note = err.Error()
		return
	}
	l.note = ""
	now := l.now()
	if p.Origin != l.origin {
		if p == l.passed && now.Sub(l.passedAt) < passedFor {
			l.passedAt = now
			return
		}
		l.ask, l.err, l.stale = &p, "", false
		return
	}
	if until, ok := l.tried[p.Code]; ok && (until.IsZero() || now.Before(until)) {
		return
	}
	l.send(p.Code)
}

// refuse says no to the other koto in question.
func (l *Login) refuse() { l.passed, l.passedAt, l.ask = *l.ask, l.now(), nil }

// show switches between the scanner and the fields.
func (l *Login) show(typing bool) {
	l.typing, l.why, l.err, l.note, l.ask, l.stale, l.leaving = typing, "", "", "", nil, false, ""
	if typing {
		l.stop()
	}
}

// ---- the view ----

// View draws the screen.
func (l *Login) View(c *ui.Context) {
	c.SetTheme(theme)
	t := c.Theme()
	if c.Shortcut(0, ui.KeyEscape) {
		switch {
		case l.ask != nil:
			l.refuse()
		case l.leaving != "":
			l.leaving = ""
		case l.typing && l.again:
			l.show(false)
		}
	}
	l.start()
	l.field = ui.Rect{}
	w, h := c.Size()
	// A phone on its side, or with its keyboard up, scrolls.
	sc := ui.Scroll(c.Key("login/scroll")).Fill().Background(t.Background).Children(func() {
		ui.Column(c).FillWidth().MinHeight(h).AlignItems(ui.Center).Justify(ui.Center).Padding(16).Children(func() {
			ui.Column(c).FillWidth().MaxWidth(340).Gap(12).Padding(20).Background(t.Surface).Shrink(0).Children(func() {
				ui.Text(c, "koto").Bold().FontSize(txtXL)
				switch {
				case l.leaving != "":
					l.leavingView(c)
				case l.ask != nil:
					l.askView(c)
				case l.typing:
					l.fieldsView(c)
				default:
					l.scanView(c, min(min(w-32, 340)-40, max(h-260, 160)), h)
				}
			})
		})
	})
	l.scroll.attach(c, sc)
	if l.on && l.ask != nil {
		l.camera.Hide()
	}
}

func (l *Login) scanView(c *ui.Context, side, h float32) {
	t := c.Theme()
	ui.Text(c, "Scan the QR code from koto web pair.").TextColor(t.TextMuted)
	w, _ := c.Size()
	ui.Column(c.Key("login/camera")).Width(side).Height(side).Shrink(0).AlignSelf(ui.Center).Background(t.Background).
		Justify(ui.Center).AlignItems(ui.Center).Draw(func(_ *ui.Painter, r ui.Rect) {
		if l.on && l.ask == nil {
			l.camera.Place(r, ui.Rect{W: w, H: h}, l.zoom.Value())
		}
	}).Children(func() { // the picture covers it
		s := "Starting the camera"
		if l.link {
			s = "Logging in"
		}
		ui.Text(c, s).TextColor(t.TextMuted)
	})
	switch {
	case l.busy:
		ui.Text(c, "Checking the code").TextColor(t.TextMuted)
	case l.note != "":
		ui.Text(c, l.note).TextColor(t.Warning)
	default:
		l.errView(c)
	}
	if ui.Button(c.Key("login/type"), "Enter address and code").FillWidth().MinHeight(TouchTarget).Clicked() {
		l.show(true)
	}
}

func (l *Login) errView(c *ui.Context) {
	t := c.Theme()
	if l.err != "" {
		ui.Text(c, l.err).TextColor(t.Danger)
	}
	if l.stale {
		ui.Text(c, "Make a new code with koto web pair and scan that.").TextColor(t.TextMuted)
	} else if l.refused >= refusedHint {
		ui.Text(c, "Still refused? Make a new code: koto web pair, or send koto-web SIGHUP.").TextColor(t.TextMuted)
	}
}

func (l *Login) fieldsView(c *ui.Context) {
	t := c.Theme()
	if l.why != "" {
		ui.Text(c, l.why).TextColor(t.Warning)
	}
	if l.server != nil {
		l.split()
		ui.Text(c, "Enter what koto web pair printed, or paste the whole pairing link as the address. This app cannot scan the QR code yet.").TextColor(t.TextMuted)
		if l.unkept {
			ui.Text(c, "This device has no protected store, or it is locked: the login lasts until the app is closed.").TextColor(t.Warning)
		}
	} else {
		ui.Text(c, "Enter what koto web pair printed.").TextColor(t.TextMuted)
	}
	field := func(key, label, hint string, v *string) ui.Element {
		ui.Text(c, label).FontSize(txtS).TextColor(t.TextMuted)
		return ui.TextInput(c.Key(key), v).Placeholder(hint).Label(label).Disabled(l.busy).FillWidth().MinHeight(TouchTarget).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)
	}
	address := field("address", "Address", "https://koto.example:8444", &l.address)
	code := field("code", "Pairing code", "a3f 9c1", &l.code).FontSize(txtXL).LetterSpacing(2)
	l.field = code.Bounds()
	label := "Log in"
	if l.busy {
		label = "Checking"
	}
	if hit := ui.PrimaryButton(c.Key("login"), label).FillWidth().MinHeight(TouchTarget).Disabled(l.busy).Clicked(); hit || address.Submitted() || code.Submitted() {
		l.Submit()
	}
	l.errView(c)
	if l.back != nil && ui.Button(c.Key("login/keep"), "Back, keep the last login").FillWidth().MinHeight(TouchTarget).Disabled(l.busy).Clicked() {
		l.back()
	}
	if l.again {
		s := "Scan the QR code"
		if l.why != "" {
			s = "Try the camera again"
		}
		if ui.Button(c.Key("login/scan"), s).FillWidth().MinHeight(TouchTarget).Clicked() {
			l.show(false)
		}
	}
}

// askView is the question before a scanned code leads to another koto. The
// host stands in full: its end is what counts.
func (l *Login) askView(c *ui.Context) {
	t := c.Theme()
	p := *l.ask
	ui.Text(c, "This code is for another koto:").TextColor(t.TextMuted)
	ui.Text(c, p.Host()).Bold()
	if w, _ := parseWebURL(p.Origin); foreignHost(w.host) {
		ui.Text(c, "The host has letters that can look like others.").TextColor(t.Warning)
	}
	ui.Text(c, "Open it only if you know it.").TextColor(t.TextMuted)
	if ui.Button(c.Key("login/no"), "Cancel").FillWidth().MinHeight(TouchTarget).Clicked() {
		l.refuse()
	} else if ui.PrimaryButton(c.Key("login/go"), "Open").FillWidth().MinHeight(TouchTarget).Clicked() {
		l.leave(p)
	}
}

func (l *Login) leavingView(c *ui.Context) {
	ui.Text(c, "Opening "+l.leaving).TextColor(c.Theme().TextMuted)
	if ui.Button(c.Key("login/back"), "Back").FillWidth().MinHeight(TouchTarget).Clicked() {
		l.leaving = ""
	}
}
