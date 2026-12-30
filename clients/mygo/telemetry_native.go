//go:build !js

package main

import (
	"context"
	"runtime"

	"github.com/egoist/mygo"
)

const isApp = true

func platform() string { return runtime.GOOS }

func (l *nativeLink) Report(ctx context.Context, body []byte) (int, bool, error) {
	origin, _ := l.vault.Paired()
	site, _, err := l.vault.Site(origin)
	if err != nil {
		return 0, false, err
	}
	return site.Report(ctx, body)
}

// eventKeep has the events of a crash (telemetry.Keep). They are no secret, but
// the protected store is the one place every platform has, Android too.
type eventKeep struct{}

func (eventKeep) Get(key string) (string, bool) {
	b, err := mygo.Secrets.Service(storeService).Get(key)
	return string(b), err == nil
}

func (eventKeep) Set(key, value string) {
	if value == "" {
		_ = mygo.Secrets.Service(storeService).Delete(key)
		return
	}
	_ = mygo.Secrets.Service(storeService).Set(key, []byte(value))
}
