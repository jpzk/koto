//go:build !js

package main

import "koto/clients/mygo/shell"

// newCamera: native builds cannot scan yet, the login screen has the fields.
func newCamera() shell.Camera { return nil }

func pageOrigin() string { return "" }

func visit(string) {}
