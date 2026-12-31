package ws

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"koto/clients/mygo/backend"
)

// The recording goes as it is, with the secret; every reason comes back as its
// own error, and what is no answer of koto-web's is one too.
func TestVoice(t *testing.T) {
	code, body := 200, ""
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/voice" || r.Header.Get(secretHeader) != "s3" {
			t.Errorf("%s %s with secret %q", r.Method, r.URL.Path, r.Header.Get(secretHeader))
		}
		got, _ = io.ReadAll(r.Body)
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	secrets := NewSecrets(nil)
	secrets.Save("s3")
	site, ctx := Site{Fetch: HTTPFetcher(srv.Client()), Base: srv.URL, Secrets: secrets}, context.Background()

	for _, tc := range []struct {
		code      int
		body      string
		on, fails bool
	}{
		{200, `{"installed":true}`, true, false}, {200, `{"installed":false}`, false, false},
		{200, `<html>`, false, false}, {404, ``, false, false}, {502, ``, false, true},
	} {
		code, body = tc.code, tc.body
		if on, err := site.Voice(ctx); on != tc.on || (err != nil) != tc.fails {
			t.Errorf("%d %s: installed %v, %v", tc.code, tc.body, on, err)
		}
	}

	pcm := []byte{1, 2, 3, 4}
	raw := backend.VoiceSound{Type: backend.VoiceRaw, Data: pcm}
	code, body = 200, `{"text":"run the tests"}`
	if text, err := site.Transcribe(ctx, raw); err != nil || text != "run the tests" || !bytes.Equal(got, pcm) {
		t.Errorf("text %q, %v; sent %v", text, err, got)
	}
	for body2, want := range map[string]error{`{"reason":"busy"}`: backend.VoiceBusy, `{"reason":"rate"}`: backend.VoiceRate,
		`{"reason":"not_installed"}`: backend.VoiceNotInstalled, `{"reason":"too_long"}`: backend.VoiceTooLong,
		`{"reason":"nothing_heard"}`: backend.VoiceNothing, `{"reason":"timeout"}`: backend.VoiceTimeout, `{"reason":"failed"}`: backend.VoiceFailed} {
		code, body = 422, body2
		if _, err := site.Transcribe(ctx, raw); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", body2, err, want)
		}
	}
	code, body = 401, "no"
	if _, err := site.Transcribe(ctx, raw); !errors.Is(err, backend.VoiceLogin) {
		t.Errorf("logged out: %v", err)
	}
	for _, b := range []string{`{"reason":"<b>x</b>"}`, `bad gateway`, `{"text":"not with an error"}`} {
		code, body = 502, b
		var ve backend.VoiceError
		if text, err := site.Transcribe(ctx, raw); err == nil || text != "" || errors.As(err, &ve) {
			t.Errorf("%s: %q, %v", b, text, err)
		}
	}
}
