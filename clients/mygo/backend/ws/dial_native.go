//go:build !js

package ws

import (
	"context"
	"net"
	"net/http"

	"golang.org/x/net/websocket"
)

// maxFrame bounds a received frame; the bridge caps client frames at
// 12 MiB and its own frames are far smaller.
const maxFrame = 16 << 20

// NativeDialer dials url (ws:// or wss://) with origin and extra headers,
// e.g. the koto_web cookie. The bridge also wants the login secret before it
// answers: wrap the Dialer in Site.Dial. The app's own dialer is Vault.Site's.
func NativeDialer(url, origin string, header http.Header) Dialer {
	return func(ctx context.Context) (Conn, error) {
		return dialNative(ctx, nil, url, origin, header)
	}
}

func dialNative(ctx context.Context, d *net.Dialer, url, origin string, header http.Header) (Conn, error) {
	cfg, err := websocket.NewConfig(url, origin)
	if err != nil {
		return nil, err
	}
	cfg.Dialer = d
	for k, v := range header {
		cfg.Header[k] = v
	}
	ws, err := cfg.DialContext(ctx)
	if err != nil {
		return nil, err
	}
	ws.MaxPayloadBytes = maxFrame
	return nativeConn{ws}, nil
}

type nativeConn struct{ ws *websocket.Conn }

func (n nativeConn) Read() ([]byte, error) {
	var s string
	err := websocket.Message.Receive(n.ws, &s)
	return []byte(s), err
}

func (n nativeConn) Write(b []byte) error { return websocket.Message.Send(n.ws, string(b)) }
func (n nativeConn) Close() error         { return n.ws.Close() }
