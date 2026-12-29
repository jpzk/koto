//go:build !js

package main

import "koto/clients/mygo/shell"

// newVideo: native builds cannot play videos yet; the chat says so.
func newVideo(link, func(func())) shell.VideoPlayer { return nil }
