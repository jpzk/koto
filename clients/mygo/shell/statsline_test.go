package shell

import (
	"reflect"
	"slices"
	"testing"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// The phone's line at 320 px, the narrowest phone: context, cpu, memory and
// disk whole and on one line, also when they are old; what is not known is
// left out, and nothing at all of a VM that says nothing.
func TestStatsLineNarrow(t *testing.T) {
	full := backend.Stats{CPU: 1, Mem: 1, Space: 1, Ctx: 1, RL5h: -1, RL7d: -1}
	gone := calm
	gone.CPU, gone.Mem = -1, -1
	for _, c := range []struct {
		name string
		ctx  float64
		s    backend.Stats
		old  bool
		want []string
	}{
		{"live", 40, calm, false, []string{"40% context", "cpu 12%", "memory 38%", "disk 72%"}},
		{"old", 40, calm, true, []string{"40% context", "cpu 12%", "memory 38%", "disk 72%", "old"}},
		// The cpu may stay or go here: that is up to the font.
		{"all full and old", 100, full, true, []string{"100% context", "memory 100%", "disk 100%", "old"}},
		{"two unknown", 40, gone, false, []string{"40% context", "disk 72%"}},
		{"VM unknown", 40, backend.Stats{CPU: -1, Mem: -1, Space: -1, RL5h: -1, RL7d: -1}, false, []string{"40% context"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := usageHarness(t, 390, c.ctx, c.s)
			h.tt.SetSize(320, 568)
			if c.old {
				h.app.SetLink(linkLost)
			}
			h.tt.Frame()
			h.tt.Frame()
			got, rects := h.usageTexts()
			got = longNames(got)
			if c.ctx == 100 && len(got) > 1 && got[1] == "cpu 100%" {
				got, rects = slices.Delete(got, 1, 2), slices.Delete(rects, 1, 2)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("line %q, want %q", got, c.want)
			}
			for i, r := range rects {
				if r.Y != rects[0].Y || r.X < 0 || r.X+r.W > 320 || i > 0 && r.X < rects[i-1].X+rects[i-1].W {
					t.Errorf("%q at %+v is cut, on another line or over its neighbour", got[i], r)
				}
			}
			for _, s := range h.app.usageLine {
				// Without a system font a character is half its size wide.
				if need := min(s.Need, float32(6*len(s.Text))); s.Box[2] < need-0.5 {
					t.Errorf("%q is %v wide of the %v it needs", s.Text, s.Box[2], need)
				}
			}
		})
	}
}

// chatStatsSpy notes when the open chat's numbers are wanted.
type chatStatsSpy struct {
	*mock.Mock
	said []bool
}

func (s *chatStatsSpy) ShowStats(on bool) { s.said = append(s.said, on) }

// The numbers of the open session are asked for only while its chat is on
// the screen, said once each time that changes.
func TestChatStatsOnlyWhileShown(t *testing.T) {
	h := newHarness(t, 0)
	spy := &chatStatsSpy{Mock: h.app.be.(*mock.Mock)}
	h.app.be = spy
	h.phone()
	h.app.OpenChat()
	step := func(what string, do func(), want ...bool) {
		t.Helper()
		spy.said = nil
		do()
		h.tt.Frame()
		h.tt.Frame()
		if !slices.Equal(spy.said, want) {
			t.Errorf("%s: said %v, want %v", what, spy.said, want)
		}
	}
	h.tt.Frame()
	step("back to the list", h.app.Back, false)
	step("the Stats tab", func() { h.click("Stats") })
	step("the chat", h.app.OpenChat, true)
	step("its sheet has them too", h.app.OpenSheet)
	step("sheet closed", h.app.Back)
	step("window hidden", func() { h.tt.SetWindowHidden(true) }, false)
	step("window back", func() { h.tt.SetWindowHidden(false) }, true)
	step("the inbox", func() { h.app.inboxOpen = true }, false)
	step("the inbox closed", func() { h.app.inboxOpen = false }, true)
}
