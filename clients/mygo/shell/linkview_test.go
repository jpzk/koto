package shell

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

// opened records what the app opens in a new tab, and whether it did so
// inside the pointer event.
type opened struct {
	url     string
	gesture bool
}

// linkHarness is a harness at w x h whose chat shows text as one reply.
func linkHarness(t *testing.T, w, h int, text string) (*harness, *[]opened) {
	t.Helper()
	hs := newHarness(t, 0)
	hs.settleGoals()
	log := &[]opened{}
	hs.app.SetOpener(func(u string, gesture bool) { *log = append(*log, opened{u, gesture}) })
	hs.tt.SetSize(w, h)
	if hs.frames(1); hs.app.mobile {
		hs.app.OpenChat()
	}
	hs.say(backend.RoleAssistant, text)
	return hs, log
}

var saySeq int

// say appends a message to the chat shown.
func (h *harness) say(role, text string) {
	saySeq++
	h.app.apply(h.app.current(), backend.Event{T: backend.EvMsg, ID: fmt.Sprintf("say%d", saySeq), Role: role, Text: text})
	h.frames(4)
}

// link is where the link with this text is drawn.
func (h *harness) link(text string) (x, y float32) {
	h.t.Helper()
	for _, l := range h.app.Snapshot().Links {
		if l.Text == text && l.Box[2] > 0 {
			return l.Box[0] + min(l.Box[2]/2, 20), l.Box[1] + min(l.Box[3]/2, 8)
		}
	}
	h.t.Fatalf("no link %q in %+v", text, h.app.Snapshot().Links)
	return 0, 0
}

// Every place that shows text from people or agents has its links, as
// written, bare, and as workspace paths. Code and tool output have whole
// web addresses only.
func TestLinksEverywhere(t *testing.T) {
	const three = "[docs](https://md.example/a) https://bare.example/b notes/x.md"
	all := []string{"https://md.example/a", "https://bare.example/b", "notes/x.md"}
	const code = "curl https://bare.example/b > notes/x.md"
	web := all[1:2]
	inbox := func(it backend.InboxItem) func(h *harness) {
		return func(h *harness) {
			it.ID, it.Group, it.TS = "i1", "main", 1
			h.push([]backend.InboxItem{it})
			layout := "desktop-inbox"
			if h.app.mobile {
				h.app.Back()
				h.frames(2)
				layout = "mobile-inbox"
			}
			h.openInbox(layout)
		}
	}
	say := func(role, text string) func(h *harness) { return func(h *harness) { h.say(role, text) } }
	for _, c := range []struct {
		name string
		show func(h *harness)
		want []string
	}{
		{"agent message", say(backend.RoleAssistant, "see "+three), all},
		{"user message", say(backend.RoleUser, "see "+three), all},
		{"notice", say("system", "see "+three), all},
		{"heading", say(backend.RoleAssistant, "## About "+three), all},
		{"bullet list", say(backend.RoleAssistant, "- [docs](https://md.example/a)\n- https://bare.example/b\n- notes/x.md"), all},
		{"numbered list", say(backend.RoleAssistant, "1. "+three), all},
		{"bold", say(backend.RoleAssistant, "**"+three+"**"), all},
		{"table", say(backend.RoleAssistant, "|a|b|c|\n|-|-|-|\n|"+strings.ReplaceAll(three, " ", "|")+"|"), all},
		{"code block", say(backend.RoleAssistant, "```\n"+code+"\n```"), web},
		{"tool output", func(h *harness) {
			h.app.apply(h.app.current(), backend.Event{T: backend.EvTool, ID: "tl", Name: "bash", Summary: "fetch", Out: code})
			h.frames(3)
			h.click("1 tool call")
			h.frames(3)
		}, web},
		{"question title", inbox(backend.InboxItem{Kind: "ask", Title: three}), all},
		{"question text", inbox(backend.InboxItem{Kind: "ask", Title: "ok?", Body: three}), all},
		{"note", inbox(backend.InboxItem{Kind: "note", Title: "done", Body: three}), all},
		{"plan", inbox(backend.InboxItem{Kind: "plan", Title: "plan", Body: three}), all},
		{"approval", inbox(backend.InboxItem{Kind: "approval", Title: "Bash", Body: code}), web},
	} {
		for _, size := range [][2]int{{1440, 900}, {390, 844}} {
			t.Run(fmt.Sprintf("%s/%d", c.name, size[0]), func(t *testing.T) {
				h, _ := linkHarness(t, size[0], size[1], "nothing here")
				seen := func() (out []string) {
					for _, l := range h.app.Snapshot().Links {
						out = append(out, l.Target)
						if l.Box[2] > 0 && (l.Box[0] < 0 || l.Box[0]+l.Box[2] > float32(size[0])+0.5) {
							t.Errorf("%q runs off the screen: %v", l.Text, l.Box)
						}
					}
					return out
				}
				before := seen()
				c.show(h)
				got := seen()
				for _, w := range c.want {
					if slices.Contains(before, w) || !slices.Contains(got, w) {
						t.Errorf("no link to %s: %q", w, got)
					}
				}
				if len(c.want) == 1 && slices.Contains(got, "notes/x.md") {
					t.Errorf("a path in code is a link by guess: %q", got)
				}
			})
		}
	}
}

