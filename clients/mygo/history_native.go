//go:build !js

package main

import "koto/clients/mygo/shell"

// newHistory: no address bar natively, the shell's own history does.
func newHistory(func(func()), func(string)) (shell.History, string) { return nil, "" }
