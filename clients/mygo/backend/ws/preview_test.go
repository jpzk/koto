package ws

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// slowConn sends at most rate bytes a second, each answer delay late.
type slowConn struct {
	net.Conn
	rate  int
	delay time.Duration
	free  time.Time // when the line has sent all it was given
}

func (c *slowConn) Write(p []byte) (n int, err error) {
	for len(p) > 0 && err == nil {
		part := p[:min(len(p), 1400)]
		// A new answer starts after a pause. A sleep that took a little too
		// long is none: the line catches up.
		if now := time.Now(); now.Sub(c.free) > 200*time.Millisecond {
			c.free = now.Add(c.delay)
		}
		c.free = c.free.Add(time.Duration(len(part)) * time.Second / time.Duration(c.rate))
		time.Sleep(time.Until(c.free))
		var k int
		k, err = c.Conn.Write(part)
		n, p = n+k, p[k:]
	}
	return n, err
}

type slowListener struct {
	net.Listener
	kbit  int
	delay time.Duration
}

func (l slowListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &slowConn{Conn: c, rate: l.kbit * 1000 / 8, delay: l.delay}, nil
}

// TestPreviewNetworks notes how long the chat waits for the files of
// $KOTO_PICTURES and for their previews in $KOTO_PREVIEWS (written by
// TestPreviewMeasure in fcguest), on the slow networks of issue 304. The chat
// gives up after 45 s. No pictures, no test.
func TestPreviewNetworks(t *testing.T) {
	origs, previews := os.Getenv("KOTO_PICTURES"), os.Getenv("KOTO_PREVIEWS")
	if origs == "" || previews == "" {
		t.Skip("KOTO_PICTURES and KOTO_PREVIEWS are not set")
	}
	files, _ := filepath.Glob(filepath.Join(origs, "*.*"))
	for _, n := range []struct {
		name  string
		kbit  int
		delay time.Duration
	}{{"wifi 20 Mbit/s", 20000, 10 * time.Millisecond}, {"256 kbit/s", 256, 300 * time.Millisecond}, {"128 kbit/s", 128, 300 * time.Millisecond}} {
		for _, f := range files {
			t.Run(n.name+"/"+filepath.Base(f), func(t *testing.T) {
				t.Parallel()
				small, _ := filepath.Glob(filepath.Join(previews, filepath.Base(f)+".*"))
				if len(small) != 1 {
					t.Fatal("no preview")
				}
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					name, kind := f, "image/"+strings.TrimPrefix(filepath.Ext(f), ".")
					if r.URL.Query().Get("preview") == "1" {
						name, kind = small[0], "image/"+strings.TrimPrefix(filepath.Ext(small[0]), ".")
					}
					b, _ := os.ReadFile(name)
					w.Header().Set("Content-Type", strings.Replace(kind, "jpg", "jpeg", 1))
					w.Write(b)
				}))
				srv.Listener = slowListener{srv.Listener, n.kbit, n.delay}
				srv.Start()
				defer srv.Close()
				site := Site{Fetch: HTTPFetcher(srv.Client()), Base: srv.URL, Secrets: NewSecrets(nil)}
				took := func(preview bool) string {
					ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
					defer cancel()
					read := site.ReadFile
					if preview {
						read = site.ReadPreview
					}
					t0 := time.Now()
					if _, err := read(ctx, "g", "p"); err != nil {
						return "gave up"
					}
					return time.Since(t0).Round(100 * time.Millisecond).String()
				}
				b, a := took(false), took(true)
				if a == "gave up" {
					t.Error("the preview did not come")
				}
				t.Logf("original %s, preview %s", b, a)
			})
		}
	}
}
