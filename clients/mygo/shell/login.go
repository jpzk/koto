package shell

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// refusedHint is after how many refused codes in a row the screen says to make
// a new one. The bridge never tells a wrong code from a dead one.
const refusedHint = 3

// Login is the screen asking for koto-web's one-time code. Submit runs off
// the UI thread; on success Done is called on the UI thread.
type Login struct {
	submit func(ctx context.Context, code string) error
	post   func(func())
	done   func()

	code    string
	err     string
	busy    bool
	refused int     // codes the bridge refused in a row
	field   ui.Rect // where the last frame drew the code field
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

// Field is where the last frame drew the code field (e2e driver).
func (l *Login) Field() ui.Rect { return l.field }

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
	if len(s) != 6 || strings.Trim(s, "0123456789abcdef") != "" {
		return "", false
	}
	return s, true
}

// Submit checks the typed code. UI thread.
func (l *Login) Submit() {
	if l.busy {
		return
	}
	code, ok := loginCode(l.code)
	if !ok {
		l.err = "The code is 6 characters, 0-9 and a-f, like a3f 9c1."
		return
	}
	l.busy, l.err = true, ""
	go func() {
		err := l.submit(context.Background(), code)
		l.post(func() {
			l.busy = false
			if err != nil {
				l.err = err.Error()
				if errors.Is(err, backend.ErrBadCode) {
					l.refused++
				}
				return
			}
			l.code, l.refused = "", 0
			l.done()
		})
	}()
}

// View draws the screen.
func (l *Login) View(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).AlignItems(ui.Center).Justify(ui.Center).Padding(16).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(340).Gap(12).Padding(20).Background(t.Surface).Children(func() {
			ui.Text(c, "koto").Bold().FontSize(txtXL)
			ui.Text(c, "Scan the QR code koto-web printed, or enter the 6 character code under it.").TextColor(t.TextMuted)
			in := ui.TextInput(c.Key("code"), &l.code).Placeholder("a3f 9c1").Label("Code").Disabled(l.busy).
				FillWidth().FontSize(txtXL).LetterSpacing(2).
				Autocorrect(false).Capitalize(ui.CapitalizeNone)
			l.field = in.Bounds()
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
			if l.refused >= refusedHint {
				ui.Text(c, "Still refused? Make a new code: koto web pair, or send koto-web SIGHUP.").TextColor(t.TextMuted)
			}
		})
	})
}

// SetCode replaces the typed code (a scanned pairing link). UI thread.
func (l *Login) SetCode(s string) { l.code = s }
