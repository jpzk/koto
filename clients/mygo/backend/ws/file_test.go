package ws

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"koto/clients/mygo/backend"
)

func TestReadFile(t *testing.T) {
	big := bytes.Repeat([]byte("x"), backend.MaxFile+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/file" || q.Get("group") != "g1" {
			http.Error(w, "bad", 400)
			return
		}
		switch q.Get("path") {
		case "notes/x.md":
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.Write([]byte("# hi"))
		case "a b/shot.png":
			w.Header().Set("Content-Type", "image/png")
			if q.Get("preview") == "1" {
				w.Write([]byte("small PNG"))
				return
			}
			w.Write([]byte("PNG"))
		case "evil.html":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<script>"))
		case "big.txt":
			w.Header().Set("Content-Type", "text/plain")
			w.Write(big)
		case "old.txt":
			http.Error(w, "no ReadFile", http.StatusNotImplemented)
		case "down.png":
			http.Error(w, "vm stopped", http.StatusServiceUnavailable)
		case "large.png":
			http.Error(w, "large", http.StatusRequestEntityTooLarge)
		case "type.png":
			http.Error(w, "type", http.StatusUnsupportedMediaType)
		case "px.png":
			http.Error(w, "pixels", http.StatusUnprocessableEntity)
		case "nope.txt":
			http.NotFound(w, r)
		default:
			http.Error(w, "no", 401)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	site := Site{Fetch: HTTPFetcher(srv.Client()), Base: srv.URL, Secrets: NewSecrets(nil)}
	f, err := site.ReadFile(ctx, "g1", "notes/x.md")
	if err != nil || f.Mime != "text/markdown" || string(f.Data) != "# hi" {
		t.Fatalf("md: %+v %v", f, err)
	}
	for want, read := range map[string]func(context.Context, string, string) (backend.File, error){"PNG": site.ReadFile, "small PNG": site.ReadPreview} {
		if f, err := read(ctx, "g1", "a b/shot.png"); err != nil || string(f.Data) != want {
			t.Fatalf("%s: %q %v", want, f.Data, err)
		}
	}
	// The path is query-escaped.
	if f, err := site.ReadFile(ctx, "g1", "a b/shot.png"); err != nil || f.Mime != "image/png" {
		t.Fatalf("png: %+v %v", f, err)
	}
	if _, err := site.ReadFile(ctx, "g1", "nope.txt"); !errors.Is(err, backend.ErrFileNotFound) {
		t.Errorf("404: %v, want ErrFileNotFound", err)
	}
	if _, err := site.ReadFile(ctx, "g1", "old.txt"); !errors.Is(err, backend.ErrFileUnavailable) {
		t.Errorf("501: %v, want ErrFileUnavailable", err)
	}
	for p, want := range map[string]error{"down.png": backend.ErrVMStopped, "large.png": backend.ErrFileTooLarge, "big.txt": backend.ErrFileTooLarge,
		"type.png": backend.ErrFileType, "evil.html": backend.ErrFileType, "px.png": backend.ErrFilePixels} {
		if _, err := site.ReadFile(ctx, "g1", p); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", p, err, want)
		}
	}
	for _, p := range []string{"evil.html", "big.txt", "down.png", "other"} {
		if _, err := site.ReadFile(ctx, "g1", p); err == nil || errors.Is(err, backend.ErrFileUnavailable) {
			t.Errorf("%s: err %v, want a refusal", p, err)
		}
	}
}
