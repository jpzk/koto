//go:build !e2e || !js

package main

import "koto/clients/mygo/shell"

// exposeState publishes the UI state and actions for the e2e driver; only
// in the browser under the e2e build tag (state_e2e.go).
func exposeState(func() *shell.App, func() *shell.Login, *shell.Zoom, func(func())) {}
