//go:build !js

package main

import "koto/clients/mygo/shell"

// newMicrophone: native builds have none yet, the send button only sends.
func newMicrophone() shell.Microphone { return nil }
