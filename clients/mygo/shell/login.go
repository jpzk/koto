package shell

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"
)

// Login is the screen asking for koto-web's one-time code. Submit runs off
// the UI thread; on success Done is called on the UI thread.
type Login struct {
	submit func(ctx context.Context, code string) error
	post   func(func())
	done   func()

	code string
	err  string
	busy bool
}

// NewLogin returns the login screen. submit posts the code (POST /auth);
// post runs fn on the UI thread and redraws; done follows a good code.
func NewLogin(submit func(ctx context.Context, code string) error, post func(func()), done func()) *Login {
	return &Login{submit: submit, post: post, done: done}
}

// Busy reports whether a code is being checked.
func (l *Login) Busy() bool { return l.busy }

// Err is the last error shown, if any.
func (l *Login) Err() string { return l.err }

// Submit checks the typed code. UI thread.
func (l *Login) Submit() {
	if l.busy {
		return
	}
	code := strings.TrimSpace(l.code)
	if code == "" {
		l.err = "enter the code koto-web printed at start"
		return
	}
	l.busy, l.err = true, ""
	go func() {
		err := l.submit(context.Background(), code)
		l.post(func() {
			l.busy = false
			if err != nil {
				l.err = err.Error()
				return
			}
			l.code = ""
			l.done()
		})
	}()
}

// View draws the screen.
func (l *Login) View(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).AlignItems(ui.Center).Justify(ui.Center).Padding(16).Children(func() {
		ui.Column(c).Width(340).Gap(12).Padding(20).Background(t.Surface).Children(func() {
			ui.Text(c, "koto").Bold().FontSize(txtXL)
			ui.Text(c, "Scan the QR code koto-web printed when it started, or enter its one-time code (new code: SIGHUP).").TextColor(t.TextMuted)
			in := ui.TextInput(c.Key("code"), &l.code).Placeholder("one-time code").Label("Code").Disabled(l.busy)
			if in.Submitted() {
				l.Submit()
			}
			label := "Log in"
			if l.busy {
				label = "Checking"
			}
			if ui.PrimaryButton(c.Key("login"), label).Disabled(l.busy).Clicked() {
				l.Submit()
			}
			if l.err != "" {
				ui.Text(c, l.err).TextColor(t.Danger)
			}
		})
	})
}

// SetCode replaces the typed code (e2e driver). UI thread.
func (l *Login) SetCode(s string) { l.code = s }
