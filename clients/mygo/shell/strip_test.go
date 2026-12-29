//go:build !js

package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"golang.org/x/net/websocket"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/dirtyimg"
	"koto/clients/mygo/backend/mock"
	"koto/clients/mygo/backend/ws"
)

// wireHarness is the app whose Send goes through the real ws client; the
// channel has every text frame that reached the bridge's end of the socket.
func wireHarness(t *testing.T) (*harness, chan string) {
	t.Helper()
	frames := make(chan string, 64)
	srv := httptest.NewServer(websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: func(c *websocket.Conn) {
			for {
				var s string
				if websocket.Message.Receive(c, &s) != nil {
					return
				}
				frames <- s
				var f struct{ Req int }
				if json.Unmarshal([]byte(s), &f) == nil && f.Req != 0 {
					_ = websocket.JSON.Send(c, map[string]any{"t": "sent", "req": f.Req, "ok": true})
				}
			}
		},
	})
	t.Cleanup(srv.Close)
	c := ws.New(ws.NativeDialer(ws.WSURL(srv.URL), srv.URL, nil), ws.Options{})
	t.Cleanup(func() { _ = c.Close() })
	select {
	case <-frames: // connected: the client asks for the list
	case <-time.After(5 * time.Second):
		t.Fatal("the client did not connect")
	}
	// Send returns when the bridge has answered, which can be after the test
	// has seen the frame: the test ends only when every Send has returned.
	var sends sync.WaitGroup
	h := newHarnessWith(t, mock.Options{OnSend: func(g, s, text string, img *backend.Image) {
		sends.Add(1)
		defer sends.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Send(ctx, g, s, text, img); err != nil {
			t.Error(err)
		}
	}})
	t.Cleanup(sends.Wait) // before the client and the server close
	return h, frames
}

