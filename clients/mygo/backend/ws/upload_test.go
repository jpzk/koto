//go:build !js

package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"koto/clients/mygo/backend"
)

// httpUpload is an Uploader over net/http.
type httpUpload struct{ hc *http.Client }

func (u httpUpload) Upload(ctx context.Context, url, secret string, head []byte, v backend.Video, sent func(int64)) (int, string, error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("head", string(head))
	p, _ := w.CreateFormFile("video", "video")
	n, _ := io.Copy(p, v.Reader())
	w.Close()
	req, err := http.NewRequestWithContext(ctx, "POST", url, &b)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set(secretHeader, secret)
	resp, err := u.hc.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	sent(n)
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text), nil
}

// The head goes first and alone; the video only after a yes, with the same
// head and the login. A no is said in koto's words.
func TestSendVideo(t *testing.T) {
	el := func(id string, p ...string) string {
		body := strings.Join(p, "")
		return id + string([]byte{0x80 | byte(len(body))}) + body
	}
	file := []byte(el("\x1a\x45\xdf\xa3", el("\x42\x82", "webm")) + el("\x18\x53\x80\x67",
		el("\x16\x54\xae\x6b", el("\xae", el("\xd7", "\x01"), el("\x73\xc5", "\x01"), el("\x83", "\x01"), el("\x86", "V_VP8"),
			el("\xe0", el("\xb0", "\x40"), el("\xba", "\x30")))),
		el("\x1f\x43\xb6\x75", el("\xe7", "\x00"), el("\xa3", "\x81\x00\x00\x80\x07\x07\x07"))))
	v, err := backend.NewVideo(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	check, send := 204, 204
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/upload" || r.Method != "POST" || r.Header.Get(secretHeader) != "S" {
			t.Errorf("%s %s with secret %q", r.Method, r.URL, r.Header.Get(secretHeader))
		}
		var head []byte
		code := check
		if r.Header.Get("Content-Type") == "application/json" {
			log = append(log, "ask")
			head, _ = io.ReadAll(r.Body)
		} else {
			log, code = append(log, "send"), send
			head = []byte(r.FormValue("head"))
			f, _, err := r.FormFile("video")
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := io.ReadAll(f); int64(len(b)) != v.Size() {
				t.Errorf("%d bytes arrived of %d", len(b), v.Size())
			}
		}
		var hd struct {
			Group, Session, Text, Mime string
			Size                       int64
		}
		if json.Unmarshal(head, &hd) != nil || hd.Group != "g" || hd.Session != "s" || hd.Text != "hi" || hd.Mime != "video/webm" || hd.Size != v.Size() {
			t.Errorf("head %s", head)
		}
		if code != 204 {
			http.Error(w, "the group is full", code)
			return
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	secrets := NewSecrets(&memCell{})
	secrets.Save("S")
	site := Site{Fetch: HTTPFetcher(srv.Client()), Base: srv.URL, Secrets: secrets, Uploads: httpUpload{srv.Client()}}
	for _, c := range []struct {
		check, send int
		log, err    string
	}{
		{204, 204, "ask send", ""},
		{409, 204, "ask", "the group is full"},
		{204, 409, "ask send", "the group is full"},
		{401, 204, "ask", "log in again"},
		{404, 204, "ask", "update it"},
		{200, 204, "ask", "update it"},
	} {
		log, check, send = nil, c.check, c.send
		gone := int64(0)
		err := site.SendVideo(t.Context(), "g", "s", "hi", v, func(n int64) { gone = n })
		if got := strings.Join(log, " "); got != c.log || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%d %d: requests %q, error %v", c.check, c.send, got, err)
		}
		if err == nil && gone != v.Size() {
			t.Errorf("told of %d bytes", gone)
		}
	}
	site.Uploads = nil
	if err := site.SendVideo(t.Context(), "g", "s", "hi", v, nil); err == nil {
		t.Error("sent without an uploader")
	}
}
