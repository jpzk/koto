package main

import (
	"context"
	"time"

	"koto/clients/mygo/telemetry"
)

// version of the build, "1.19.1" for a release (build-web.sh sets it).
var version = "dev"

// began is when the client started, zero once that has been measured.
var began = time.Now()

// reporter is a link with a koto-web to report to (package telemetry); the mock
// has none. An app over another transport brings its own.
type reporter interface {
	// Report posts one batch: the HTTP status, and whether metrics are wanted.
	Report(ctx context.Context, body []byte) (status int, metrics bool, err error)
}

// newTelemetry is the client's collector, nil for a link that reports nowhere.
func newTelemetry(l link) *telemetry.Collector {
	r, ok := l.(reporter)
	if m, is := l.(interface{ Mock() bool }); !ok || is && m.Mock() {
		return nil
	}
	return telemetry.New(telemetry.Options{App: isApp, Platform: telemetry.Platform(platform()), Version: version, Send: r.Report, Keep: eventKeep{}})
}
