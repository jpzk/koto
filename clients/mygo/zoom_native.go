//go:build !js

package main

import "koto/clients/mygo/shell"

// newStore: native builds keep the zoom in memory.
func newStore() shell.Store { return shell.MemStore{} }

// zoomInput: native windows hand ctrl/cmd + - 0 and pinches to the view as
// they are (shell.Zoom.Frame, shell.Zoom.Input).
func zoomInput(*shell.Zoom, func(float32), func(func())) {}
