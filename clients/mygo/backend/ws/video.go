package ws

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
)

// maxVideoAnswer bounds what is read of the bridge's answers about a video.
const maxVideoAnswer = 4 << 10

// VideoURL is an address that a video element can play: GET /video with a
// ticket. An element cannot send the login secret, so the page proves it here,
// and the bridge gives a ticket for this one video. It lasts minutes and not
// over a bridge restart; after that the address answers 401 and a new one is
// needed. Without an address, status is the bridge's answer, 0 for none.
func (s Site) VideoURL(ctx context.Context, group, path string) (src string, status int, err error) {
	body, _ := json.Marshal(map[string]string{"group": group, "path": path})
	resp, err := s.do(ctx, Request{Method: "POST", ContentType: "application/json", Body: body}, "/video/ticket", s.Secrets.Load())
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != statusOK {
		return "", resp.StatusCode, errors.New("video: no ticket")
	}
	var a struct {
		Ticket string `json:"ticket"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxVideoAnswer)).Decode(&a) != nil || a.Ticket == "" {
		return "", resp.StatusCode, errors.New("video: the bridge sent no ticket")
	}
	q := url.Values{"group": {group}, "path": {path}, "ticket": {a.Ticket}}
	return s.url("/video?" + q.Encode()), statusOK, nil
}

// ProbeVideo asks for the first byte of a VideoURL, as the element does,
// without the secret: an element does not say what the server answered. text
// is what the bridge says when it refuses; status 0 is no answer.
func (s Site) ProbeVideo(ctx context.Context, src string) (status int, text string) {
	resp, err := s.Fetch.Fetch(ctx, Request{Method: "GET", URL: src, Range: "bytes=0-0"})
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxVideoAnswer))
		text = string(b)
	}
	return resp.StatusCode, text
}
