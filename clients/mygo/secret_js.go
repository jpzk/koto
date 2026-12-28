//go:build js

package main

import (
	"errors"
	"syscall/js"

	"koto/clients/mygo/backend/ws"
)

// secretKey is where localStorage has the login secret (ws.Secrets).
const secretKey = "koto.login.secret"

var _ ws.Cell = secretCell{}

// secretCell is the secret in localStorage. Unlike localStore it keeps no copy:
// another tab may log in or out at any time. The errors carry no value.
type secretCell struct{}

var errStorage = errors.New("the browser blocks localStorage")

// with runs fn on localStorage, which may be missing or throw at any call.
func (secretCell) with(fn func(ls js.Value)) (err error) {
	ls, ok := storage()
	if !ok {
		return errStorage
	}
	defer func() {
		if recover() != nil {
			err = errStorage
		}
	}()
	fn(ls)
	return nil
}

func (c secretCell) Get() (v string, err error) {
	err = c.with(func(ls js.Value) {
		if r := ls.Call("getItem", secretKey); r.Type() == js.TypeString {
			v = r.String()
		}
	})
	return v, err
}

func (c secretCell) Set(v string) error {
	return c.with(func(ls js.Value) { ls.Call("setItem", secretKey, v) })
}

func (c secretCell) Remove() error {
	return c.with(func(ls js.Value) { ls.Call("removeItem", secretKey) })
}
