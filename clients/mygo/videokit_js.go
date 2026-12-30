//go:build js

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"strings"
	"syscall/js"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/shell"
)

// browserVideos is the shell.VideoKit of a page.
type browserVideos struct{}

func newVideoKit() shell.VideoKit { return browserVideos{} }

const pickTypes = "image/png,image/jpeg,image/gif,image/webp,video/mp4,video/quicktime,video/webm"

func (browserVideos) Pick(done func(shell.PickedFile, error)) {
	chooseFile(pickTypes, false, func(f js.Value) { go done(pickedFile(f), nil) })
}

// pickedFile hands a File over as it is: nothing is read yet.
func pickedFile(f js.Value) shell.PickedFile {
	return shell.PickedFile{Name: f.Get("name").String(), Size: int64(f.Get("size").Float()), Src: ws.BlobReader{Blob: f}}
}

const (
	stillWait = 10 * time.Second
	stillSide = 192 // pixels of the longer side
)

var errNoStill = errors.New("no picture")

// Still plays nothing: it seeks a video element that is not on the page.
func (browserVideos) Still(ctx context.Context, v backend.Video) (st shell.Still, err error) {
	defer func() { // a broken video throws out of drawImage
		if recover() != nil {
			err = errNoStill
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, stillWait)
	defer cancel()
	blob, err := ws.VideoBlob(v)
	if err != nil {
		return st, err
	}
	doc, urls := js.Global().Get("document"), js.Global().Get("URL")
	src := urls.Call("createObjectURL", blob)
	defer urls.Call("revokeObjectURL", src)
	el := doc.Call("createElement", "video")
	el.Set("muted", true)
	el.Set("preload", "auto")
	el.Call("setAttribute", "playsinline", "")
	events := make(chan string, 8)
	f := js.FuncOf(func(_ js.Value, a []js.Value) any {
		select {
		case events <- a[0].Get("type").String():
		default:
		}
		return nil
	})
	names := []string{"loadeddata", "seeked", "error"}
	for _, n := range names {
		el.Call("addEventListener", n, f)
	}
	defer func() {
		for _, n := range names {
			el.Call("removeEventListener", n, f)
		}
		f.Release()
		el.Call("removeAttribute", "src")
		el.Call("load")
	}()
	wait := func(want string) error {
		for {
			select {
			case got := <-events:
				if got == want {
					return nil
				}
				if got == "error" {
					return errNoStill
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	el.Set("src", src)
	el.Call("load")
	if err := wait("loadeddata"); err != nil {
		return st, err
	}
	st.W, st.H = el.Get("videoWidth").Int(), el.Get("videoHeight").Int()
	if d := el.Get("duration").Float(); d > 0 && !math.IsInf(d, 0) {
		st.Dur = secs(d)
		el.Set("currentTime", min(1, d/4)) // the first picture is often black
		if err := wait("seeked"); err != nil {
			return st, err
		}
	}
	if st.W < 1 || st.H < 1 {
		return st, errNoStill
	}
	k := min(1, stillSide/float64(max(st.W, st.H)))
	cv := doc.Call("createElement", "canvas")
	cv.Set("width", max(1, int(float64(st.W)*k)))
	cv.Set("height", max(1, int(float64(st.H)*k)))
	cv.Call("getContext", "2d").Call("drawImage", el, 0, 0, cv.Get("width"), cv.Get("height"))
	_, b64, _ := strings.Cut(cv.Call("toDataURL", "image/png").String(), ",")
	st.Image, err = base64.StdEncoding.DecodeString(b64)
	return st, err
}

// dropInput takes files dropped on the page: mygo tells of drops in native
// windows only. Without it the browser would open the file in place of koto.
func dropInput(app func() *shell.App, post func(func())) {
	doc := js.Global().Get("document")
	on := func(name string, fn func(ev js.Value)) {
		doc.Call("addEventListener", name, js.FuncOf(func(_ js.Value, a []js.Value) any {
			dt := a[0].Get("dataTransfer")
			if dt.Truthy() && dt.Get("types").Call("includes", "Files").Bool() {
				a[0].Call("preventDefault")
				fn(dt)
			}
			return nil
		}))
	}
	on("dragover", func(dt js.Value) { dt.Set("dropEffect", "copy") })
	on("drop", func(dt js.Value) {
		files := dt.Get("files")
		if files.Length() == 0 {
			return
		}
		f := pickedFile(files.Index(files.Length() - 1)) // the last wins, as in native windows
		go post(func() {
			if a := app(); a != nil {
				a.AttachPicked(f)
			}
		})
	})
}
