//go:build !js

package main

import "koto/clients/mygo/voice"

func newVoiceCoder() voice.Coder { return nil } // no microphone either
