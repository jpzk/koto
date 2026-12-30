//go:build !js

package main

import "koto/clients/mygo/shell"

// newVideoKit: native builds attach pictures only. They need a picker that
// hands out an io.ReaderAt, a still, and a ws.Uploader over net/http.
func newVideoKit() shell.VideoKit { return nil }

// dropInput: native windows tell the app of dropped files themselves.
func dropInput(func() *shell.App, func(func())) {}
