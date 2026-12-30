package shell

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// smooth_test.go: what a frame of a long chat may cost (docs/DESIGN.md, "Long
// conversations"), in bytes and in work done, not in time.

// allocated is how many bytes fn allocates, the least of three runs.
func allocated(fn func()) uint64 {
	least := ^uint64(0)
	for range 3 {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		fn()
		runtime.ReadMemStats(&b)
		least = min(least, b.TotalAlloc-a.TotalAlloc)
	}
	return least
}

// TestDetectLinksDoesNotCopy: a text without links costs little, however
// long it is. Joined word by word it cost the square of its length.
func TestDetectLinksDoesNotCopy(t *testing.T) {
	s := strings.Repeat("some words that are no link, and/or more | ", 1000)
	for name, fn := range map[string]func(string) []LinkSpan{"DetectLinks": DetectLinks, "DetectURLs": DetectURLs} {
		var got []LinkSpan
		if n := allocated(func() { got = fn(s) }); n > 8*uint64(len(s)) {
			t.Errorf("%s of %d bytes allocates %d", name, len(s), n)
		}
		if len(got) != 1 || got[0].Text != s {
			t.Errorf("%s gives %d spans, want the one text", name, len(got))
		}
	}
}

// TestDetectLinksSpans: the runs between, before and after links are whole,
// and no two plain ones follow each other.
func TestDetectLinksSpans(t *testing.T) {
	for in, want := range map[string]string{
		"":                  "",
		" \n ":              "0 \n |",
		"https://a.example": "1https://a.example|",
		"see (notes/x.md), then https://a.example/b.": "0see (|2notes/x.md|0), then |1https://a.example/b|0.|",
		"A=https://a.example B=2":                     "0A=|1https://a.example|0 B=2|",
		"![a b](out/x.png) end":                       "0![a b](|2out/x.png|0) end|",
		"notes/a.md|notes/b.md  notes/c.md":           "2notes/a.md|0||2notes/b.md|0  |2notes/c.md|",
	} {
		got, all := "", ""
		for _, sp := range DetectLinks(in) {
			got += fmt.Sprintf("%d%s|", sp.Kind, sp.Text)
			all += sp.Text
		}
		if got != want {
			t.Errorf("DetectLinks(%q) = %q, want %q", in, got, want)
		}
		if all != in {
			t.Errorf("DetectLinks(%q) loses text: %q", in, all)
		}
	}
}

// words are n words with links, bold, code and lines among them; no two
// pieces of it are the same.
func words(n int) string {
	var b strings.Builder
	for i := range n {
		switch {
		case i%97 == 50:
			fmt.Fprintf(&b, "https://a.example/%d ", i)
		case i%61 == 40:
			fmt.Fprintf(&b, "notes/n%d.md, ", i)
		case i%53 == 30:
			fmt.Fprintf(&b, "**bold %d words** ", i)
		case i%71 == 60:
			fmt.Fprintf(&b, "`code %d` [a link of words](https://b.example/%d) ", i, i)
		case i%211 == 200:
			fmt.Fprintf(&b, "end%d\n- ", i)
		default:
			fmt.Fprintf(&b, "%s%d ", "abcdefgh"[:1+i*7%8], i*31%1000)
		}
	}
	return b.String() + "last"
}

func codeLines(n int) string {
	var b strings.Builder
	for i := range n {
		switch i % 37 {
		case 11:
			fmt.Fprintf(&b, "\tcurl https://a.example/%d # get\n", i)
		case 12, 13:
			b.WriteByte('\n')
		default:
			fmt.Fprintf(&b, "\tif x%d := load(%d); x%d != nil { return a, much, longer, line, than, the, phone, is, wide }\n", i, i*31, i)
		}
	}
	return b.String()
}

// stream lets text come as a reply in pieces, each with a frame.
func (h *harness) stream(ch *chat, id, text string, piece int) {
	h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnRunning})
	for len(text) > 0 {
		n := min(piece, len(text))
		h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: id, Text: text[:n]})
		text = text[n:]
		h.tt.Frame()
	}
}

// TestStreamCostsWhatIsNew: a word more in a long answer costs what it does in
// a short one. Laid out as one text, it cost the whole block again.
func TestStreamCostsWhatIsNew(t *testing.T) {
	for name, text := range map[string]func(n int) string{
		"code":      func(n int) string { return "```go\n" + codeLines(n*200) },
		"paragraph": func(n int) string { return words(n * 400) },
		"answer":    func(n int) string { return strings.Repeat(words(60)+"\n\n```\n"+codeLines(9)+"```\n\n", n*5) },
	} {
		t.Run(name, func(t *testing.T) {
			layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
				cost := func(id string, n int) uint64 {
					h.stream(ch, id, text(n), 4000)
					h.frames(3)
					sum := uint64(0)
					for range 8 {
						sum += allocated(func() {
							h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: id, Text: "word "})
							h.tt.Frame()
						})
					}
					return sum / 8
				}
				short, long := cost("short", 1), cost("long", 8)
				t.Logf("a word more: %d KB, in 8 times the text %d KB", short>>10, long>>10)
				// On desktop all pieces are built, to be selected: they cost
				// little each, but not nothing.
				if most := map[bool]uint64{true: short * 3 / 2, false: short * 6}[mobile]; long > most {
					t.Errorf("a word more allocates %d KB, in 8 times the text %d KB", short>>10, long>>10)
				}
			})
		})
	}
}

