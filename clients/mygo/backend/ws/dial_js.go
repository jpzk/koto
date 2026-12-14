//go:build js

package ws

import (
	"context"
	"errors"
	"sync"
	"syscall/js"
)

// BrowserDialer dials url with the browser's WebSocket. The page's
// cookies (koto_web, HttpOnly) go along automatically on same origin.
func BrowserDialer(url string) Dialer {
	return func(ctx context.Context) (Conn, error) {
		b := &browserConn{in: make(chan []byte, 64), closed: make(chan struct{})}
		open := make(chan struct{})
		var openOnce sync.Once
		sock := js.Global().Get("WebSocket").New(url)
		b.sock = sock
		b.funcs = []js.Func{
			js.FuncOf(func(js.Value, []js.Value) any { openOnce.Do(func() { close(open) }); return nil }),
			js.FuncOf(func(_ js.Value, args []js.Value) any {
				if d := args[0].Get("data"); d.Type() == js.TypeString {
					b.deliver([]byte(d.String()))
				}
				return nil
			}),
			js.FuncOf(func(js.Value, []js.Value) any { b.shut(); return nil }),
		}
		sock.Set("onopen", b.funcs[0])
		sock.Set("onmessage", b.funcs[1])
		sock.Set("onclose", b.funcs[2])
		select {
		case <-open:
			return b, nil
		case <-b.closed:
			b.release()
			return nil, errors.New("ws: connect failed")
		case <-ctx.Done():
			_ = b.Close()
			return nil, ctx.Err()
		}
	}
}

type browserConn struct {
	sock   js.Value
	funcs  []js.Func
	in     chan []byte
	mu     sync.Mutex
	queue  [][]byte
	closed chan struct{}
	once   sync.Once
	rel    sync.Once
}

// deliver runs on the JS event loop; it must not block, so frames queue.
func (b *browserConn) deliver(p []byte) {
	b.mu.Lock()
	b.queue = append(b.queue, p)
	b.mu.Unlock()
	select {
	case b.in <- nil:
	default:
	}
}

func (b *browserConn) shut() { b.once.Do(func() { close(b.closed) }) }

func (b *browserConn) release() {
	b.rel.Do(func() {
		for _, k := range []string{"onopen", "onmessage", "onclose"} {
			b.sock.Set(k, js.Null())
		}
		for _, f := range b.funcs {
			f.Release()
		}
	})
}

func (b *browserConn) Read() ([]byte, error) {
	for {
		b.mu.Lock()
		if len(b.queue) > 0 {
			p := b.queue[0]
			b.queue = b.queue[1:]
			b.mu.Unlock()
			return p, nil
		}
		b.mu.Unlock()
		select {
		case <-b.in:
		case <-b.closed:
			b.release()
			return nil, errors.New("ws: closed")
		}
	}
}

func (b *browserConn) Write(p []byte) error {
	select {
	case <-b.closed:
		return errors.New("ws: closed")
	default:
	}
	b.sock.Call("send", string(p))
	return nil
}

func (b *browserConn) Close() error {
	b.sock.Call("close")
	b.shut()
	return nil
}
