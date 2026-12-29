//go:build !js

package main

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/egoist/mygo"

	"koto/clients/mygo/shell"
)

// pickImage is the paperclip natively: the system open dialog.
func pickImage(done func(name string, data []byte, err error)) {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Title:   "Attach image",
			Filters: []mygo.FileFilter{{Name: "Images", Extensions: []string{"png", "jpg", "jpeg", "gif", "webp"}}},
		})
		if err != nil || len(paths) == 0 {
			done("", nil, err)
			return
		}
		if runtime.GOOS == "android" { // a copy the system made, the place it was taken at included
			defer os.Remove(paths[0])
		}
		fi, err := os.Stat(paths[0])
		if err == nil && fi.Size() > shell.MaxImageBytes {
			done(fi.Name(), nil, errTooBig)
			return
		}
		data, err := os.ReadFile(paths[0])
		done(filepath.Base(paths[0]), data, err)
	}()
}

// pickCamera: no camera natively; the paperclip opens the file dialog only.
var pickCamera shell.Picker
