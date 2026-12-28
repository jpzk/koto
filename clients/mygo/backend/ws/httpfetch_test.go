package ws

import (
	"bytes"
	"context"
	"io"
	"net/http"
)

// HTTPFetcher adapts an *http.Client (tests, native tools).
func HTTPFetcher(hc *http.Client) Fetcher { return httpFetcher{hc} }

type httpFetcher struct{ hc *http.Client }

func (f httpFetcher) Fetch(ctx context.Context, r Request) (*Response, error) {
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, body)
	if err != nil {
		return nil, err
	}
	if r.ContentType != "" {
		req.Header.Set("Content-Type", r.ContentType)
	}
	if r.Secret != "" {
		req.Header.Set(secretHeader, r.Secret)
	}
	if r.Range != "" {
		req.Header.Set("Range", r.Range)
	}
	resp, err := f.hc.Do(req)
	if err != nil {
		return nil, err
	}
	return &Response{StatusCode: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"),
		ContentLength: resp.ContentLength, Body: resp.Body}, nil
}
