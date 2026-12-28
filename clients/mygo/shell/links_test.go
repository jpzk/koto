package shell

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"strings"
	"testing"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

func TestDetectLinks(t *testing.T) {
	P := func(s string) LinkSpan { return LinkSpan{Kind: LinkPlain, Text: s} }
	U := func(s string) LinkSpan { return LinkSpan{Kind: LinkURL, Text: s, Target: s} }
	F := func(s, target string) LinkSpan { return LinkSpan{Kind: LinkPath, Text: s, Target: target} }
	cases := []struct {
		in   string
		want []LinkSpan
	}{
		{"", nil},
		{"plain text, nothing here", []LinkSpan{P("plain text, nothing here")}},
		{"see https://koto.dev/docs.", []LinkSpan{P("see "), U("https://koto.dev/docs"), P(".")}},
		{"(http://x.io/a_(b))", []LinkSpan{P("("), U("http://x.io/a_(b)"), P(")")}},
		{"<https://a.b/c?d=1#e>", []LinkSpan{P("<"), U("https://a.b/c?d=1#e"), P(">")}},
		{"wrote notes/x.md and goal/y/shot.png", []LinkSpan{P("wrote "), F("notes/x.md", "notes/x.md"), P(" and "), F("goal/y/shot.png", "goal/y/shot.png")}},
		{"at /workspace/notes/x.md:", []LinkSpan{P("at "), F("/workspace/notes/x.md", "notes/x.md"), P(":")}},
		{"\"./a/b.go\",", []LinkSpan{P("\""), F("./a/b.go", "a/b.go"), P("\",")}},
		// Prose with slashes, versions, dotfiles alone, traversal, absolute
		// paths elsewhere, other schemes: plain text.
		{"and/or 1/2 v1.2/3.4 x.md /etc/passwd.txt ../up/x.md a//b.md a/./b.md ftp://h/x.md javascript:alert(1) https://",
			[]LinkSpan{P("and/or 1/2 v1.2/3.4 x.md /etc/passwd.txt ../up/x.md a//b.md a/./b.md ftp://h/x.md javascript:alert(1) https://")}},
		{"line\nhttps://a.io\n", []LinkSpan{P("line\n"), U("https://a.io"), P("\n")}},
	}
	for _, c := range cases {
		got := DetectLinks(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("DetectLinks(%q)\n got %#v\nwant %#v", c.in, got, c.want)
		}
		var b strings.Builder
		for _, s := range got {
			b.WriteString(s.Text)
		}
		if b.String() != c.in {
			t.Errorf("DetectLinks(%q) does not join back: %q", c.in, b.String())
		}
	}
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// An https link opens at once; an http link asks first.
func TestLinkOpenExternal(t *testing.T) {
	h := newHarness(t, 0)
	ch := h.app.current()
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "l1", Role: backend.RoleAssistant,
		Text: "docs at https://koto.dev/x and **http://plain.io/y**"})
	h.tt.Frame()
	h.click("https://koto.dev/x")
	h.tt.Frame()
	if got := h.tt.OpenedURLs(); len(got) != 1 || got[0] != "https://koto.dev/x" {
		t.Fatalf("opened %q", got)
	}
	h.click("http://plain.io/y")
	h.tt.Frame()
	h.want("Open an unencrypted http link?")
	if got := h.tt.OpenedURLs(); len(got) != 1 {
		t.Fatalf("http opened without confirmation: %q", got)
	}
	h.click("Cancel")
	h.tt.Frame()
	h.wantNot("Open an unencrypted http link?")
	h.click("http://plain.io/y")
	h.tt.Frame()
	h.click("Open")
	h.tt.Frame()
	if got := h.tt.OpenedURLs(); len(got) != 2 || got[1] != "http://plain.io/y" {
		t.Fatalf("opened %q", got)
	}
}

// A workspace path opens the viewer: text, an image, and a clean "not
// available yet" while the bridge answers 404.
func TestPathViewer(t *testing.T) {
	h := newHarnessWith(t, mock.Options{Files: map[string]backend.File{
		"main/notes/x.md":       {Data: []byte("# notes\nhello **viewer**"), Mime: "text/markdown"},
		"main/goal/y/shot.png":  {Data: pngBytes(t, 40, 30), Mime: "image/png"},
		"main/goal/y/huge.png":  {Data: hugePNGHeader(), Mime: "image/png"},
		"main/goal/y/liar.webp": {Data: pngBytes(t, 4, 4), Mime: "image/webp"},
	}})
	ch := h.app.current()
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "p1", Role: backend.RoleAssistant,
		Text: "wrote notes/x.md, see `goal/y/shot.png`, also goal/y/missing.txt goal/y/huge.png goal/y/liar.webp"})
	h.tt.Frame()
	// Wide enough that the last path is not clipped by the right panel.
	h.tt.SetSize(1400, 720)
	open := func(p, state string) {
		t.Helper()
		h.click(p)
		h.drainUntil(p+" loaded", func() bool { return h.app.ViewerState() != "loading" })
		if got := h.app.ViewerState(); got != state {
			t.Fatalf("%s: viewer %q, want %q; texts %q", p, got, state, h.tt.Texts())
		}
	}
	open("notes/x.md", "text")
	h.want("hello viewer")
	h.click("Close")
	h.tt.Frame()
	if h.app.ViewerState() != "" {
		t.Fatalf("viewer still open")
	}
	open("goal/y/shot.png", "image")
	h.tt.Frame()
	h.tt.Frame() // second frame drops the CPU pixels; it must still draw
	h.click("Close")
	h.tt.Frame()
	open("goal/y/missing.txt", "notfound")
	h.want("file not found")
	h.click("Close")
	h.tt.Frame()
	open("goal/y/huge.png", "error")
	h.want("over 16384x16384")
	h.click("Close")
	h.tt.Frame()
	open("goal/y/liar.webp", "error")
	h.click("Close")
	h.tt.Frame()
	if len(h.tt.OpenedURLs()) != 0 {
		t.Errorf("a path opened externally: %q", h.tt.OpenedURLs())
	}
}

// On a phone the viewer is a full panel with a back button.
func TestMobileViewer(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	h.app.OpenChat()
	h.tt.Frame()
	ch := h.app.current()
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "p2", Role: backend.RoleUser, Text: "open notes/x.md"})
	h.tt.Frame()
	h.click("notes/x.md")
	h.drainUntil("viewer", func() bool { return h.app.ViewerState() == "notfound" })
	if got := h.app.Layout(); got != "mobile-viewer" {
		t.Fatalf("layout %q", got)
	}
	h.want("file not found")
	if r, ok := h.tt.Find("Back"); !ok || r.H < TouchTarget {
		t.Errorf("Back %v %v, want >= %d tall", r, ok, TouchTarget)
	}
	h.click("Back")
	h.tt.Frame()
	if got := h.app.Layout(); got != "mobile-chat" {
		t.Fatalf("after back: layout %q", got)
	}
}

// hugePNGHeader is a valid PNG signature and IHDR claiming 20000x20000:
// DecodeConfig reads it, and the check must refuse before any decode.
func hugePNGHeader() []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := []byte{0, 0, 0x4e, 0x20, 0, 0, 0x4e, 0x20, 8, 6, 0, 0, 0}
	b.Write([]byte{0, 0, 0, 13})
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	crc := crc32IEEE(chunk)
	b.Write([]byte{byte(crc >> 24), byte(crc >> 16), byte(crc >> 8), byte(crc)})
	return b.Bytes()
}
