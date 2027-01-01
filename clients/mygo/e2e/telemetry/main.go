//go:build !js

// Command telemetry is the client of daemon/client_telemetry_e2e_test.go: the
// app over its native link to a real koto-web, without a window. It does what a
// user does, with texts and names no telemetry may have.
//
//	telemetry use <origin> <store>    logs in with $CODE, uses the app, crashes
//	telemetry again <origin> <store>  the next start, which tells of the crash
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/shell"
	"koto/clients/mygo/telemetry"
)

// files keeps the login and the events in one directory.
type files string

func (f files) Get(k string) (string, bool) {
	b, err := os.ReadFile(string(f) + "/" + k)
	return string(b), err == nil
}

func (f files) Set(k, v string) {
	if err := os.WriteFile(string(f)+"/"+k, []byte(v), 0o600); err != nil {
		log.Fatal(err)
	}
}

type cell struct{ files }

func (c cell) Get() (string, error) { v, _ := c.files.Get("login"); return v, nil }
func (c cell) Set(v string) error   { c.files.Set("login", v); return nil }
func (c cell) Remove() error        { c.files.Set("login", ""); return nil }

type fileBackend struct {
	*ws.Client
	site ws.Site
	came *atomic.Int32 // messages the app has taken
}

// Subscribe counts the messages on their way to the app.
func (f fileBackend) Subscribe(ctx context.Context, group, session string) (<-chan backend.Event, error) {
	in, err := f.Client.Subscribe(ctx, group, session)
	if err != nil {
		return nil, err
	}
	out := make(chan backend.Event)
	go func() {
		defer close(out)
		for ev := range in {
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
			if ev.T == backend.EvMsg {
				f.came.Add(1)
			}
			for _, e := range ev.Events {
				if e.T == backend.EvMsg {
					f.came.Add(1)
				}
			}
		}
	}()
	return out, nil
}

func (f fileBackend) ReadFile(ctx context.Context, group, path string) (backend.File, error) {
	return f.site.ReadFile(ctx, group, path)
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 4 {
		log.Fatal("usage: telemetry use|again <origin> <store>")
	}
	began := time.Now()
	ctx := context.Background()
	store := files(os.Args[3])
	site, dial, err := ws.NewVault(cell{store}).Site(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	tel := telemetry.New(telemetry.Options{App: true, Platform: telemetry.Platform("android"), Version: "1.19.1", Send: site.Report, Keep: store})
	defer tel.Catch()
	if os.Args[1] == "again" {
		tel.Flush(ctx)
		return
	}
	if err := site.Login(ctx, os.Getenv("CODE")); err != nil {
		log.Fatal(err)
	}

	queue := make(chan func(), 1024)
	client := ws.New(dial, ws.Options{})
	defer client.Close()
	var came atomic.Int32
	app := shell.New(fileBackend{client, site, &came}, func(fn func()) { queue <- fn })
	app.SetTelemetry(tel, began)
	var boom map[string]int
	crash := false
	tt := ui.NewTester(func(c *ui.Context) {
		defer tel.Catch()
		app.View(c)
		if crash {
			boom[os.Getenv("PROMPT")] = 1
		}
	}, 1100, 720)
	// draw runs the app until ok, for at most a while.
	draw := func(what string, ok func() bool) {
		for end := time.Now().Add(time.Minute); !ok(); {
			if time.Now().After(end) {
				log.Fatalf("no %s; the screen has %q", what, tt.Texts())
			}
			select {
			case fn := <-queue:
				fn()
			case <-time.After(20 * time.Millisecond):
			}
			tt.Frame()
		}
	}
	app.Start(ctx)
	draw("sessions", func() bool { return len(app.Sessions()) >= 2 })
	var mine []shell.Ref // the two sessions of the test's group
	for _, ref := range app.Sessions() {
		if ref.Group == "tg" {
			mine = append(mine, ref)
		}
	}
	if len(mine) != 2 {
		log.Fatalf("sessions: %v", app.Sessions())
	}
	for _, ref := range mine {
		app.Select(ref)
		tt.Frame()
		app.SetDraft(os.Getenv("PROMPT"))
		tt.Frame()
		app.Submit()
		draw("answer", func() bool { return tt.HasText(os.Getenv("ANSWER")) })
	}
	came.Store(0)
	app.Select(mine[0]) // shown before: a switch
	tt.Frame()
	// Its old text is on the screen at once; the switch ends when the daemon has
	// sent it again. With the second message taken, the first is in the queue.
	draw("messages again", func() bool { return came.Load() >= 2 && tt.HasText(os.Getenv("ANSWER")) })
	app.OpenPath(os.Getenv("FILE")) // there is no such file, and no VM
	draw("failure of the file", func() bool { return app.ViewerState() != "loading" })
	for range 5 {
		tt.Frame()
	}
	tel.Flush(ctx)
	if b, _ := json.Marshal(app.ViewerState()); !tel.Counting() {
		log.Fatalf("metrics are off (viewer %s)", b)
	}
	log.Print("used")
	crash = true
	tt.Frame()
	log.Fatal("no crash")
}
