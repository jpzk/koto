//go:build js

package ws

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"syscall/js"
)

// BrowserFetch is the browser's fetch(). Same-origin requests carry the
// HttpOnly koto_web cookie (credentials "same-origin", fetch's default).
var BrowserFetch Fetcher = browserFetch{}

type browserFetch struct{}

// await blocks on a JS promise. Must not run on the JS event loop
// goroutine (callers are UI goroutines started with go, as with net/http).
func await(ctx context.Context, p js.Value) (js.Value, error) {
	type res struct {
		v   js.Value
		err error
	}
	ch := make(chan res, 1)
	ok := js.FuncOf(func(_ js.Value, a []js.Value) any { ch <- res{v: a[0]}; return nil })
	bad := js.FuncOf(func(_ js.Value, a []js.Value) any {
		msg := "fetch failed"
		if len(a) > 0 && a[0].Truthy() {
			msg = a[0].Call("toString").String()
		}
		ch <- res{err: errors.New(msg)}
		return nil
	})
	defer ok.Release()
	defer bad.Release()
	p.Call("then", ok, bad)
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		// The AbortController rejects the promise too; take that
		// settlement so the funcs are not released under it.
		r := <-ch
		if r.err == nil {
			return r.v, nil
		}
		return js.Value{}, ctx.Err()
	}
}

func (browserFetch) Fetch(ctx context.Context, r Request) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ac := js.Global().Get("AbortController").New()
	stop := context.AfterFunc(ctx, func() { ac.Call("abort") })
	defer stop()
	init := js.Global().Get("Object").New()
	init.Set("method", r.Method)
	init.Set("credentials", "same-origin")
	init.Set("signal", ac.Get("signal"))
	h := js.Global().Get("Object").New()
	if r.Secret != "" {
		h.Set(secretHeader, r.Secret)
	}
	if r.Range != "" {
		h.Set("Range", r.Range)
	}
	if r.ContentType != "" {
		h.Set("Content-Type", r.ContentType)
	}
	init.Set("headers", h)
	if r.Body != nil {
		u := js.Global().Get("Uint8Array").New(len(r.Body))
		js.CopyBytesToJS(u, r.Body)
		init.Set("body", u)
	}
	resp, err := await(ctx, js.Global().Call("fetch", r.URL, init))
	if err != nil {
		return nil, err
	}
	hdr := resp.Get("headers")
	out := &Response{StatusCode: resp.Get("status").Int(), ContentLength: -1}
	if ct := hdr.Call("get", "Content-Type"); ct.Type() == js.TypeString {
		out.ContentType = ct.String()
	}
	if cl := hdr.Call("get", "Content-Length"); cl.Type() == js.TypeString {
		if n, err := strconv.ParseInt(cl.String(), 10, 64); err == nil {
			out.ContentLength = n
		}
	}
	buf, err := await(ctx, resp.Call("arrayBuffer"))
	if err != nil {
		return nil, err
	}
	u := js.Global().Get("Uint8Array").New(buf)
	data := make([]byte, u.Get("length").Int())
	js.CopyBytesToGo(data, u)
	out.Body = io.NopCloser(bytes.NewReader(data))
	return out, nil
}
