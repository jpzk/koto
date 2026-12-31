package shell

// attachvideo.go: a video in the message box (docs/DESIGN.md, "Attach a
// video"). What the platform does is behind VideoKit and backend.VideoSender;
// without either the app takes pictures only. A picked video is cleaned first
// (backend.NewVideo), then waits as the attachment, then uploads. Only one
// uploads at a time, and the message box stays free for text meanwhile.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// PickedFile is a file the user chose, read piece by piece.
type PickedFile struct {
	Name  string
	Size  int64
	Src   io.ReaderAt // not on the UI thread
	Close func()      // nil: nothing to close
}

func (f PickedFile) close() {
	if f.Close != nil {
		f.Close()
	}
}

// Still is a picture out of a video and what is known of the video.
type Still struct {
	Image []byte // png or jpeg, small
	W, H  int
	Dur   time.Duration // 0: not known
}

// VideoKit is the platform's part of attaching videos.
type VideoKit interface {
	// Pick asks for a picture or a video. done runs on any goroutine; a
	// cancel need not call it.
	Pick(done func(PickedFile, error))
	// Still takes the preview's picture. It blocks; an error only means that
	// there is no picture.
	Still(ctx context.Context, v backend.Video) (Still, error)
}

// SetVideoKit lets the app attach videos, if the backend can send them.
func (a *App) SetVideoKit(k VideoKit) {
	if _, ok := a.be.(backend.VideoSender); ok && k != nil {
		a.videoKit = k
	}
}

// attachedVideo is the video of an attachment.
type attachedVideo struct {
	file PickedFile
	v    backend.Video
	dur  time.Duration
	stop func() // ends the work on the preview
}

// videoCheck is a picked file that is being looked at.
type videoCheck struct{ name string }

// upload is the video on its way.
type upload struct {
	ref        Ref
	name       string
	sent, size int64
	cancel     func()
}

func (u *upload) percent() int { return int(u.sent * 100 / max(u.size, 1)) }

func errVideo(name string, err error) error { return fmt.Errorf("video %s: %w", name, err) }

// setAttach makes at the attachment, nil for none, and lets go of the one
// before. UI thread.
func (a *App) setAttach(at *attachment) {
	if old := a.attach; old != nil && old != at {
		old.release()
	}
	a.attach, a.checking = at, nil
}

// release closes the file of a video that is not needed any more.
func (at *attachment) release() {
	if at.video != nil {
		at.video.stop()
		at.video.file.close()
	}
	if at.small != nil {
		at.small.stop()
	}
}

// videoHead says whether a file begins as an mp4, mov or webm does. HEIC and
// AVIF pictures begin as an mp4 but for their brand.
func videoHead(b []byte) bool {
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		switch string(b[8:12]) {
		case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1", "avif", "avis":
			return false
		}
		return true
	}
	return strings.HasPrefix(string(b), "\x1a\x45\xdf\xa3")
}

// AttachPicked attaches a picked or dropped picture or video. A bad file shows
// its error and leaves any earlier attachment. UI thread.
func (a *App) AttachPicked(f PickedFile) {
	if !a.hasSel {
		a.attachErr = "select a session before you attach a file"
		f.close()
		return
	}
	ck := &videoCheck{name: f.Name}
	a.checking, a.attachErr = ck, ""
	// late: the user went on without this file. Its result counts for nothing.
	finish := func(fn func()) {
		a.post(func() {
			if a.checking != ck {
				f.close()
				return
			}
			a.checking = nil
			fn()
		})
	}
	fail := func(err error) {
		finish(func() { f.close(); a.attachErr = err.Error() })
	}
	go func() {
		head := make([]byte, min(f.Size, 12))
		if _, err := io.ReadFull(io.NewSectionReader(f.Src, 0, f.Size), head); err != nil {
			fail(fmt.Errorf("%s: could not read the file", f.Name))
			return
		}
		if !videoHead(head) {
			if f.Size > MaxImageBytes {
				fail(errImage(f.Name, errors.New("larger than 10 MiB")))
				return
			}
			data := make([]byte, f.Size)
			if _, err := io.ReadFull(io.NewSectionReader(f.Src, 0, f.Size), data); err != nil {
				fail(errImage(f.Name, errors.New("could not read the file")))
				return
			}
			finish(func() { f.close(); _ = a.Attach(f.Name, data) })
			return
		}
		v, err := backend.NewVideo(f.Src, f.Size)
		if err != nil {
			fail(errVideo(f.Name, err))
			return
		}
		finish(func() { a.attachVideo(f, v) })
	}()
}

