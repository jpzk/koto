//go:build !js

package ws

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

// front is a proxy before a bridge, which answers status itself unless 0.
func front(t *testing.T, br *browser) (status *atomic.Int32) {
	status = &atomic.Int32{}
	u, _ := url.Parse(br.b.srv.URL)
	to := httputil.NewSingleHostReverseProxy(u)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch n := int(status.Load()); n {
		case 0:
			to.ServeHTTP(w, r)
		case -1: // hangs
			<-r.Context().Done()
		default:
			http.Error(w, "away", n)
		}
	}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	br.b.srv.URL = srv.URL
	return status
}

// koto-web restarts behind its proxy, or the network hangs: the secret stays
// and the running app goes on by itself.
func TestErrorsAreNoLogout(t *testing.T) {
	b := newAuthBridge(t)
	br := newBrowser(t, b)
	status := front(t, br)
	s := br.load()
	br.login(s)
	// Short only here, for the one that hangs: a real answer may take longer on a
	// loaded machine, and the checks before and after want one.
	wait := probeWait
	defer func() { probeWait = wait }()
	probeWait = 100 * time.Millisecond
	for _, n := range []int32{500, 502, 503, 504, 200, 302, 403, 404, 429, -1} {
		status.Store(n)
		start := time.Now()
		if in, err := s.LoggedIn(context.Background()); err == nil || in {
			t.Errorf("%d: logged in %v, %v; want an error", n, in, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%d held it %v", n, d)
		}
	}
	probeWait = wait
	status.Store(502)
	c, out := br.open(s)
	time.Sleep(200 * time.Millisecond)
	if len(out) != 0 || br.cell.v == "" {
		t.Fatalf("%d logout cues, stored %q", len(out), br.cell.v)
	}
	status.Store(0)
	br.works(c)
	br.loggedIn(br.load(), true)
}

// The open app asks now and then, as only that renews the cookie.
func TestKeepAsks(t *testing.T) {
	b := newAuthBridge(t)
	br := newBrowser(t, b)
	s := br.load()
	br.login(s)
	asked := func() (n int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, u := range b.seen {
			if u == "/file" {
				n++
			}
		}
		return n
	}
	was := asked()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	go func() { s.Keep(ctx, time.Hour, time.Millisecond, wake); close(done) }()
	wake <- struct{}{}
	time.Sleep(50 * time.Millisecond)
	if n := asked() - was; n != 0 {
		t.Errorf("asked %d times within the hour", n)
	}
	cancel()
	<-done
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	go s.Keep(ctx, 10*time.Millisecond, time.Hour, wake) // only wake looks
	time.Sleep(20 * time.Millisecond)
	wake <- struct{}{}
	for i := 0; i < 200 && asked() == was; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if n := asked() - was; n != 1 {
		t.Errorf("asked %d times on wake, want 1", n)
	}
}
