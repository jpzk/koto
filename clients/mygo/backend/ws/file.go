package ws

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"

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
func (s Site) ReadFile(ctx context.Context, group, path string) (backend.File, error) {
	return s.read(ctx, url.Values{"group": {group}, "path": {path}})
}

// ReadPreview is ReadFile for the chat: a large picture may come smaller.
func (s Site) ReadPreview(ctx context.Context, group, path string) (backend.File, error) {
	return s.read(ctx, url.Values{"group": {group}, "path": {path}, "preview": {"1"}})
}

func (s Site) read(ctx context.Context, q url.Values) (backend.File, error) {
	resp, err := s.do(ctx, Request{Method: "GET"}, "/file?"+q.Encode(), s.Secrets.Load())
	if err != nil {
		return backend.File{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case statusOK:
	case statusNotFound:
		return backend.File{}, backend.ErrFileNotFound
	case statusNotImplemented:
		return backend.File{}, backend.ErrFileUnavailable
	case statusUnauthorized:
		return backend.File{}, errors.New("session expired, reload and log in again")
	case statusForbidden:
		return backend.File{}, errors.New("reading this file is not allowed")
	case statusBadRequest:
		return backend.File{}, errors.New("not a readable workspace path")
	case statusTooManyRequests:
		return backend.File{}, errors.New("too many files are being read, try again")
	case statusServiceUnavailable:
		return backend.File{}, backend.ErrVMStopped
	case statusRequestEntityTooLarge:
		return backend.File{}, backend.ErrFileTooLarge
	case statusUnprocessableEntity:
		return backend.File{}, backend.ErrFilePixels
	case statusUnsupportedMediaType:
		return backend.File{}, backend.ErrFileType
	default:
		return backend.File{}, fmt.Errorf("file: bridge answered %s", status(resp.StatusCode))
	}
	mt, _, err := mime.ParseMediaType(resp.ContentType)
	if err != nil || !fileMimes[mt] {
		return backend.File{}, fmt.Errorf("%w: %q", backend.ErrFileType, resp.ContentType)
	}
	if resp.ContentLength > backend.MaxFile {
		return backend.File{}, backend.ErrFileTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, backend.MaxFile+1))
	if err != nil {
		return backend.File{}, err
	}
	if len(data) > backend.MaxFile {
		return backend.File{}, backend.ErrFileTooLarge
	}
	return backend.File{Data: data, Mime: mt}, nil
}