// attachVideo puts a cleaned video in the message box and gets its preview.
func (a *App) attachVideo(f PickedFile, v backend.Video) {
	ctx, cancel := context.WithCancel(a.ctx)
	av := &attachedVideo{file: f, v: v, stop: cancel}
	at := &attachment{name: f.Name, video: av}
	a.setAttach(at)
	kit := a.videoKit
	if kit == nil {
		return
	}
	go func() {
		defer cancel()
		st, err := kit.Still(ctx, v)
		if err != nil || ctx.Err() != nil {
			return
		}
		bmp, err := ui.DecodeBitmap(st.Image)
		a.post(func() {
			at.w, at.h, av.dur = st.W, st.H, st.Dur
			if err == nil {
				at.bmp = bmp
			}
		})
	}()
}

// canPick: there is a file dialog.
func (a *App) canPick() bool { return a.picker != nil || a.videoKit != nil }

// pickAny is the paperclip where videos can be sent.
func (a *App) pickAny() {
	a.attachMenu = false
	a.videoKit.Pick(func(f PickedFile, err error) {
		a.post(func() {
			if err != nil {
				a.attachErr = err.Error()
				return
			}
			a.AttachPicked(f)
		})
	})
}

// attachWaits: what is attached cannot go yet. A file is still looked at, or
// a picture is made smaller, or it is a video and another one uploads.
func (a *App) attachWaits() bool {
	return a.checking != nil || a.attach != nil && a.attach.small != nil && a.attach.small.busy || a.uploading != nil && a.attach != nil && a.attach.video != nil
}

// sendVideo uploads at with body to ref. When it fails or is cancelled, text,
// video and place go back to the message box (unsend). UI thread.
func (a *App) sendVideo(ref Ref, text, body string, at *attachment, pl *place) {
	be, ok := a.be.(backend.VideoSender)
	if !ok { // SetVideoKit asks first
		a.unsend(ref, text, at, pl)
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.tel.notSent(a.chats[ref]) // an upload takes minutes: it is no message to measure
	u := &upload{ref: ref, name: at.name, size: at.video.v.Size(), cancel: cancel}
	a.uploading = u
	go func() {
		err := be.SendVideo(ctx, ref.Group, ref.Session, body, at.video.v, func(n int64) {
			a.post(func() { u.sent = max(u.sent, min(n, u.size)) })
		})
		cancelled := ctx.Err() != nil
		cancel()
		a.post(func() {
			a.uploading = nil
			if err == nil {
				at.release()
				return
			}
			switch {
			case !cancelled:
				a.attachErr = errVideo(at.name, err).Error()
				a.tel.fail(telemetry.SendFailed, err)
			case u.sent == u.size: // koto may have had all of it by then
				a.attachErr = "cancelled at the end of the upload; look at the chat before you send the video again"
			}
			a.unsend(ref, text, at, pl)
		})
	}()
}

// ---- view ----

// videoRows is the video on its way, and the file being looked at.
func (a *App) videoRows(c *ui.Context) {
	t := c.Theme()
	if u := a.uploading; u != nil {
		ui.Column(c.Key("upload")).PaddingX(sp3).PaddingY(sp1).Gap(sp1).Children(func() {
			ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
				name := u.name
				if u.ref != a.selected {
					name += " to " + u.ref.Group + "/" + sessionName(u.ref.Session)
				}
				ui.Text(c, name).FontSize(txtS).SingleLine().Shrink(1).MinWidth(0)
				state := fmt.Sprintf("%d%% of %s", u.percent(), kBytes(int(u.size)))
				if u.sent == u.size {
					state = "finishing"
				}
				ui.Text(c, state).FontSize(txtS).TextColor(t.TextMuted).NoWrap().Shrink(0)
				ui.Spacer(c)
				if a.attachText(c, "upload/cancel", "Cancel", "Cancel upload") {
					u.cancel()
				}
			})
			ui.Progress(c, float64(u.sent)/float64(max(u.size, 1))).Label("Upload of " + u.name).FillWidth()
		})
	}
	if ck := a.checking; ck != nil {
		ui.Row(c.Key("checking")).PaddingX(sp3).PaddingY(sp1).Gap(sp2).AlignItems(ui.Center).Children(func() {
			spinner(c, "attach/spin", 14, t.TextMuted, true)
			ui.Text(c, "Checking "+ck.name).FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
			if a.attachText(c, "attach/stop", "Cancel", "Stop checking") {
				a.checking = nil
			}
		})
	}
}

