package ws

import (
	"context"
	"io"
	"strconv"
)

// The bridge's plain HTTP endpoints (/auth, /logout, /file) go through a
// Fetcher instead of net/http, so the wasm build can use the browser's
// fetch and not link net/http, crypto/tls and x509 (~4 MB of code).
// Native builds and tests wrap an *http.Client (HTTPFetcher).

// Request is one bridge call: a method, an absolute URL, the login secret for
// secretHeader, a Range (both "" for none) and an optional body with its
// content type.
type Request struct {
	Method, URL, Secret, Range, ContentType string
	Body                                    []byte
}

// Response is the part of an answer the client reads. ContentLength is
// -1 when unknown. The caller closes Body.
type Response struct {
	StatusCode    int
	ContentType   string
	ContentLength int64
	Body          io.ReadCloser
}

// secretHeader carries Request.Secret.
const secretHeader = "X-Koto-Secret"

// Fetcher performs Requests.
type Fetcher interface {
	Fetch(ctx context.Context, r Request) (*Response, error)
}

// HTTP status codes the client tells apart (net/http's values).
const (
	statusOK                    = 200
	statusNoContent             = 204
	statusBadRequest            = 400
	statusUnauthorized          = 401
	statusForbidden             = 403
	statusNotFound              = 404
	statusRequestEntityTooLarge = 413
	statusUnsupportedMediaType  = 415
	statusUnprocessableEntity   = 422
	statusTooManyRequests       = 429
	statusNotImplemented        = 501
	statusServiceUnavailable    = 503
)

// status renders a code for error messages ("502").
func status(code int) string { return strconv.Itoa(code) }
