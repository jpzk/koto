//go:build !js

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
	"koto/clients/mygo/backend/ws"
)

// newLink is the koto-web the app was paired with, or the mock with -mock.
func newLink() link {
	var args []string
	if len(os.Args) > 1 && runtime.GOOS != "android" && runtime.GOOS != "ios" { // a phone passes none
		args = os.Args[1:]
	}
	l, err := linkFor(args, protected{})
	switch {
	case errors.Is(err, flag.ErrHelp):
		os.Exit(0)
	case err != nil:
		os.Exit(2)
	}
	return l
}

func linkFor(args []string, store ws.Cell) (link, error) {
	fs := flag.NewFlagSet("koto", flag.ContinueOnError)
	fake := fs.Bool("mock", false, "run over made-up data, without a server (development)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		err := fmt.Errorf("unknown argument %q", fs.Arg(0))
		fmt.Fprintln(fs.Output(), err)
		return nil, err
	}
	if *fake {
		return mockLink{}, nil
	}
	return &nativeLink{vault: ws.NewVault(store)}, nil
}

// protected is the platform's credential store (mygo.Secrets): on Android the
// app's private storage, encrypted with a key of the system's keystore.
type protected struct{}

// storeService and storeKey name the one record with the address and both halves of the login.
const storeService, storeKey = "com.kotovm.koto", "login"

func (protected) Get() (string, error) {
	b, err := mygo.Secrets.Service(storeService).Get(storeKey)
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return "", nil
	}
	return string(b), err
}
func (protected) Set(v string) error {
	return mygo.Secrets.Service(storeService).Set(storeKey, []byte(v))
}
func (protected) Remove() error { return mygo.Secrets.Service(storeService).Delete(storeKey) }

// nativeLink talks to the koto-web the app was paired with.
type nativeLink struct {
	vault *ws.Vault
	ended func() // the login is over (OnEnd)

	mu   sync.Mutex
	stop func() // ends the running backend
}

var _ pairer = (*nativeLink)(nil)

func (l *nativeLink) OnEnd(fn func()) { l.ended = fn }

func (l *nativeLink) Server() (string, bool) {
	origin, _ := l.vault.Paired()
	return origin, l.vault.Saved()
}

func (l *nativeLink) Pair(ctx context.Context, origin, code string) error {
	site, _, err := l.vault.Site(origin)
	if err != nil {
		return err
	}
	return site.Login(ctx, code)
}

func (l *nativeLink) LoggedIn(ctx context.Context) (bool, error) {
	origin, login := l.vault.Paired()
	if !login {
		return false, nil
	}
	site, _, err := l.vault.Site(origin)
	if err != nil {
		return false, err
	}
	return site.LoggedIn(ctx)
}

func (l *nativeLink) Login(ctx context.Context, code string) error {
	origin, _ := l.vault.Paired()
	return l.Pair(ctx, origin, code)
}

func (l *nativeLink) Logout(ctx context.Context) error {
	origin, _ := l.vault.Paired()
	site, _, err := l.vault.Site(origin)
	if err == nil {
		err = site.Logout(ctx)
	}
	if err != nil {
		return err
	}
	l.end()
	return nil
}

// end stops the backend and shows the login screen, once per Backend.
func (l *nativeLink) end() {
	l.mu.Lock()
	stop := l.stop
	l.stop = nil
	l.mu.Unlock()
	if stop != nil {
		stop()
		l.ended()
	}
}

func (l *nativeLink) Backend(state func(string)) backend.Backend {
	state("connecting")
	origin, _ := l.vault.Paired()
	site, dial, err := l.vault.Site(origin)
	if err != nil { // Backend follows a login, which has an address
		panic(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.mu.Lock() // end waits: the client may be refused at once
	defer l.mu.Unlock()
	client := ws.New(dial, ws.Options{OnState: func(up bool) {
		if up {
			state("bridge connected")
		} else {
			state("reconnecting")
		}
	}, OnLoggedOut: func() {
		state("logged out")
		l.end()
	}})
	l.stop = func() {
		cancel()
		go client.Close() // it may be the client that says so
	}
	go site.Keep(ctx, ws.KeepEvery, ws.KeepLook, newWake())
	return fileBackend{site: site, Client: client}
}

// mockLink runs over the mock; no login. Only with -mock.
type mockLink struct{}

func (mockLink) LoggedIn(context.Context) (bool, error) { return true, nil }
func (mockLink) Login(context.Context, string) error    { return nil }
func (mockLink) Logout(context.Context) error           { return nil }
func (mockLink) Backend(state func(string)) backend.Backend {
	state("mock backend")
	return mock.New(mock.Options{Delay: 60 * time.Millisecond, StatsEvery: 3 * time.Second})
}
