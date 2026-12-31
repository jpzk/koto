package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

type sent struct {
	text string
	img  *backend.Image
}

func imgHarness(t *testing.T) (*harness, chan sent) {
	t.Helper()
	got := make(chan sent, 8)
	h := newHarnessWith(t, mock.Options{OnSend: func(_, _, text string, img *backend.Image) {
		got <- sent{text, img}
	}})
	return h, got
}

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A png dropped on the chat shows as a chip, rides along with Send as
// image/image_mime, and shows as a thumbnail that opens full size.
func TestImageDropSend(t *testing.T) {
	h, got := imgHarness(t)
	data := pngBytes(t, 40, 30)
	if !h.tt.DropFiles(600, 300, writeFile(t, "shot.png", data)) {
		t.Fatal("chat did not take the drop")
	}
	if h.app.Attached() != "shot.png" {
		t.Fatalf("attached %q, err %q", h.app.Attached(), h.app.AttachError())
	}
	h.drainUntil("chip decoded", func() bool { return h.app.attach.bmp != nil })
	h.want("shot.png")
	h.want("40x30")
	h.tt.Frame()
	h.tt.Frame() // chip pixels released after it shows; still draws
	h.click("Send")
	s := <-got
	if s.img == nil || s.img.Mime() != "image/png" || len(s.img.Data()) != len(data) {
		t.Fatalf("send carried %+v", s.img)
	}
	if h.app.Attached() != "" {
		t.Fatalf("chip still there after send")
	}
	h.drainUntil("thumbnail", func() bool { return h.app.ThumbCount() == 1 })
	h.tt.Frame()
	h.tt.Frame()
	if err := h.tt.Click("image thumbnail"); err != nil {
		t.Fatalf("click thumbnail: %v", err)
	}
	h.drainUntil("full size", func() bool { return h.app.ViewerState() == "image" })
}

