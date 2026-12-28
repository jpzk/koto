package shell

import "github.com/egoist/mygo/ui"

// keyboardMin is the least height, in DIPs, the window loses to a phone's
// on-screen keyboard. A suggestion bar coming or going moves it by less.
const keyboardMin = 120

// touchKeyboard tells whether the user closed the on-screen keyboard while
// a text element kept the app's focus: Android's back gesture leaves the
// page its focus, the iPhone's Done key takes it until the next press. No
// event tells the two from a pause in typing; the window, which ends above
// the keyboard, grows back instead.
type touchKeyboard struct {
	w, low float32 // window width, its least height since a turn of the phone
	shut   bool
}

// frame notes the window's size; text is whether a text element has the
// focus. The least height outlives a loss of the focus, or the press that
// gives the page its focus back would find the keyboard's height forgotten.
func (k *touchKeyboard) frame(w, h float32, text bool) {
	if w != k.w {
		*k = touchKeyboard{w: w, low: h}
	}
	k.low = min(k.low, h)
	k.shut = text && h >= k.low+keyboardMin
}

// keepKeyboard has a press on button b of the message box leave the focus
// where it is while text is being typed. The browser shows the touch
// keyboard only while a text element has the focus, so a press that took it
// would close the keyboard. With the keyboard closed b takes the focus as
// any button does, and the keyboard stays closed. Tab, Enter and Space do
// not go through a press.
func (a *App) keepKeyboard(c *ui.Context, name string, b ui.Element) ui.Element {
	a.mark("composer/"+name, b)
	if c.FocusTakesText() && !a.keyboard.shut {
		b.KeepFocus()
	}
	return b
}
