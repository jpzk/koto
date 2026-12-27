package shell

import (
	"testing"

	"koto/clients/mygo/backend/mock"
)

// openLongInbox is a harness over mock.LongInbox at w x h with the inbox
// dialog open and laid out.
func openLongInbox(t *testing.T, w, h int) *harness {
	t.Helper()
	hs := newHarnessWith(t, mock.Options{LongInbox: true})
	hs.drainUntil("long inbox", func() bool { return len(hs.app.inbox) == 24 })
	hs.tt.SetSize(w, h)
	hs.tt.Frame()
	hs.app.ToggleInbox()
	for i := 0; i < 4; i++ { // Bounds are last frame's
		hs.tt.Frame()
	}
	return hs
}

// inside reports whether r lies within the w x h window.
func inside(r [4]float32, w, h float32) bool {
	return r[2] > 0 && r[3] > 0 && r[0] >= 0 && r[1] >= 0 && r[0]+r[2] <= w && r[1]+r[3] <= h
}

// With long notices (unbroken paths, hashes and URLs, multi-paragraph
// bodies, 24 items) the inbox dialog stays inside a 390x844 phone screen:
// clamped to the width, its list scrolling inside it, the header and the
// close button on screen, and no text running past the right edge.
func TestInboxLongNoticesFitPhone(t *testing.T) {
	const w, h = 390, 844
	hs := openLongInbox(t, w, h)
	box := hs.app.Snapshot().Inbox
	if !inside(box, w, h) {
		t.Errorf("inbox dialog at %v, want inside %dx%d", box, w, h)
	}
	for _, s := range []string{"Inbox", "Close"} {
		r, ok := hs.tt.Find(s)
		if !ok {
			t.Fatalf("no %q in the open inbox; texts %q", s, hs.tt.Texts())
		}
		if !inside([4]float32{r.X, r.Y, r.W, r.H}, w, h) {
			t.Errorf("%q at %+v, want on screen", s, r)
		}
	}
	for _, s := range hs.tt.Texts() {
		if r, ok := hs.tt.Find(s); ok && r.X+r.W > w+0.5 {
			n := s
			if len(n) > 60 {
				n = n[:60] + "..."
			}
			t.Errorf("text %q ends at x=%.0f, past the %d wide screen", n, r.X+r.W, w)
		}
	}
}

// On a desktop window the dialog keeps its 560 wide look and fits too.
func TestInboxLongNoticesDesktop(t *testing.T) {
	const w, h = 1440, 900
	hs := openLongInbox(t, w, h)
	box := hs.app.Snapshot().Inbox
	if !inside(box, w, h) {
		t.Errorf("inbox dialog at %v, want inside %dx%d", box, w, h)
	}
	if box[2] != 560 {
		t.Errorf("desktop inbox %v wide, want 560 (unchanged)", box[2])
	}
}