// Refused files show an error and never replace a good attachment.
func TestImageDropRefused(t *testing.T) {
	h, _ := imgHarness(t)
	big := filepath.Join(t.TempDir(), "big.png")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxImageBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	cases := []struct{ path, want string }{
		{big, "larger than 10 MiB"},
		{writeFile(t, "notes.txt", []byte("hello, not an image")), "not an allowed image type"},
		{writeFile(t, "x.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)), "not an allowed image type"},
		{writeFile(t, "huge.png", hugePNGHeader()), "over 16384x16384"},
	}
	for _, c := range cases {
		h.tt.DropFiles(600, 300, c.path)
		h.tt.Frame()
		if h.app.Attached() != "" {
			t.Fatalf("%s: attached", c.path)
		}
		if !strings.Contains(h.app.AttachError(), c.want) {
			t.Fatalf("%s: error %q, want %q", c.path, h.app.AttachError(), c.want)
		}
		h.want(h.app.AttachError())
	}
	// A good file clears the error; a bad one after it keeps it attached.
	h.tt.DropFiles(600, 300, writeFile(t, "ok.png", pngBytes(t, 8, 8)))
	if h.app.Attached() != "ok.png" || h.app.AttachError() != "" {
		t.Fatalf("attached %q err %q", h.app.Attached(), h.app.AttachError())
	}
	h.tt.DropFiles(600, 300, big)
	if h.app.Attached() != "ok.png" || h.app.AttachError() == "" {
		t.Fatalf("bad drop dropped the attachment: %q %q", h.app.Attached(), h.app.AttachError())
	}
	h.tt.Frame()
	h.click("Remove")
	if h.app.Attached() != "" {
		t.Fatal("remove kept the image")
	}
}

// The paperclip button shows only with a picker, and attaches its pick.
func TestImagePicker(t *testing.T) {
	h, got := imgHarness(t)
	h.wantNot("Attach")
	h.app.SetPicker(func(done func(string, []byte, error)) {
		go done("pick.png", pngBytes(t, 12, 9), nil)
	})
	h.tt.Frame()
	h.click("Attach")
	h.drainUntil("picked", func() bool { return h.app.Attached() == "pick.png" })
	// Image alone, no text: Enter in the composer still sends.
	h.click("Send")
	if s := <-got; s.img == nil || s.text != "" {
		t.Fatalf("sent %+v", s)
	}
}

// A user msg first seen without image_mime and re-sent with it (the bridge
// learns the image from the line after the prompt) gets the thumbnail.
func TestImageEchoOnUpdate(t *testing.T) {
	h := newHarness(t, 0)
	ch := h.app.current()
	ch.sentImgs = append(ch.sentImgs, cleanImage(t, pngBytes(t, 12, 8), "image/png"))
	u := backend.Event{T: backend.EvMsg, ID: "u-9", Role: backend.RoleUser, Text: "look"}
	h.app.apply(ch, u)
	if ch.byID["u-9"].thumb != nil {
		t.Fatal("thumb without image_mime")
	}
	u.Text, u.ImageMime = "look\n[image: .cs/uploads/img-1-ab.png]", "image/png"
	h.app.apply(ch, u)
	h.drainUntil("thumbnail decoded", func() bool { return h.app.ThumbCount() == 1 })
	if len(ch.sentImgs) != 0 {
		t.Fatalf("sent image not consumed: %d left", len(ch.sentImgs))
	}
	// The thumbnail stands for the daemon's marker line: the internal
	// .cs/uploads path is neither drawn nor in the state, the prompt is,
	// and the thumbnail still opens full size.
	h.tt.Frame()
	h.want("look")
	h.wantNot(".cs/uploads")
	for _, m := range h.app.Snapshot().Messages {
		if strings.Contains(m.Text, ".cs/uploads") {
			t.Fatalf("snapshot msg %q shows the upload path", m.Text)
		}
	}
	h.tt.Frame()
	if err := h.tt.Click("image thumbnail"); err != nil {
		t.Fatalf("click thumbnail: %v", err)
	}
	h.drainUntil("full size", func() bool { return h.app.ViewerState() == "image" })
}

// Without a thumbnail (an image another client sent) the marker line is
// all there is, so it stays; only the exact trailing marker is dropped.
func TestShownText(t *testing.T) {
	bmp := &thumb{bmp: &ui.Bitmap{}}
	for _, c := range []struct {
		text string
		th   *thumb
		role string
		want string
	}{
		{"look\n[image: .cs/uploads/img-1-ab.png]", bmp, backend.RoleUser, "look"},
		{"[image: .cs/uploads/img-1-ab.png]", bmp, backend.RoleUser, ""},
		{"look\n[image: .cs/uploads/img-1-ab.png]", nil, backend.RoleUser, "look\n[image: .cs/uploads/img-1-ab.png]"},
		{"look\n[image: .cs/uploads/img-1-ab.png]", &thumb{}, backend.RoleUser, "look\n[image: .cs/uploads/img-1-ab.png]"},
		{"look\n[image: .cs/uploads/img-1-ab.png]", bmp, backend.RoleAssistant, "look\n[image: .cs/uploads/img-1-ab.png]"},
		{"[image: .cs/uploads/x.png] then more", bmp, backend.RoleUser, "[image: .cs/uploads/x.png] then more"},
		{"look\n[image: /etc/passwd]", bmp, backend.RoleUser, "look\n[image: /etc/passwd]"},
	} {
		it := &item{thumb: c.th}
		it.Text, it.Role = c.text, c.role
		if got := shownText(it); got != c.want {
			t.Errorf("shownText(%q, thumb=%v, %s) = %q, want %q", c.text, c.th != nil, c.role, got, c.want)
		}
	}
}

func cleanImage(t *testing.T, data []byte, mime string) backend.Image {
	t.Helper()
	im, err := backend.NewImage(data, mime)
	if err != nil {
		t.Fatal(err)
	}
	return im
}