// TestPiecesShowTheSame: a reply that streamed has the height, the words, the
// links at their places and the copied text of the same reply that came whole.
func TestPiecesShowTheSame(t *testing.T) {
	type look struct {
		h      float32
		links  []SnapLink
		words  []string // sorted: a text's links are listed after it
		copied string
	}
	for name, text := range map[string]string{
		"code":      "```go\n" + codeLines(100) + "```",
		"open code": "```go\n" + codeLines(100),
		"paragraph": words(700),
		"list":      "- " + strings.ReplaceAll(words(500), " c", "\n- c"),
		"marks":     strings.Repeat("some *words* and ** more ", 60) + "end** of it",
		"arabic":    strings.Repeat("كلمة and word ", 150),
	} {
		t.Run(name, func(t *testing.T) {
			layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
				see := func() (l look) {
					h.frames(3)
					it, screen := ch.byID["x"], d.painted
					l.h, l.words = it.row.h, strings.Fields(strings.Join(h.tt.Texts(), " "))
					slices.Sort(l.words)
					for _, s := range h.app.links {
						// The phone builds what is near the screen.
						if !mobile || s.Box[1] > screen.Y && s.Box[1] < screen.Y+screen.H {
							l.links = append(l.links, s)
						}
					}
					if !mobile {
						r := it.row.rect
						h.tt.ClickAt(r.X+45, r.Y+r.H-36)
						h.tt.Key(ui.Cmd, ui.KeyA)
						h.tt.Key(ui.Cmd, ui.KeyC)
						h.frames(1)
						l.copied = h.tt.Clipboard()
					}
					return l
				}
				alone := func() { ch.items, ch.byID, ch.rowsOK = nil, map[string]*item{}, false }
				alone() // the first row has more room above it
				h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "x", Role: backend.RoleAssistant, Text: text})
				want := see()
				alone()
				h.stream(ch, "x", text, 250)
				h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnIdle})
				got := see()
				if !near(got.h, want.h) {
					t.Errorf("height %v, whole %v", got.h, want.h)
				}
				if !mobile && !slices.Equal(got.words, want.words) {
					t.Errorf("shows %q\nwhole %q", got.words, want.words)
				}
				same := func(a, b SnapLink) bool {
					return a.Target == b.Target && a.Text == b.Text && near(a.Box[0], b.Box[0]) && near(a.Box[1], b.Box[1]) && near(a.Box[2], b.Box[2])
				}
				if !slices.EqualFunc(got.links, want.links, same) || strings.Contains(text, "://") && len(got.links) == 0 {
					t.Errorf("links %v\nwhole %v", got.links, want.links)
				}
				if got.copied != want.copied || !mobile && len(got.copied) < len(text)/2 {
					t.Errorf("copies %q\nwhole %q", got.copied, want.copied)
				}
				cut := 0
				for _, l := range ch.byID["x"].kept.laid {
					cut += len(l.done) + len(l.para.done)
				}
				if (cut < 2) != (name == "arabic") {
					t.Errorf("cut into %d pieces", cut)
				}
			})
		})
	}
}

// TestFlingBuildsRowsOnce: a frame of a fling builds the rows once, though
// the library runs the view twice for the new place.
func TestFlingBuildsRowsOnce(t *testing.T) {
	longLayouts(t, 300, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		if !mobile {
			return // the wheel is the library's
		}
		y0 := float32(200)
		h.tt.Press(195, y0)
		for range 6 {
			y0 += 40
			h.tt.Advance(16 * time.Millisecond)
			h.tt.Move(195, y0)
			h.tt.Frame()
		}
		h.tt.Release(195, y0)
		h.tt.Frame()
		if !d.moving() {
			t.Fatal("no fling")
		}
		y := d.st.Y
		for range 10 {
			was := h.app.logFrame
			h.tt.Advance(16 * time.Millisecond)
			if n := h.app.logFrame - was; n > 1 {
				t.Fatalf("a frame builds the rows %d times", n)
			}
			if s, _ := h.mark(); s == "" {
				t.Fatalf("no rows at %v", d.st.Y)
			}
		}
		t.Logf("the fling went %v", y-d.st.Y)
		if d.st.Y > y-200 {
			t.Errorf("the fling went from %v to %v", y, d.st.Y)
		}
	})
}

