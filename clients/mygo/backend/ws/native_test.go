//go:build !js

package ws

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// A server that takes the connection and never answers the upgrade costs one
// attempt. The limit is not for the socket that the next one opens.
func TestNativeDialSilentServer(t *testing.T) {
	defer func(d time.Duration) { dialWait = d }(dialWait)
	dialWait = 300 * time.Millisecond
	var tries atomic.Int32
	quit := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/file", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }) // logged in
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) == 1 {
			<-quit
			return
		}
		websocket.Handler(func(c *websocket.Conn) {
			var s string // the secret, then an echo
			websocket.Message.Receive(c, &s)
			websocket.Message.Send(c, `{"t":"ready"}`)
			for websocket.Message.Receive(c, &s) == nil {
				websocket.Message.Send(c, s)
			}
		}).ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer close(quit)

	_, dial, err := NewVault(&memCell{}).Site(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := dial(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("silent server: %v, own limit %v; want an error within the dial's limit", err, ctx.Err())
	}
	conn, err := dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(2 * dialWait)
	if err := conn.Write([]byte("still here")); err != nil {
		t.Fatal(err)
	}
	if b, err := conn.Read(); err != nil || string(b) != "still here" {
		t.Errorf("after the limit: %q, %v", b, err)
	}
}
