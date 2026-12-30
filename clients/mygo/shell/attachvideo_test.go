package shell

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

const clipPlace = "+52.5163+013.3777/"

func ebml(id uint32, p ...[]byte) []byte {
	b := bytes.TrimLeft(binary.BigEndian.AppendUint32(nil, id), "\x00")
	body := bytes.Join(p, nil)
	return append(binary.BigEndian.AppendUint32(b, 0x10000000|uint32(len(body))), body...)
}

// clip is a small webm whose tags say where it was taken; extra goes into
// its segment.
func clip(extra ...[]byte) []byte {
	return append(ebml(0x1a45dfa3, ebml(0x4282, []byte("webm"))), ebml(0x18538067,
		ebml(0x1549a966, ebml(0x2ad7b1, []byte{0x0f, 0x42, 0x40})),
		ebml(0x1654ae6b, ebml(0xae, ebml(0xd7, []byte{1}), ebml(0x73c5, []byte{1}), ebml(0x83, []byte{1}), ebml(0x86, []byte("V_VP8")),
			ebml(0xe0, ebml(0xb0, []byte{64}), ebml(0xba, []byte{48})))),
		ebml(0x1254c367, ebml(0x7373, ebml(0x67c8, ebml(0x45a3, []byte("LOCATION")), ebml(0x4487, []byte(clipPlace))))),
		bytes.Join(extra, nil),
		ebml(0x1f43b675, ebml(0xe7, []byte{0}), ebml(0xa3, append([]byte{0x81, 0, 0, 0x80}, bytes.Repeat([]byte{7}, 4000)...))))...)
}

// fakeKit is a platform whose user picks next.
type fakeKit struct {
	t      *testing.T
	next   PickedFile
	closed map[string]int
}

func (k *fakeKit) Pick(done func(PickedFile, error)) { go done(k.next, nil) }
func (k *fakeKit) Still(context.Context, backend.Video) (Still, error) {
	return Still{Image: pngBytes(k.t, 64, 48), W: 1920, H: 1080, Dur: 12 * time.Second}, nil
}
func (k *fakeKit) file(name string, b []byte) PickedFile {
	return PickedFile{Name: name, Size: int64(len(b)), Src: bytes.NewReader(b), Close: func() { k.closed[name]++ }}
}

func videoHarness(t *testing.T, opt mock.Options) (*harness, *fakeKit) {
	h := newHarnessWith(t, opt)
	k := &fakeKit{t: t, closed: map[string]int{}}
	h.app.SetVideoKit(k)
	h.tt.Frame()
	return h, k
}

func (h *harness) pickVideo(k *fakeKit, name string, b []byte) {
	h.t.Helper()
	k.next = k.file(name, b)
	h.click("Attach")
	h.drainUntil(name+" with its preview", func() bool {
		return h.app.Attached() == name && h.app.attach.bmp != nil
	})
}

