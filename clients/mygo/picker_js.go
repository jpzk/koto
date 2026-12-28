//go:build js

package main

import (
	"syscall/js"

	"koto/clients/mygo/shell"
)

// pickImage is the paperclip in the browser: a hidden <input type=file>
// limited to the allowed image types. The size cap is checked on the
// File before its bytes are read.
func pickImage(done func(name string, data []byte, err error)) { pickFile(false, done) }

// pickCamera opens the device camera straight away (capture=environment, the
// back camera); a browser without one falls back to its file dialog. The
// photo goes through the same size and type checks as a picked file.
func pickCamera(done func(name string, data []byte, err error)) { pickFile(true, done) }

func pickFile(camera bool, done func(name string, data []byte, err error)) {
	doc := js.Global().Get("document")
	in := doc.Call("createElement", "input")
	in.Set("type", "file")
	in.Set("accept", "image/png,image/jpeg,image/gif,image/webp")
	if camera {
		// a camera shot is a jpeg; "image/*" is what makes phones offer it
		in.Set("accept", "image/*")
		in.Set("capture", "environment")
	}
	var onChange js.Func
	onChange = js.FuncOf(func(js.Value, []js.Value) any {
		onChange.Release()
		files := in.Get("files")
		if files.Length() == 0 {
			return nil
		}
		f := files.Index(0)
		name := f.Get("name").String()
		if f.Get("size").Int() > shell.MaxImageBytes {
			done(name, nil, errTooBig)
			return nil
		}
		var then, fail js.Func
		release := func() { then.Release(); fail.Release() }
		then = js.FuncOf(func(_ js.Value, args []js.Value) any {
			release()
			buf := js.Global().Get("Uint8Array").New(args[0])
			b := make([]byte, buf.Length())
			js.CopyBytesToGo(b, buf)
			done(name, b, nil)
			return nil
		})
		fail = js.FuncOf(func(_ js.Value, args []js.Value) any {
			release()
			done(name, nil, errReadFailed)
			return nil
		})
		f.Call("arrayBuffer").Call("then", then, fail)
		return nil
	})
	in.Call("addEventListener", "change", onChange)
	in.Call("click")
}
