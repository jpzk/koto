package shell

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"
)

// Connect is the screen until koto has said whether this browser is logged in.
// No answer is not a no: it says so and asks again, by itself, until there is
// one. The login screen comes only after a real no.
type Connect struct {
	ask    func(ctx context.Context) (in bool, err error)
	post   func(func())
	wake   <-chan struct{}
	answer func(in bool, pair string)

	first, last time.Duration // the waits between two tries: doubled, up to last

	other func() // an app's: to the login screen

	pair string // the code of a pairing link, kept for a no
	err  string // why the last try had no answer
}

// NewConnect returns the screen. ask is one try, off the UI thread; it must
// give up by itself after a while. wake cuts a wait, or a try that hangs since
// before: the browser is online again, or the page visible. It may be nil. pair
// is the code the page was opened with. answer runs once, on the UI thread.
func NewConnect(ask func(ctx context.Context) (bool, error), post func(func()), wake <-chan struct{}, pair string, answer func(in bool, pair string)) *Connect {
	return &Connect{ask: ask, post: post, wake: wake, pair: pair, answer: answer, first: time.Second, last: 10 * time.Second}
}

// Pair takes the code of a pairing link opened meanwhile. UI thread only.
func (n *Connect) Pair(code string) { n.pair = code }

// SetOther adds a way to another address while koto does not answer. A page has
// the address bar for that, an app has nothing else.
func (n *Connect) SetOther(fn func()) { n.other = fn }

// Run asks until there is an answer, or ctx ends. Not on the UI thread.
func (n *Connect) Run(ctx context.Context) {
	wait := n.first
	for ctx.Err() == nil {
		in, err, woken := n.try(ctx)
		if woken {
			wait = n.first
			continue
		}
		if err == nil {
			n.post(func() { n.answer(in, n.pair) })
			return
		}
		n.post(func() { n.err = err.Error() })
		t := time.NewTimer(wait)
		select {
		case <-t.C:
			wait = min(2*wait, n.last)
		case <-n.wake:
			wait = n.first
		case <-ctx.Done():
		}
		t.Stop()
	}
}

// try asks once. woken: it was given up for a new one.
func (n *Connect) try(ctx context.Context) (in bool, err error, woken bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		in  bool
		err error
	}
	got := make(chan result, 1)
	go func() {
		in, err := n.ask(ctx)
		got <- result{in, err}
	}()
	select {
	case r := <-got:
		return r.in, r.err, false
	case <-n.wake:
		return false, nil, true
	}
}

// View draws the screen.
func (n *Connect) View(c *ui.Context) {
	c.SetTheme(theme)
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).AlignItems(ui.Center).Justify(ui.Center).Padding(16).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(340).Gap(12).Padding(20).Background(t.Surface).Children(func() {
			ui.Text(c, "koto").Bold().FontSize(txtXL)
			if n.err == "" {
				ui.Text(c, "Connecting to koto").TextColor(t.TextMuted)
				return
			}
			ui.Text(c, "Can't reach koto, retrying").TextColor(t.Warning)
			ui.Text(c, n.err).FontSize(txtS).TextColor(t.TextMuted)
			if n.pair != "" {
				ui.Text(c, "Your pairing link is used as soon as koto answers.").FontSize(txtS).TextColor(t.TextMuted)
			}
			if n.other != nil && ui.Button(c.Key("connect/other"), "Use another address").FillWidth().MinHeight(TouchTarget).Clicked() {
				n.other()
			}
		})
	})
}
