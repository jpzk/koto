//go:build !e2e

package main

import "koto/clients/mygo/shell"

// exposeState publishes the UI state for the e2e driver; only under the
// e2e build tag.
func exposeState(*shell.App) {}
