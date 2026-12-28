package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// staticHandler serves the built web client (dist/web):
//   - files are opened through os.Root, so symlinks cannot escape the dir;
//     directories other than "/" (index.html) are 404, there is no listing
//   - explicit MIME types for what the client ships (wasm, webmanifest, js)
//   - content-hashed names (app.<16 hex>.wasm) are immutable for a year;
//     everything else (index.html, sw.js, manifest, icons) is no-cache
//   - gzip (stdlib) for compressible types when the client accepts it,
//     compressed once per file version and kept in memory
type staticHandler struct {
	dir string

	mu sync.Mutex
	gz map[string]gzEntry
}

type gzEntry struct {
	mod  time.Time
	size int64
	data []byte
}

const (
	maxStaticFile = 64 << 20 // refuse to serve (or buffer) anything larger
	minGzip       = 1024
	cacheImmut    = "public, max-age=31536000, immutable"
	cacheRevalid  = "no-cache"
)

var hashedName = regexp.MustCompile(`\.[0-9a-f]{16}\.[a-z0-9]+$`)

var staticTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".wasm":        "application/wasm",
	".webmanifest": "application/manifest+json",
	".json":        "application/json",
	".css":         "text/css; charset=utf-8",
	".png":         "image/png",
	".svg":         "image/svg+xml",
	".ico":         "image/x-icon",
	".txt":         "text/plain; charset=utf-8",
}

func staticType(name string) (ctype string, compressible bool) {
	ext := strings.ToLower(path.Ext(name))
	ctype, ok := staticTypes[ext]
	if !ok {
		ctype = mime.TypeByExtension(ext)
		if ctype == "" {
			ctype = "application/octet-stream"
		}
	}
	switch ext {
	case ".html", ".js", ".wasm", ".webmanifest", ".json", ".css", ".svg", ".txt":
		compressible = true
	}
	return ctype, compressible
}

func newStaticHandler(dir string) *staticHandler {
	return &staticHandler{dir: dir, gz: map[string]gzEntry{}}
}

// acceptsGzip parses Accept-Encoding; "gzip;q=0" is a refusal.
func acceptsGzip(h string) bool {
	for _, part := range strings.Split(h, ",") {
		tok, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		tok = strings.ToLower(strings.TrimSpace(tok))
		if tok != "gzip" && tok != "*" {
			continue
		}
		q := strings.ReplaceAll(strings.ToLower(params), " ", "")
		if q == "q=0" || q == "q=0.0" || q == "q=0.00" || q == "q=0.000" {
			if tok == "gzip" {
				return false
			}
			continue
		}
		return true
	}
	return false
}

func (s *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := path.Clean("/" + r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/") && name != "/" {
		http.NotFound(w, r)
		return
	}
	if name == "/" {
		name = "/index.html"
	}
	rel := strings.TrimPrefix(name, "/")
	f, err := os.OpenInRoot(s.dir, rel)
	if err != nil { // missing, unreadable or escaping the root: all 404
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if st.Size() > maxStaticFile {
		http.Error(w, "file too large", http.StatusInternalServerError)
		return
	}

	ctype, compressible := staticType(rel)
	h := w.Header()
	h.Set("Content-Type", ctype)
	if hashedName.MatchString(rel) {
		h.Set("Cache-Control", cacheImmut)
	} else {
		h.Set("Cache-Control", cacheRevalid)
	}
	if !compressible || st.Size() < minGzip {
		http.ServeContent(w, r, rel, st.ModTime(), f)
		return
	}
	h.Add("Vary", "Accept-Encoding")
	if !acceptsGzip(r.Header.Get("Accept-Encoding")) {
		http.ServeContent(w, r, rel, st.ModTime(), f)
		return
	}
	data, err := s.gzipped(rel, st, f)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.Set("Content-Encoding", "gzip")
	http.ServeContent(w, r, rel, st.ModTime(), bytes.NewReader(data))
}

// sidecar returns a precompressed <rel>.gz written by build-web.sh, if there
// is one no older than rel. On-demand BestCompression of the ~13MB wasm
// takes seconds, and -watch-static reloads every open browser straight into
// that cold path after a deploy; the sidecar makes the first hit as fast as
// a cached one. Anything odd (missing, not regular, too big, older than
// the source) falls back to compressing in memory.
func (s *staticHandler) sidecar(rel string, st fs.FileInfo) ([]byte, bool) {
	f, err := os.OpenInRoot(s.dir, rel+".gz")
	if err != nil {
		return nil, false
	}
	defer f.Close()
	gst, err := f.Stat()
	if err != nil || !gst.Mode().IsRegular() || gst.Size() > maxStaticFile || gst.ModTime().Before(st.ModTime()) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStaticFile))
	if err != nil || len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		return nil, false
	}
	return data, true
}

// gzipped returns the compressed bytes, cached per (path, mtime, size).
func (s *staticHandler) gzipped(rel string, st fs.FileInfo, f io.Reader) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.gz[rel]; ok && e.mod.Equal(st.ModTime()) && e.size == st.Size() {
		return e.data, nil
	}
	if data, ok := s.sidecar(rel, st); ok {
		s.gz[rel] = gzEntry{mod: st.ModTime(), size: st.Size(), data: data}
		return data, nil
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(zw, io.LimitReader(f, maxStaticFile)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	s.gz[rel] = gzEntry{mod: st.ModTime(), size: st.Size(), data: buf.Bytes()}
	return buf.Bytes(), nil
}