// attachText is a small button of the rows over the message box.
func (a *App) attachText(c *ui.Context, key, text, label string) bool {
	b := ui.Button(c.Key(key), text).Label(label).MinHeight(a.touchMin()).MinWidth(a.touchMin()).Shrink(0)
	return a.keepKeyboard(c, key, b).Clicked()
}

// videoChip is the preview of the attached video with its remove button.
func (a *App) videoChip(c *ui.Context, at *attachment) {
	t := c.Theme()
	av := at.video
	about := []string{}
	if av.dur > 0 {
		about = append(about, clock(av.dur))
	}
	if at.w > 0 {
		about = append(about, fmt.Sprintf("%dx%d", at.w, at.h))
	}
	about = append(about, kBytes(int(av.v.Size())))
	ui.Row(c.Key("attach/video")).PaddingX(sp3).PaddingY(sp1).Children(func() {
		ui.Row(c).Padding(sp1).Gap(sp2).Radius(radS).Background(t.Surface).AlignItems(ui.Center).Shrink(1).MinWidth(0).Children(func() {
			if at.bmp != nil {
				ui.Image(c.Key("still"), at.bmp).Fit(ui.Cover).Width(64).Height(48).Radius(radS).Shrink(0).Label("Preview of " + at.name)
				if at.frames++; at.frames == 2 {
					at.bmp.ReleasePixels()
				}
			} else {
				ui.Row(c.Key("still")).Width(64).Height(48).Radius(radS).Background(t.SurfacePressed).Shrink(0).
					Justify(ui.Center).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, icPlay).Width(iconM).Height(iconM).TextColor(t.TextMuted)
				})
			}
			ui.Column(c).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, at.name).FontSize(txtS).SingleLine().MinWidth(0)
				ui.Text(c, strings.Join(about, " · ")).FontSize(txtS).TextColor(t.TextMuted).SingleLine().MinWidth(0)
				if a.uploading != nil {
					ui.Text(c, "waits for the other upload").FontSize(txtS).TextColor(t.TextMuted).SingleLine().MinWidth(0)
				} else if av.v.PersonalRemoved() {
					ui.Text(c, "personal data removed").FontSize(txtS).TextColor(t.TextMuted).SingleLine().MinWidth(0)
				}
			})
			if a.attachText(c, "attach/remove", "Remove", "Remove video") {
				a.setAttach(nil)
			}
		})
	})
}

// ---- in the chat ----

// sentVideo takes the daemon's "[video: .cs/uploads/vid-<n>-<hex>.mp4]" line
// off the end of a user's message. Only that exact form is one: the path goes
// to the player without InlinePath, which refuses hidden directories.
func sentVideo(text string) (rest, path string) {
	i := strings.LastIndexByte(text, '\n')
	in, ok := strings.CutPrefix(text[i+1:], "[video: ")
	in, end := strings.CutSuffix(in, "]")
	name, dir := strings.CutPrefix(in, ".cs/uploads/vid-")
	num, name, dash := strings.Cut(name, "-")
	id, ext, dot := strings.Cut(name, ".")
	if !ok || !end || !dir || !dash || !dot || num == "" || strings.Trim(num, "0123456789") != "" ||
		len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" || ext != "mp4" && ext != "webm" {
		return text, ""
	}
	return text[:max(i, 0)], in
}

// itemVideo is the video that a user's message was sent with, "" for none.
func itemVideo(it *item) string {
	if it.Role != backend.RoleUser || !strings.HasSuffix(it.Text, "]") {
		return ""
	}
	_, p := sentVideo(it.Text)
	return p
}
