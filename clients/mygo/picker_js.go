//go:build js

package main

import (
	"syscall/js"

	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/shell"
)

// pickImage is the paperclip in the browser: a hidden <input type=file>
// limited to the allowed image types. The size cap is checked on the
// File before its bytes are read.
func pickImage(done func(name string, data []byte, err error)) {
	pickFile("image/png,image/jpeg,image/gif,image/webp", false, done)
}

// pickCamera opens the device camera straight away (capture=environment, the
// back camera); a browser without one falls back to its file dialog. The
// photo goes through the same size and type checks as a picked file. A
// camera shot is a jpeg; "image/*" is what makes phones offer it.
func pickCamera(done func(name string, data []byte, err error)) { pickFile("image/*", true, done) }

func pickFile(accept string, camera bool, done func(name string, data []byte, err error)) {
	chooseFile(accept, camera, func(f js.Value) {
		name, size := f.Get("name").String(), f.Get("size").Int()
		if size > shell.MaxImageBytes {
			done(name, nil, errTooBig)
			return
		}
		go func() {
			b := make([]byte, size)
			if n, err := (ws.BlobReader{Blob: f}).ReadAt(b, 0); err != nil || n < size {
				done(name, nil, errReadFailed)
				return
			}
			done(name, b, nil)
		}()
	})
}

// chooseFile opens the browser's file dialog; got has the File, on the event
// loop. Nobody hears of a cancel.
func chooseFile(accept string, camera bool, got func(js.Value)) {
	in := js.Global().Get("document").Call("createElement", "input")
	in.Set("type", "file")
	in.Set("accept", accept)
	if camera {
		in.Set("capture", "environment")
	}
	var onChange js.Func
	onChange = js.FuncOf(func(js.Value, []js.Value) any {
		onChange.Release()
		if files := in.Get("files"); files.Length() > 0 {
			got(files.Index(0))
		}
		return nil
	})
	in.Call("addEventListener", "change", onChange)
	in.Call("click")
}