// A click and a tap open the link within the event, once; a drag, a scroll,
// a canceled press, the other buttons and a second click do not.
func TestLinkTapOpens(t *testing.T) {
	const url = "https://md.example/a"
	for _, size := range [][2]int{{1440, 900}, {390, 844}} {
		t.Run(fmt.Sprint(size[0]), func(t *testing.T) {
			h, log := linkHarness(t, size[0], size[1], strings.Repeat("filler\n\n", 60)+"see [the docs](https://md.example/a) and text to end on")
			want := func(what string, w ...opened) {
				t.Helper()
				h.tt.Advance(3 * time.Second) // no late opening either
				if !slices.Equal(*log, w) {
					t.Errorf("%s: opened %v, want %v", what, *log, w)
				}
				*log = nil
				h.app.chatScroll.toEnd()
				h.app.deskChat.toEnd()
				h.frames(3)
			}
			x, y := h.link("the docs")
			h.tt.ClickAt(x, y)
			want("click", opened{url, true})
			x, y = h.link("the docs")
			h.tt.FingerDown(x, y)
			h.tt.Advance(60 * time.Millisecond)
			h.tt.FingerUp(x+2, y+1)
			want("tap", opened{url, true})

			for name, d := range map[string][2]float32{"drag along the text": {60, 0}, "drag down": {0, 90}} {
				x, y = h.link("the docs")
				h.tt.Press(x, y)
				for i := range 5 {
					h.tt.Advance(16 * time.Millisecond)
					h.tt.Move(x+d[0]*float32(i+1)/5, y+d[1]*float32(i+1)/5)
				}
				h.tt.Release(x+d[0], y+d[1])
				want(name)
			}
			// Out and back: it ends on the link, and is a drag.
			x, y = h.link("the docs")
			h.tt.FingerDown(x, y)
			for _, dy := range []float32{20, 60, 20, 0} {
				h.tt.Advance(16 * time.Millisecond)
				h.tt.FingerMove(x, y+dy)
			}
			h.tt.FingerUp(x, y)
			want("scroll out and back")
			x, y = h.link("the docs")
			h.tt.Press(x, y)
			h.tt.CancelPress()
			want("canceled press")
			x, y = h.link("the docs")
			h.tt.PressButton(1, x, y)
			h.tt.ReleaseButton(1, x, y)
			h.tt.CloseMenu()
			want("right button")
		})
	}
}

// A link that hides where it goes opens only after the dialog, which shows
// the real address; Cancel opens nothing.
func TestLinkAsksFirst(t *testing.T) {
	for _, c := range []struct{ md, text, url, shown, why string }{
		{"[bank.com](https://evil.example/login)", "bank.com", "https://evil.example/login", "https://evil.example/login", "The text shows bank.com, the link goes to evil.example."},
		{"[docs](https://bank.com@evil.example/)", "docs", "https://bank.com@evil.example/", "https://bank.com@evil.example/", "It has a name or password before the host."},
		{"[docs](https://xn--bnk-7cd.com/)", "docs", "https://xn--bnk-7cd.com/", "https://xn--bnk-7cd.com/", "The host has letters that can look like others."},
		{"[docs](https://x.example/\u202egnp)", "docs", "https://x.example/\u202egnp", "https://x.example/%E2%80%AEgnp", "It has hidden characters."},
		{"[docs](http://x.example/)", "docs", "http://x.example/", "http://x.example/", "Open an unencrypted http link?"},
	} {
		for _, size := range [][2]int{{1440, 900}, {390, 844}} {
			h, log := linkHarness(t, size[0], size[1], "see "+c.md+" ok")
			for _, button := range []string{"Cancel", "Open"} {
				h.tt.ClickAt(h.link(c.text))
				h.frames(3)
				if len(*log) != 0 {
					t.Fatalf("%s opened %v without asking", c.md, *log)
				}
				h.want(c.why)
				h.want(c.shown)
				h.click(button)
				h.tt.Advance(3 * time.Second)
				h.wantNot(c.why)
			}
			if !slices.Equal(*log, []opened{{c.url, true}}) {
				t.Errorf("%s at %d opened %v", c.md, size[0], *log)
			}
		}
	}
}