// Pick, preview, remove, send, progress, and the video plays in the chat, also
// after a reload. What goes out has the picture and no place.
func TestVideoPickSendPlay(t *testing.T) {
	for _, mobile := range []bool{false, true} {
		t.Run(map[bool]string{false: "desktop", true: "mobile"}[mobile], func(t *testing.T) {
			var out []byte
			half, on := make(chan struct{}), make(chan struct{})
			h, k := videoHarness(t, mock.Options{OnSendVideo: func(_ context.Context, group, _, text string, v backend.Video, sent func(int64)) error {
				if text != "look at this" {
					t.Errorf("sent the text %q", text)
				}
				out, _ = io.ReadAll(v.Reader())
				sent(v.Size() / 2)
				close(half)
				<-on
				return nil
			}})
			if mobile {
				h.tt.SetSize(390, 844)
				h.app.OpenChat()
				h.tt.Frame()
			}
			ref, file := h.app.selected, clip()
			h.pickVideo(k, "gone.webm", file)
			h.want("gone.webm")
			h.want("0:12 · 1920x1080 · " + kBytes(len(file)))
			h.want("location and camera data removed")
			h.click("Remove video")
			if h.app.Attached() != "" || k.closed["gone.webm"] != 1 {
				t.Fatalf("after Remove: attached %q, closed %v", h.app.Attached(), k.closed)
			}

			h.pickVideo(k, "clip.webm", file)
			h.app.draft = "look at this"
			h.tt.Frame()
			h.click("Send")
			<-half
			h.drainUntil("half", func() bool { return h.tt.HasText("50% of " + kBytes(len(file))) })
			if h.app.draft != "" || h.app.Attached() != "" {
				t.Fatal("the message box still has what is being sent")
			}
			close(on)
			sent := func() string {
				for _, it := range h.app.current().items {
					if p := itemVideo(it); p != "" {
						return p
					}
				}
				return ""
			}
			h.drainUntil("the message", func() bool { return h.app.uploading == nil && sent() != "" })
			if !bytes.Contains(file, []byte(clipPlace)) || len(out) != len(file) || !bytes.Contains(out, bytes.Repeat([]byte{7}, 4000)) {
				t.Fatalf("sent %d bytes of %d, or without the picture", len(out), len(file))
			}
			if bytes.Contains(out, []byte(clipPlace)) || bytes.Contains(out, []byte("LOCATION")) {
				t.Fatal("the place was sent")
			}
			if k.closed["clip.webm"] != 1 {
				t.Fatalf("closed %v", k.closed)
			}

			// The reload: a new app, which knows only what koto tells it.
			path := sent()
			h.app = New(h.app.be, func(fn func()) { h.q <- fn })
			p := &fakePlayer{}
			h.app.SetVideo(p)
			h.tt = ui.NewTester(h.app.View, 1100, 720)
			if mobile {
				h.tt.SetSize(390, 844)
			}
			h.app.Start(t.Context())
			h.drainUntil("the session", func() bool { return h.app.loaded && h.app.current() != nil && h.app.current().hasUse })
			h.app.Select(ref)
			h.app.OpenChat()
			h.drainUntil("the message again", func() bool { return sent() == path })
			h.tt.Advance(3 * time.Second)
			h.tt.Frame()
			h.want("look at this")
			h.wantNot(".cs/uploads")
			h.click("Play video " + path[strings.LastIndex(path, "/")+1:])
			if p.open != ref.Group+"/"+path {
				t.Fatalf("the player has %q open, want %s", p.open, path)
			}
			h.ready(p)
			if !p.shown {
				t.Fatal("the picture does not show")
			}
		})
	}
}

// Cancel and a refusal send nothing and put text and video back; meanwhile text
// goes, and a second video waits.
func TestVideoCancelAndRefused(t *testing.T) {
	began, answer := make(chan struct{}, 4), make(chan error)
	h, k := videoHarness(t, mock.Options{OnSendVideo: func(ctx context.Context, _, _, _ string, v backend.Video, sent func(int64)) error {
		sent(10)
		began <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-answer:
			return err
		}
	}})
	back := func(name string) {
		t.Helper()
		h.drainUntil(name+" is back", func() bool { return h.app.uploading == nil && h.app.Attached() == name })
		if h.app.draft != "look" || k.closed[name] != 0 {
			t.Fatalf("draft %q, closed %v", h.app.draft, k.closed)
		}
		for _, it := range h.app.current().items {
			if it.Role == backend.RoleUser && strings.Contains(it.Text, "look") {
				t.Fatalf("a message was sent: %q", it.Text)
			}
		}
	}
	h.pickVideo(k, "a.webm", clip())
	h.app.draft = "look"
	h.app.submit()
	<-began
	h.drainUntil("the upload", func() bool { return h.app.uploading != nil && h.app.uploading.sent == 10 })
	h.click("Cancel upload")
	back("a.webm")
	if h.app.AttachError() != "" {
		t.Errorf("a cancel is no error: %q", h.app.AttachError())
	}

	h.app.submit()
	<-began
	h.tt.Frame()
	h.pickVideo(k, "b.webm", clip())
	h.want("waits for the other upload")
	if h.app.canSubmit() || h.app.submitText("two") {
		t.Fatal("two videos at once")
	}
	h.click("Remove video")
	h.app.draft = "text meanwhile"
	if !h.app.canSubmit() {
		t.Fatal("no text can be sent during an upload")
	}
	h.app.draft = ""
	answer <- errors.New("the group is full")
	back("a.webm")
	h.want("video a.webm: the group is full")
}