// sentFrame waits for the next message sent.
func sentFrame(t *testing.T, frames chan string) string {
	t.Helper()
	for {
		select {
		case raw := <-frames:
			if strings.Contains(raw, `"t":"send"`) {
				return raw
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no send frame")
		}
	}
}

// Every way to attach an image, for every type: the frame the bridge gets
// has none of the metadata, the same picture and its orientation, and what
// the client keeps for the chat is that same file.
func TestSentImageHasNoMetadata(t *testing.T) {
	picker := func(f dirtyimg.File) Picker {
		return func(done func(string, []byte, error)) { go done(f.Name, f.Data, nil) }
	}
	ways := []struct {
		name   string
		attach func(h *harness, f dirtyimg.File)
	}{
		{"drop", func(h *harness, f dirtyimg.File) {
			if !h.tt.DropFiles(600, 300, writeFile(t, f.Name, f.Data)) {
				t.Fatal("the chat did not take the drop")
			}
		}},
		{"paperclip", func(h *harness, f dirtyimg.File) {
			h.app.SetPicker(picker(f))
			h.tt.Frame()
			h.click("Attach")
		}},
		{"camera", func(h *harness, f dirtyimg.File) {
			h.app.SetPicker(func(func(string, []byte, error)) { t.Error("the file picker opened") })
			h.app.SetCamera(picker(f))
			h.phone()
			h.app.OpenChat()
			h.tt.Frame()
			h.click("Attach")
			h.tt.Frame()
			h.click("Camera")
		}},
		{"AttachFile", func(h *harness, f dirtyimg.File) { _ = h.app.AttachFile(writeFile(t, f.Name, f.Data)) }},
		{"Attach", func(h *harness, f dirtyimg.File) { _ = h.app.Attach(f.Name, f.Data) }},
	}
	for _, way := range ways {
		for _, f := range dirtyimg.All(6) {
			t.Run(way.name+"/"+f.Name, func(t *testing.T) {
				h, frames := wireHarness(t)
				way.attach(h, f)
				h.drainUntil("attached", func() bool { return h.app.Attached() == f.Name && h.app.attach.bmp != nil })
				kept := h.app.attach.img.Data()
				h.want("location and camera data removed")
				h.want(kBytes(len(kept)))
				h.app.Submit()
				if h.app.Attached() != "" {
					t.Fatal("not sent")
				}
				raw := sentFrame(t, frames)
				var m struct {
					Image []byte `json:"image"` // base64
					Mime  string `json:"image_mime"`
				}
				if err := json.Unmarshal([]byte(raw), &m); err != nil {
					t.Fatal(err)
				}
				if len(m.Image) == 0 || m.Mime != f.Mime {
					t.Fatalf("sent %d bytes of %q", len(m.Image), m.Mime)
				}
				if left := f.Left(m.Image); left != nil {
					t.Errorf("the bridge got %q", left)
				}
				if strings.Contains(raw, base64.StdEncoding.EncodeToString(f.Data)[:400]) {
					t.Error("the bridge got the picked file")
				}
				if !bytes.Equal(m.Image, kept) {
					t.Error("the client keeps another file than it sent")
				}
				was, _, err1 := image.Decode(bytes.NewReader(f.Data))
				is, _, err2 := image.Decode(bytes.NewReader(m.Image))
				if err1 != nil || err2 != nil || fmt.Sprint(was) != fmt.Sprint(is) {
					t.Errorf("the picture changed (%v, %v)", err1, err2)
				}
				if f.Mime != "image/gif" && !bytes.Contains(m.Image, []byte("II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06")) {
					t.Error("the orientation is gone")
				}
			})
		}
	}
}

// A file whose metadata cannot be found safely is not attached, and says
// so; a clean image makes no remark.
func TestAttachUnparsable(t *testing.T) {
	h, _ := imgHarness(t)
	f := dirtyimg.JPEG(6)
	h.tt.DropFiles(600, 300, writeFile(t, "cut.jpg", f.Data[:len(f.Data)*2/3]))
	h.tt.Frame()
	if h.app.Attached() != "" {
		t.Fatal("a file cut short was attached")
	}
	h.want("image cut.jpg: not sent: its metadata cannot be removed safely (the file is cut short)")
	if err := h.app.Attach("ok.png", pngBytes(t, 8, 8)); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	h.wantNot("location and camera data removed")
}

// The preview shows a cleaned photo turned as the original, for all eight
// orientations, each of which looks different.
func TestPreviewOrientation(t *testing.T) {
	draw := func(data []byte) []byte {
		bmp, err := ui.DecodeBitmap(data)
		if err != nil {
			t.Fatal(err)
		}
		tt := ui.NewTester(func(c *ui.Context) { ui.Image(c, bmp).Fit(ui.Contain).Width(64).Height(64) }, 64, 64)
		tt.Frame()
		return tt.Image().Pix
	}
	seen := map[string]int{}
	for o := 1; o <= 8; o++ {
		f := dirtyimg.JPEG(o)
		got := draw(cleanImage(t, f.Data, f.Mime).Data())
		if !bytes.Equal(got, draw(f.Data)) {
			t.Errorf("orientation %d: the preview turned", o)
		}
		if p := seen[string(got)]; p != 0 {
			t.Errorf("orientations %d and %d look the same", p, o)
		}
		seen[string(got)] = o
	}
}

// Private by default (docs/DESIGN.md): a photo never carries where it was
// taken, and a place goes out only when the user writes it, as written.
func TestPrivateByDefault(t *testing.T) {
	for _, text := range []string{"look at this", "I am at 48.1374, 11.5755"} {
		for _, f := range dirtyimg.All(6) {
			h, frames := wireHarness(t)
			if err := h.app.Attach(f.Name, f.Data); err != nil {
				t.Fatal(err)
			}
			h.app.draft = text
			h.app.Submit()
			var m map[string]any
			if err := json.Unmarshal([]byte(sentFrame(t, frames)), &m); err != nil {
				t.Fatal(err)
			}
			if m["text"] != text {
				t.Errorf("%s: sent the text %q, want %q", f.Name, m["text"], text)
			}
			data, err := base64.StdEncoding.DecodeString(fmt.Sprint(m["image"]))
			if err != nil || len(data) == 0 {
				t.Fatalf("%s: no image sent (%v)", f.Name, err)
			}
			if left := f.Left(data); left != nil {
				t.Errorf("%s: the photo carries %q", f.Name, left)
			}
			// A new field is a new way for a place to go out: it needs an
			// explicit action of the user, and then a line here.
			for k, v := range m {
				switch k {
				case "t", "group", "session", "text", "image", "image_mime":
				case "req": // the number the answer comes back with: a small count, no room for a place
					if r, ok := v.(float64); !ok || r != math.Trunc(r) || r < 1 || r > 1000 {
						t.Errorf("%s: req is %v, want a small whole number", f.Name, v)
					}
				default:
					t.Errorf("%s: the message has an unexpected field %q", f.Name, k)
				}
			}
		}
	}
}

// The other half of the rule: photos go out while the app could read the
// position, and it neither reads it nor adds it. A place goes only after a
// tap on Location, and stays out of the photo even then.
func TestPhotoNeverBringsPlace(t *testing.T) {
	h, frames := wireHarness(t)
	d := h.device()
	f := dirtyimg.All(6)[0]
	send := func() (text string, img []byte) {
		if err := h.app.Attach(f.Name, f.Data); err != nil {
			t.Fatal(err)
		}
		h.app.SetDraft("look")
		h.tt.Frame()
		h.app.Submit()
		var m struct {
			Text  string `json:"text"`
			Image []byte `json:"image"`
		}
		if err := json.Unmarshal([]byte(sentFrame(t, frames)), &m); err != nil {
			t.Fatal(err)
		}
		h.drainUntil("idle", func() bool { return !h.app.running() })
		return m.Text, m.Image
	}
	text, plain := send()
	if text != "look" || len(d.asks) != 0 {
		t.Fatalf("a photo alone sent %q and asked the device %d times", text, len(d.asks))
	}
	d.tap()
	d.answer(0, here, nil)
	text, img := send()
	if !strings.HasPrefix(text, "look\n[location: ") || !bytes.Equal(img, plain) {
		t.Errorf("with a place: text %q, the photo unchanged %v", text, bytes.Equal(img, plain))
	}
}