// On the phone a finger that lands just above or under a link takes it, in
// the middle of the chat and at its end.
func TestLinkTouchReach(t *testing.T) {
	for _, after := range []string{"", "a message after it"} {
		for _, dy := range []float32{-6, 6} {
			t.Run(fmt.Sprintf("%q/%v", after, dy), func(t *testing.T) {
				h, log := linkHarness(t, 390, 844, "[the docs](https://md.example/a)")
				if after != "" {
					h.say(backend.RoleAssistant, after)
				}
				h.tt.Advance(3 * time.Second)
				i := slices.IndexFunc(h.app.Snapshot().Links, func(l SnapLink) bool { return l.Text == "the docs" })
				if i < 0 {
					t.Fatal("no link")
				}
				box := h.app.Snapshot().Links[i].Box
				x, y := box[0]+20, box[1]+dy
				if dy > 0 {
					y += box[3]
				}
				h.tt.FingerDown(x, y)
				h.tt.Advance(60 * time.Millisecond)
				h.tt.FingerUp(x, y)
				h.frames(3)
				if !slices.Equal(*log, []opened{{"https://md.example/a", true}}) {
					t.Errorf("opened %v: link %v, finger %v %v, taken at %v, composer %v, chat %v", *log, box, x, y, h.app.tap.down, h.app.composerBox, h.app.chatScroll.rect)
				}
				if y := h.app.chatScroll.st.MaxY; y > 0 {
					t.Errorf("a chat shorter than the screen scrolls by %v", y)
				}
			})
		}
	}
}

// Text of another scheme draws no link at all.
func TestHostileSchemesDrawNoLink(t *testing.T) {
	h, _ := linkHarness(t, 1440, 900, "nothing here")
	before := len(h.app.Snapshot().Links)
	h.say(backend.RoleAssistant, "[a](javascript:alert(1)) [b](data:text/html,x) [c](file:///etc/passwd) [d](blob:https://x.example/1) [e](intent://x) <javascript:x>")
	if got := h.app.Snapshot().Links; len(got) != before {
		t.Errorf("links drawn: %+v", got[before:])
	}
}

// Long addresses wrap inside the window at each width.
func TestLongLinksFit(t *testing.T) {
	long := "https://long.example/" + strings.Repeat("abcdefghij", 40)
	for _, size := range [][2]int{{320, 700}, {390, 844}, {1440, 900}} {
		h, _ := linkHarness(t, size[0], size[1], long+"\n\n- [a "+strings.Repeat("longword", 40)+"]("+long+")\n\n```\n"+long+"\n```")
		h.say(backend.RoleUser, long)
		n := 0
		for _, l := range h.app.Snapshot().Links {
			if !strings.HasPrefix(l.Target, long) {
				continue
			}
			n++
			if l.Box[2] <= 0 || l.Box[0] < 0 || l.Box[0]+l.Box[2] > float32(size[0])+0.5 {
				t.Errorf("at %d: %.30q… at %v", size[0], l.Text, l.Box)
			}
		}
		if n != 4 {
			t.Errorf("at %d: %d long links, want 4", size[0], n)
		}
	}
}

// Right click copies the address, not the text.
func TestLinkCopyAddress(t *testing.T) {
	h, log := linkHarness(t, 1440, 900, "see [the docs](https://md.example/a) ok")
	x, y := h.link("the docs")
	h.tt.RightClickAt(x, y)
	if err := h.tt.ChooseMenuItem("Copy link address"); err != nil {
		t.Fatalf("%v; menu %q", err, h.tt.Menu())
	}
	h.frames(2)
	if got := h.tt.Clipboard(); got != "https://md.example/a" || len(*log) != 0 {
		t.Errorf("clipboard %q, opened %v", got, *log)
	}
}
