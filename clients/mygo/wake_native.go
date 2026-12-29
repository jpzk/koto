//go:build !js

package main

// newWake: natively nothing asks a bridge.
func newWake() <-chan struct{} { return nil }
