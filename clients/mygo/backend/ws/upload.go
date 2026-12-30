package ws

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"koto/clients/mygo/backend"
)

// Uploader posts a prompt with its video as multipart/form-data, "head" and
// then "video", without holding the video in memory. The browser's is
// BrowserUpload; it is apart from Fetcher because fetch() tells no progress.
type Uploader interface {
	// Upload returns the answer's status and text. sent hears how many bytes
	// of the video have gone. An end of ctx breaks the request off.
	Upload(ctx context.Context, url, secret string, head []byte, v backend.Video, sent func(int64)) (status int, text string, err error)
}

const (
	maxUploadAnswer  = 1 << 10
	statusNotAllowed = 405
)

// SendVideo posts to /upload: first the head alone, which asks whether koto
// would take the video, as a refusal in the middle of an upload arrives as a
// broken connection without a reason; then all of it.
func (s Site) SendVideo(ctx context.Context, group, session, text string, v backend.Video, sent func(int64)) error {
	if s.Uploads == nil {
		return errors.New("this app cannot send videos yet")
	}
	head, err := json.Marshal(map[string]any{"group": group, "session": session, "text": text, "mime": v.Mime(), "size": v.Size()})
	if err != nil {
		return err
	}
	resp, err := s.do(ctx, Request{Method: "POST", ContentType: "application/json", Body: head}, "/upload", s.Secrets.Load())
	if err != nil {
		return err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxUploadAnswer))
	resp.Body.Close()
	if err := uploadAnswer(resp.StatusCode, string(b)); err != nil {
		return err
	}
	code, answer, err := s.Uploads.Upload(ctx, s.url("/upload"), s.Secrets.Load(), head, v, sent)
	if err != nil {
		return err
	}
	return uploadAnswer(code, answer)
}

// uploadAnswer is nil for a yes, else why not, in the bridge's words.
func uploadAnswer(code int, text string) error {
	switch code {
	case statusNoContent:
		return nil
	case statusUnauthorized:
		return errors.New("session expired, reload and log in again")
	case statusNotFound, statusNotAllowed, statusOK: // no such endpoint
		return errors.New("this koto-web cannot take videos, update it")
	}
	if text = strings.TrimSpace(text); text == "" || len(text) > maxUploadAnswer/2 || strings.HasPrefix(text, "<") {
		return errors.New("the server answered " + status(code))
	}
	return errors.New(text)
}
