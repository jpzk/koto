//go:build !js

package main

// newOpener: natively the window's Context opens addresses.
func newOpener() func(url string, gesture bool) { return nil }
