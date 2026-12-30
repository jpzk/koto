//go:build js

package ws

import (
	"context"
	"errors"
	"io"
	"syscall/js"

	"koto/clients/mygo/backend"
)

// BlobReader reads a browser's File piece by piece. Not on the event loop.
type BlobReader struct{ Blob js.Value }

func (r BlobReader) ReadAt(p []byte, off int64) (int, error) {
	buf, err := await(context.Background(), r.Blob.Call("slice", off, off+int64(len(p))).Call("arrayBuffer"))
	if err != nil {
		return 0, err
	}
	n := js.CopyBytesToGo(p, js.Global().Get("Uint8Array").New(buf))
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

const zeroBlock = 1 << 20

// VideoBlob is the cleaned video as a Blob: slices of the picked file, which
// stay on the disk, between the bytes that overwrite it.
func VideoBlob(v backend.Video) (js.Value, error) {
	src, ok := v.Source().(BlobReader)
	if !ok {
		return js.Value{}, errors.New("the video is not from this page")
	}
	blob, array := js.Global().Get("Blob"), js.Global().Get("Uint8Array")
	list := js.Global().Get("Array").New()
	var zeros js.Value
	for _, p := range v.Parts() {
		switch {
		case p.Data != nil:
			u := array.New(len(p.Data))
			js.CopyBytesToJS(u, p.Data)
			list.Call("push", u)
		case p.Off >= 0:
			list.Call("push", src.Blob.Call("slice", p.Off, p.Off+p.Len))
		default:
			if zeros.IsUndefined() {
				one := js.Global().Get("Array").New()
				one.Call("push", array.New(zeroBlock))
				zeros = blob.New(one)
			}
			for left := p.Len; left > 0; left -= zeroBlock {
				list.Call("push", zeros.Call("slice", 0, min(left, zeroBlock)))
			}
		}
	}
	opt := js.Global().Get("Object").New()
	opt.Set("type", v.Mime())
	b := blob.New(list, opt)
	if int64(b.Get("size").Float()) != v.Size() {
		return js.Value{}, errors.New("the picked file has changed")
	}
	return b, nil
}

// BrowserUpload is an XMLHttpRequest: the one way a browser tells how much of
// a body has gone.
var BrowserUpload Uploader = browserUpload{}

type browserUpload struct{}

func (browserUpload) Upload(ctx context.Context, url, secret string, head []byte, v backend.Video, sent func(int64)) (int, string, error) {
	blob, err := VideoBlob(v)
	if err != nil {
		return 0, "", err
	}
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	form := js.Global().Get("FormData").New()
	form.Call("append", "head", string(head))
	form.Call("append", "video", blob, "video") // not the picked file's name
	x := js.Global().Get("XMLHttpRequest").New()
	done := make(chan struct{})
	end := js.FuncOf(func(js.Value, []js.Value) any { close(done); return nil })
	defer end.Release()
	gone := int64(0)
	progress := js.FuncOf(func(_ js.Value, a []js.Value) any {
		n := int64(a[0].Get("loaded").Float())
		gone = min(n, v.Size())
		go sent(min(n, v.Size()))
		return nil
	})
	defer progress.Release()
	x.Get("upload").Call("addEventListener", "progress", progress)
	x.Call("addEventListener", "loadend", end)
	x.Call("open", "POST", url)
	if secret != "" {
		x.Call("setRequestHeader", secretHeader, secret)
	}
	x.Call("send", form)
	select {
	case <-done:
	case <-ctx.Done():
		x.Call("abort")
		<-done
	}
	code := x.Get("status").Int()
	if code == 0 {
		if err := ctx.Err(); err != nil {
			return 0, "", err
		}
		if gone == v.Size() {
			return 0, "", errors.New("the connection broke at the end; look at the chat before you send the video again")
		}
		return 0, "", errors.New("the connection broke during the upload; nothing was sent")
	}
	return code, x.Get("responseText").String(), nil
}
