//go:build !js

package main

import "koto/clients/mygo/shell"

// newCamera: native builds have no camera, and no login either.
func newCamera() shell.Camera { return nil }

func pageOrigin() string { return "" }

func visit(string) {}
