package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/voice"
)

const (
	barW, barGap = 3, 2
	barsH        = 28
	noteBars     = 40 // the bars of a message that is spoken
	lastSeconds  = 10 // the time left shows from here on
)

// voiceBars draws levels, 0 to 1, as bars around the middle: live, the latest
// that fit, else all of them in the room there is.
func voiceBars(e ui.Element, levels []float32, live bool, col ui.Color) ui.Element {
	return e.Height(barsH).Draw(func(p *ui.Painter, r ui.Rect) {
		n := int((r.W + barGap) / (barW + barGap))
		if !live {
			n = min(n, max(len(levels), 1))
		}
		for i := range n {
			var v float32
			if live {
				if k := len(levels) - n + i; k >= 0 {
					v = levels[k]
				}
			} else {
				for k := i * len(levels) / n; k < (i+1)*len(levels)/n; k++ {
					v = max(v, levels[k])
				}
			}
			h := barW + v*(r.H-barW)
			p.Fill(ui.Rect{X: r.X + float32(i*(barW+barGap)), Y: r.Y + (r.H-h)/2, W: barW, H: h}, col, barW/2.0)
		}
	})
}

// spokenBars are the bars of a message that was spoken.
func spokenBars(c *ui.Context, bars []float32) {
	n := min(noteBars, max(len(bars), 1))
	voiceBars(ui.Column(c.Key("voice/bars")).Width(float32(n*(barW+barGap)-barGap)), bars, false, c.Theme().Accent)
}

// voiceBox is what shows above the message box, on the side of the send button:
// the message being spoken, or a hint. What is typed stays under it, and
// nothing under it moves.
func (a *App) voiceBox(c *ui.Context) {
	v := &a.voice
	if v.rec == nil && v.hint == "" {
		return
	}
	t := c.Theme()
	ui.Row(c.Key("voice")).Justify(ui.End).PaddingY(sp2).Children(func() {
		b := ui.Column(c).MaxWidthPercent(100).PaddingX(sp4).PaddingY(sp3).Gap(sp2).Radius(radL).Background(t.Surface)
		a.mark("voice/box", b)
		if v.rec != nil {
			b.Children(func() { a.recordingView(c, v.rec) })
			return
		}
		b.Children(func() {
			e := ui.Text(c, v.hint).FontSize(txtM)
			if v.hintBad {
				e.TextColor(t.Danger)
			}
		})
	})
}

func (a *App) recordingView(c *ui.Context, r *recording) {
	t := c.Theme()
	button := func(name, text, label string) bool {
		return a.keepKeyboard(c, "voice-"+name, ui.Button(c.Key("voice/"+name), text).Label(label).MinHeight(a.touchMin()).MinWidth(a.touchMin())).Clicked()
	}
	if r.asking {
		ui.Text(c, "Allow the microphone, then hold to talk").FontSize(txtM)
		ui.Row(c).Justify(ui.End).Children(func() {
			if button("cancel", "Cancel", "Cancel recording") {
				a.dropVoice()
			}
		})
		return
	}
	var spoken time.Duration
	if r.sound != nil {
		spoken = r.sound.Len()
	}
	ui.Row(c).Gap(sp3).AlignItems(ui.Center).Children(func() {
		on := t.Danger
		if r.full {
			on = t.TextMuted
		}
		dot(c, on)
		ui.Text(c, clockOf(spoken)+" / "+clockOf(voice.Max)).FontSize(txtM).NoWrap().MinWidth(80)
		voiceBars(ui.Column(c.Key("voice/live")).Width(178).Shrink(1), r.bars, true, t.Accent)
	})
	left := int((voice.Max - spoken + time.Second - 1) / time.Second)
	switch {
	case r.full:
		ui.Text(c, "That is the limit. It is not sent yet.").FontSize(txtS).TextColor(t.Warning)
	case left <= lastSeconds:
		ui.Text(c, fmt.Sprintf("%d s left, then it stops", left)).FontSize(txtS).TextColor(t.Warning)
	case r.sound == nil:
		ui.Text(c, "Opening the microphone").FontSize(txtS).TextColor(t.TextMuted)
	case !r.locked:
		ui.Text(c, "Slide left to cancel, up to lock").FontSize(txtS).TextColor(t.TextMuted)
	}
	if !r.locked {
		return
	}
	ui.Row(c).Gap(sp2).Justify(ui.End).Children(func() {
		if button("cancel", "Cancel", "Cancel recording") {
			a.dropVoice()
		}
		if button("send", "Send", "Send recording") {
			a.finishVoice(c)
		}
	})
}

// clockOf is "0:07".
func clockOf(d time.Duration) string {
	s := int(d / time.Second)
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// noteBubble is a spoken message until its message comes.
func (a *App) noteBubble(c *ui.Context, n *voiceNote) {
	t := c.Theme()
	button := func(name, text string) bool {
		return a.keepKeyboard(c, "note-"+name, ui.Button(c.Key("note/"+name), text).Label(text+" voice message").MinHeight(a.touchMin()).MinWidth(a.touchMin())).Clicked()
	}
	ui.Row(c.Key(fmt.Sprint("note/", n.id))).Justify(ui.End).Children(func() {
		ui.Column(c).MaxWidthPercent(80).PaddingX(sp4).PaddingY(sp3).Gap(sp2).Radius(radL).Background(t.Surface).Children(func() {
			spokenBars(c, n.bars)
			if n.text != "" { // the engine's: it is drawn as text
				ui.Text(c, n.text).FontSize(a.metrics().body).LineHeight(bodyLine)
			}
			switch n.state {
			case noteWaiting, noteTurning:
				ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
					spinner(c, "note/spin", 14, t.TextMuted, true)
					ui.Text(c, "Turning into text").FontSize(txtS).TextColor(t.TextMuted).Grow(1)
					if button("cancel", "Cancel") {
						a.removeNote(n)
					}
				})
			case noteFailed:
				ui.Text(c, n.why).FontSize(txtS).TextColor(t.Danger)
				ui.Row(c).Gap(sp2).Justify(ui.End).Children(func() {
					if !n.retry {
						if button("dismiss", "Dismiss") {
							a.removeNote(n)
						}
						return
					}
					if button("cancel", "Cancel") {
						a.removeNote(n)
					}
					if button("retry", "Retry") {
						a.retryNote(n)
					}
				})
			}
		})
	})
}
