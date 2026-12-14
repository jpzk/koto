package ws

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"koto/clients/mygo/backend"
)

// fileMimes are the types GET /file may serve (contract v0).
var fileMimes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
	"text/plain": true, "text/markdown": true,
}

// ReadFile fetches a guest /workspace file from the bridge's GET /file.
// 404 is backend.ErrFileNotFound, 501 (no ReadFile RPC behind the bridge)
// backend.ErrFileUnavailable. It refuses bodies over backend.MaxFile and
// types outside the contract's list.
func ReadFile(ctx context.Context, hc *http.Client, base, group, path string) (backend.File, error) {
	q := url.Values{"group": {group}, "path": {path}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/file?"+q.Encode(), nil)
	if err != nil {
		return backend.File{}, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return backend.File{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return backend.File{}, backend.ErrFileNotFound
	case http.StatusNotImplemented:
		return backend.File{}, backend.ErrFileUnavailable
	case http.StatusUnauthorized:
		return backend.File{}, errors.New("session expired, reload and log in again")
	case http.StatusForbidden:
		return backend.File{}, errors.New("reading this file is not allowed")
	case http.StatusBadRequest:
		return backend.File{}, errors.New("not a readable workspace path")
	case http.StatusServiceUnavailable:
		return backend.File{}, errors.New("the group's VM is not running")
	case http.StatusRequestEntityTooLarge:
		return backend.File{}, errors.New("file larger than 10 MiB")
	case http.StatusUnsupportedMediaType:
		return backend.File{}, errors.New("file type not viewable")
	default:
		return backend.File{}, fmt.Errorf("file: bridge answered %s", resp.Status)
	}
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !fileMimes[mt] {
		return backend.File{}, fmt.Errorf("file type %q not viewable", resp.Header.Get("Content-Type"))
	}
	if resp.ContentLength > backend.MaxFile {
		return backend.File{}, errors.New("file larger than 10 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, backend.MaxFile+1))
	if err != nil {
		return backend.File{}, err
	}
	if len(data) > backend.MaxFile {
		return backend.File{}, errors.New("file larger than 10 MiB")
	}
	return backend.File{Data: data, Mime: mt}, nil
}
