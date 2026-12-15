//go:build !js

package main

import (
	"context"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// mockLink: native builds run over the mock; no login.
type mockLink struct{}

func newLink() link { return mockLink{} }

func (mockLink) LoggedIn(context.Context) (bool, error) { return true, nil }
func (mockLink) Login(context.Context, string) error    { return nil }
func (mockLink) Logout(context.Context) error           { return nil }
func (mockLink) Backend(func(string)) backend.Backend {
	return mock.New(mock.Options{Delay: 60 * time.Millisecond})
}

// takePairCode: no address bar natively.
func takePairCode() string { return "" }
