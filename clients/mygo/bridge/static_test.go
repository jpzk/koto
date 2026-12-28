package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func staticDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	big := bytes.Repeat([]byte("koto wasm payload "), 4096) // compressible, > minGzip
	files := map[string][]byte{
		"index.html":                    append([]byte("<html>ui</html>"), bytes.Repeat([]byte(" "), 2048)...),
		"sw.js":                         bytes.Repeat([]byte("// sw\n"), 400),
		"manifest.webmanifest":          append([]byte(`{"name":"koto"}`), bytes.Repeat([]byte(" "), 2048)...),
		"app.0123456789abcdef.wasm":     big,
		"wasm_exec.fedcba9876543210.js": bytes.Repeat([]byte("// go\n"), 400),
		"icon-192.png":                  bytes.Repeat([]byte{0x89}, 4096),
		"tiny.js":                       []byte("x"),
		"sub/a.txt":                     []byte("a"),
	}
	for n, b := range files {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "leak.txt")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func get(h http.Handler, p, ae string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414"+p, nil)
	if ae != "" {
		r.Header.Set("Accept-Encoding", ae)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestStaticMIMEAndCache(t *testing.T) {
	h := newStaticHandler(staticDir(t))
	cases := []struct{ path, ctype, cache string }{
		{"/", "text/html; charset=utf-8", cacheRevalid},
		{"/index.html", "text/html; charset=utf-8", cacheRevalid},
		{"/sw.js", "text/javascript; charset=utf-8", cacheRevalid},
		{"/manifest.webmanifest", "application/manifest+json", cacheRevalid},
		{"/app.0123456789abcdef.wasm", "application/wasm", cacheImmut},
		{"/wasm_exec.fedcba9876543210.js", "text/javascript; charset=utf-8", cacheImmut},
		{"/icon-192.png", "image/png", cacheRevalid},
	}
	for _, c := range cases {
		w := get(h, c.path, "")
		if w.Code != 200 {
			t.Fatalf("%s: %d", c.path, w.Code)
		}
		if got := w.Header().Get("Content-Type"); got != c.ctype {
			t.Errorf("%s: Content-Type %q want %q", c.path, got, c.ctype)
		}
		if got := w.Header().Get("Cache-Control"); got != c.cache {
			t.Errorf("%s: Cache-Control %q want %q", c.path, got, c.cache)
		}
		if w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: encoded without Accept-Encoding", c.path)
		}
	}
}

func TestStaticGzip(t *testing.T) {
	dir := staticDir(t)
	h := newStaticHandler(dir)
	want, _ := os.ReadFile(filepath.Join(dir, "app.0123456789abcdef.wasm"))
	for i := 0; i < 2; i++ { // second hit comes from the cache
		w := get(h, "/app.0123456789abcdef.wasm", "br, gzip;q=0.8")
		if w.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
			t.Fatalf("headers %v", w.Header())
		}
		if w.Header().Get("Content-Type") != "application/wasm" {
			t.Fatalf("type %q", w.Header().Get("Content-Type"))
		}
		if w.Body.Len() >= len(want) {
			t.Fatalf("not smaller: %d >= %d", w.Body.Len(), len(want))
		}
		zr, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(zr)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("round trip: err %v equal %v", err, bytes.Equal(got, want))
		}
	}
	// refused or absent gzip, png (already compressed), tiny file: identity
	for _, c := range []struct{ path, ae string }{
		{"/app.0123456789abcdef.wasm", "gzip;q=0"},
		{"/app.0123456789abcdef.wasm", "identity"},
		{"/icon-192.png", "gzip"},
		{"/tiny.js", "gzip"},
	} {
		w := get(h, c.path, c.ae)
		if w.Code != 200 || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s %q: %d enc %q", c.path, c.ae, w.Code, w.Header().Get("Content-Encoding"))
		}
	}
	// file changed on disk: cache entry is replaced
	p := filepath.Join(dir, "sw.js")
	if err := os.WriteFile(p, bytes.Repeat([]byte("// v2\n"), 500), 0o644); err != nil {
		t.Fatal(err)
	}
	w := get(h, "/sw.js", "gzip")
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(zr)
	if !bytes.HasPrefix(got, []byte("// v2")) {
		t.Fatalf("stale gzip cache: %q", got[:10])
	}
}

func TestStaticRefusals(t *testing.T) {
	h := newStaticHandler(staticDir(t))
	for _, p := range []string{"/missing.js", "/sub/", "/sub", "/leak.txt", "/../../etc/passwd", "/%2e%2e/secret"} {
		if w := get(h, p, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d want 404", p, w.Code)
		}
	}
	if w := get(h, "/sub/a.txt", ""); w.Code != 200 {
		t.Errorf("nested file: %d", w.Code)
	}
}

func TestStaticThroughServer(t *testing.T) {
	s, _, _ := testServer(t)
	w := do(s.handler(), httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7414/index.html", nil))
	if w.Code != 200 || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != cacheRevalid {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}

func TestAcceptsGzip(t *testing.T) {
	for in, want := range map[string]bool{
		"": false, "gzip": true, "GZIP": true, "br, gzip": true, "gzip;q=0": false,
		"gzip; q=0.0": false, "gzip;q=0.5": true, "*": true, "br": false, "deflate, *;q=0": false,
	} {
		if got := acceptsGzip(in); got != want {
			t.Errorf("%q: %v want %v", in, got, want)
		}
	}
}

// A build-time <name>.gz sidecar is served as-is (no on-demand compression);
// one older than its source is ignored.
func TestStaticGzipSidecar(t *testing.T) {
	dir := staticDir(t)
	src := filepath.Join(dir, "app.0123456789abcdef.wasm")
	var pre bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&pre, gzip.BestSpeed)
	zw.Write([]byte("from sidecar"))
	zw.Close()
	if err := os.WriteFile(src+".gz", pre.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	unzip := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("code %d enc %q", w.Code, w.Header().Get("Content-Encoding"))
		}
		zr, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(zr)
		return string(b)
	}
	if got := unzip(get(newStaticHandler(dir), "/app.0123456789abcdef.wasm", "gzip")); got != "from sidecar" {
		t.Fatalf("sidecar not used: %.20q", got)
	}
	// sidecar older than the source: compress the source instead
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(src+".gz", old, old); err != nil {
		t.Fatal(err)
	}
	if got := unzip(get(newStaticHandler(dir), "/app.0123456789abcdef.wasm", "gzip")); !strings.HasPrefix(got, "koto wasm payload") {
		t.Fatalf("stale sidecar used: %.20q", got)
	}
	// not gzip: ignored
	if err := os.WriteFile(src+".gz", []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := unzip(get(newStaticHandler(dir), "/app.0123456789abcdef.wasm", "gzip")); !strings.HasPrefix(got, "koto wasm payload") {
		t.Fatalf("bogus sidecar used: %.20q", got)
	}
}