// TestLongMessageHasNoHoles: going through a reply of many screens on the
// phone, by finger, fling and jump, shows its text all the way, the place
// stays, and only what is near the screen is built.
func TestLongMessageHasNoHoles(t *testing.T) {
	for name, text := range map[string]string{
		"code":   "```go\n" + codeLines(600) + "```",
		"answer": strings.Repeat(words(60)+"\n\n```\n"+codeLines(9)+"```\n\n", 30),
	} {
		t.Run(name, func(t *testing.T) {
			layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
				if !mobile {
					return
				}
				fill(h, ch, "before", 40)
				h.stream(ch, "x", text, 3000)
				h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnIdle})
				h.frames(3)
				fill(h, ch, "next", 1)
				h.frames(3) // without the cursor, and not the last any more
				it := ch.byID["x"]
				high := it.row.h
				fill(h, ch, "after", 40)
				h.frames(3)
				maxY := d.st.MaxY
				if it.row.h < 5*844 {
					t.Fatalf("the reply is %v high", it.row.h)
				}
				check := func(what string) {
					t.Helper()
					if d.holes > 0 {
						t.Fatalf("%s: a hole at %v of %v", what, d.st.Y, d.st.MaxY)
					}
				}
				frame := func() { h.tt.Advance(16 * time.Millisecond) }
				for i := 0; d.st.Y > 0 && i < 100; i++ { // up by fling after fling
					h.tt.Press(195, 200)
					for y := float32(230); y < 700; y += 90 {
						frame()
						h.tt.Move(195, y)
						h.tt.Frame()
						check("a finger")
					}
					h.tt.Release(195, 700)
					for range 25 {
						frame()
						check("a fling")
					}
				}
				h.frames(2)
				if d.st.Y > 0 {
					t.Fatalf("still at %v", d.st.Y)
				}
				most := 0
				for _, share := range []float32{0.5, 0.2, 0.8, 0.45, 1, 0.3} { // a jump may take a frame more
					d.st.Y = share * maxY
					h.frames(4)
					d.holes = 0
					h.frames(2)
					check("a jump")
					most = max(most, len(h.tt.Texts()))
				}
				if now := it.row.h; now-high > 1 || high-now > 1 {
					t.Errorf("the reply was %v high, now %v", high, now)
				}
				t.Logf("%d texts at most", most)
				if most > 150 {
					t.Errorf("builds %d texts", most)
				}
			})
		})
	}
}

// TestParserGoesOn: a text that comes in pieces has the blocks of the whole
// one at every step, and its code cut into pieces is the same code.
func TestParserGoesOn(t *testing.T) {
	parts := []string{" ", "\n", "\n\n", "```", "```go", "~~~", "````", "\n```\n", "word ", "a/b.png", "![x](a/b.png)", "- ", "**", "`", "\t", "https://a.example", "\r\n"}
	r := rand.New(rand.NewPCG(5, 6))
	for range 300 {
		p := blockParser{paragraph: splitImages}
		l, s := &laid{}, ""
		for range r.IntN(60) {
			s += parts[r.IntN(len(parts))]
			got := slices.Clone(p.parse(s, Cursor))
			for i, b := range got {
				if b.Code {
					l.code(b.Text, b.tail)
					all := ""
					for _, q := range l.done {
						all += q.text + "\n"
					}
					if all += l.open.text; all != b.Text+b.tail {
						t.Fatalf("the pieces of %q are %q", b.Text+b.tail, all)
					}
					got[i].Text, got[i].tail = b.Text+b.tail, ""
				}
			}
			if want := ParseChat(s + Cursor); len(want)+len(got) > 0 && !reflect.DeepEqual(got, want) {
				t.Fatalf("%q:\n got %+v\nwant %+v", s, got, want)
			}
		}
	}
}

// TestPiecesFitAnyWidth: a paragraph in pieces wraps as the whole one does, at
// every width. A line that is full up to its last space must not end a piece.
func TestPiecesFitAnyWidth(t *testing.T) {
	a := &App{}
	runs := ParseInline(words(400))
	cuts := 0
	for w := float32(300); w < 720; w += 7 {
		var hw, hp float32
		p := &para{}
		rest := p.cut(runs, w, 14, true)
		cuts += len(p.done)
		rich := func(c *ui.Context, k any, r []Inline) ui.Element {
			kc := c.Key(k)
			return ui.RichText(kc).FontSize(14).LineHeight(bodyLine).Children(func() { a.inlineRuns(kc, r) })
		}
		tt := ui.NewTester(func(c *ui.Context) {
			a.links = nil
			ui.Column(c).Width(w).Children(func() {
				e := ui.Column(c.Key("w")).Shrink(0).Children(func() { rich(c, "whole", runs) })
				e.Draw(func(_ *ui.Painter, r ui.Rect) { hw = r.H })
				e = ui.Column(c.Key("p")).Shrink(0).Children(func() {
					for i, d := range p.done {
						rich(c, i, d)
					}
					rich(c, "rest", rest)
				})
				e.Draw(func(_ *ui.Painter, r ui.Rect) { hp = r.H })
			})
		}, 800, 6000)
		tt.Frame()
		tt.Frame()
		if !near(hw, hp) {
			t.Errorf("width %v: whole %v pieces %v (%d)", w, hw, hp, len(p.done))
		}
	}
	if cuts < 60 {
		t.Errorf("only %d pieces", cuts)
	}
}