// A file that is not taken says why and leaves what was attached.
func TestVideoPickRefused(t *testing.T) {
	h, k := videoHarness(t, mock.Options{OnSendVideo: func(context.Context, string, string, string, backend.Video, func(int64)) error {
		t.Error("something was sent")
		return nil
	}})
	h.pickVideo(k, "good.webm", clip())
	big := k.file("big.webm", clip())
	big.Size = backend.VideoMax + 1
	for _, c := range []struct {
		f    PickedFile
		want string
	}{
		{big, "larger than 100 MiB"},
		{k.file("odd.webm", clip(ebml(0x4fff, []byte(clipPlace)))), "cannot be removed safely"},
		{k.file("cut.webm", clip()[:2000]), "not sent"},
		{k.file("notes.txt", []byte("hello, not a video")), "not an allowed image type"},
		{k.file("shot.heic", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")), "not an allowed image type"},
	} {
		h.app.AttachPicked(c.f)
		if h.app.canSubmit() {
			t.Fatalf("%s: can be sent while it is checked", c.f.Name)
		}
		h.drainUntil(c.f.Name, func() bool { return h.app.checking == nil })
		if !strings.Contains(h.app.AttachError(), c.want) || h.app.Attached() != "good.webm" || k.closed[c.f.Name] != 1 {
			t.Errorf("%s: error %q, attached %q, closed %v", c.f.Name, h.app.AttachError(), h.app.Attached(), k.closed)
		}
	}
	// A picture goes the way it always went.
	h.app.AttachPicked(k.file("shot.png", pngBytes(t, 8, 8)))
	h.drainUntil("the picture", func() bool { return h.app.Attached() == "shot.png" })
	if h.app.attach.video != nil || k.closed["good.webm"] != 1 {
		t.Errorf("closed %v", k.closed)
	}
}

// Only the daemon's own line in a user's message is a video.
func TestSentVideoLine(t *testing.T) {
	const p = ".cs/uploads/vid-3-0123456789abcdef.mp4"
	for in, want := range map[string]string{
		"look\n[video: " + p + "]":                                      p,
		"[video: " + p + "]":                                            p,
		"[video: " + p + "] and more":                                   "",
		"[video: .cs/uploads/vid-3-0123456789abcdef.mp4/../../ctl]":     "",
		"[video: .cs/uploads/vid-3-0123456789abcdeF.mp4]":               "",
		"[video: .cs/uploads/vid--0123456789abcdef.mp4]":                "",
		"[video: .cs/uploads/img-3-0123456789abcdef.mp4]":               "",
		"[video: .cs/uploads/vid-3-0123456789abcdef.mov]":               "",
		"[video: /workspace/.cs/uploads/vid-3-0123456789abcdef.webm]":   "",
		"look\n[video not delivered: the VM's disk is full, try later]": "",
	} {
		it := &item{}
		it.Role, it.Text = backend.RoleUser, in
		if got := itemVideo(it); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if it.Role = backend.RoleAssistant; itemVideo(it) != "" || shownText(it) != in {
			t.Errorf("%q of an agent became a video", in)
		}
	}
	rest, _, ok := splitPlace("here\n" + newPlaceLine(Position{Lat: 1, Lon: 2, Acc: 5, At: time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)}, false).String() + "\n[video not delivered: why]")
	if !ok || rest != "here\n[video not delivered: why]" {
		t.Errorf("the place before the line: %v %q", ok, rest)
	}
}
