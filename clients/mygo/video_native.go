//go:build !js

package main

import "koto/clients/mygo/shell"

// newVideo: native builds run over the mock, which has no videos to play.
func newVideo(link, func(func())) shell.VideoPlayer { return nil }
