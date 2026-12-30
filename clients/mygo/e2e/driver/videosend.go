//go:build !js

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The clip as a phone would have made it: with the place in its tags. It goes
// through koto-web's /upload and the daemon's SendVideo into the workspace.

const (
	sendName  = "beach.webm"
	sendText  = "what is on this recording"
	sendPlace = "+52.5163+013.3777/"
	sendRate  = 256 << 10 // bytes per second while the upload is watched
)

// tagged is the clip with a Tags element at the end of its segment.
func tagged(clip []byte) ([]byte, error) {
	el := func(id string, body string) string { return id + string([]byte{0x80 | byte(len(body))}) + body }
	tags := el("\x12\x54\xc3\x67", el("\x73\x73", el("\x67\xc8", el("\x45\xa3", "LOCATION")+el("\x44\x87", sendPlace))))
	at := bytes.Index(clip, []byte("\x18\x53\x80\x67"))
	if at < 0 || len(clip) < at+12 || clip[at+4] != 1 { // makeClip writes sizes of 8 bytes
		return nil, errors.New("the clip has no segment with a known size")
	}
	out := append(bytes.Clone(clip), tags...)
	size := out[at+4 : at+12]
	binary.BigEndian.PutUint64(size, binary.BigEndian.Uint64(size)+uint64(len(tags)))
	return out, nil
}

// give puts the file into the page as window.__clip.
func (r *videoRun) give(b []byte) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write(b)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	return r.c.act(fmt.Sprintf(`fetch("http://%s/").then(r => r.blob()).then(b => { window.__clip = new File([b], %q, {type: "video/webm"}); return "ok"; })`, ln.Addr(), sendName))
}

// choose drops the file on the page, or on the phone picks it: the dialog
// itself is the browser's, so its answer is put in its place.
func (r *videoRun) choose() error {
	const list = `const d = new DataTransfer(); d.items.add(window.__clip);`
	if !r.touch {
		return r.c.act(`(() => { ` + list + ` for (const n of ["dragover", "drop"]) {
			const e = new DragEvent(n, {dataTransfer: d, bubbles: true, cancelable: true});
			if (document.body.dispatchEvent(e)) return n + " was left to the browser"; }
			return "ok"; })()`)
	}
	if err := r.c.act(`(() => { const p = HTMLInputElement.prototype, was = p.click;
		p.click = function() { if (this.type !== "file") return was.call(this); p.click = was;
			` + list + ` this.files = d.files; this.dispatchEvent(new Event("change")); };
		return "ok"; })()`); err != nil {
		return err
	}
	if err := r.c.hit("composer/attach", true); err != nil {
		return err
	}
	return r.c.hit("composer/file", true)
}

func (r *videoRun) uploadSpeed(bytes int) error {
	_, err := r.c.call("Network.emulateNetworkConditions", map[string]any{"offline": false, "latency": 0, "downloadThroughput": -1, "uploadThroughput": bytes})
	return err
}

// sent is the last user message's video, if its text is sendText.
func (s state) sent() string {
	for i := len(s.App.Messages) - 1; i >= 0; i-- {
		if m := s.App.Messages[i]; m.Role == "user" {
			if strings.HasPrefix(m.Text, sendText) && len(m.Videos) == 1 {
				return m.Videos[0].Path
			}
			break
		}
	}
	return ""
}

func (r *videoRun) send() (string, error) {
	clip, err := os.ReadFile(filepath.Join(*wsDir, filepath.FromSlash(clipPath)))
	if err != nil {
		return "", err
	}
	file, err := tagged(clip)
	if err != nil {
		return "", err
	}
	if err := errors.Join(r.give(file), r.c.act("window.__kotoE2E.measureLayout()"), r.choose()); err != nil {
		return "", err
	}
	ready := func(s state) bool { return s.App.Attached == sendName && s.App.AttachStill }
	st, err := r.c.until("the clip's preview", 60*time.Second, ready)
	if err != nil {
		return "", err
	}
	if _, err := r.c.shot("video-send-"+r.tag+"-preview.png", time.Second); err != nil {
		return "", err
	}

	// Cancel in the middle: nothing is sent, all of it is back.
	before, old := len(st.App.Messages), st.sent() // the size before sent the same text
	if err := r.uploadSpeed(sendRate); err != nil {
		return "", err
	}
	if err := r.c.act(fmt.Sprintf("window.__kotoE2E.send(%q)", sendText)); err != nil {
		return "", err
	}
	if st, err = r.c.until("a part of the upload", 60*time.Second, func(s state) bool {
		return s.App.Upload != nil && s.App.Upload.Sent > 1<<20
	}); err != nil {
		return "", err
	}
	up := *st.App.Upload
	if up.Size != int64(len(file)) || up.Sent >= up.Size {
		return "", fmt.Errorf("not seen in the middle: %+v of a file of %d bytes", up, len(file))
	}
	if _, err := r.c.shot("video-send-"+r.tag+"-upload.png", 0); err != nil {
		return "", err
	}
	if err := r.c.hit("composer/upload/cancel", r.touch); err != nil {
		return "", err
	}
	if st, err = r.c.until("the clip back in the message box", 20*time.Second, func(s state) bool { return s.App.Upload == nil && ready(s) }); err != nil {
		return "", err
	}
	if st.App.Draft != sendText || len(st.App.Messages) != before || st.App.AttachErr != "" {
		return "", fmt.Errorf("after the cancel: draft %q, %d messages (%d before), error %q", st.App.Draft, len(st.App.Messages), before, st.App.AttachErr)
	}
	if err := r.uploadSpeed(-1); err != nil {
		return "", err
	}

	if err := r.c.act(fmt.Sprintf("window.__kotoE2E.send(%q)", sendText)); err != nil {
		return "", err
	}
	if st, err = r.c.until("the message with its video", 90*time.Second, func(s state) bool { return s.App.Upload == nil && s.sent() != "" && s.sent() != old && !s.App.Running }); err != nil {
		return "", err
	}
	path := st.sent()
	got, err := os.ReadFile(filepath.Join(*wsDir, filepath.FromSlash(path)))
	if err != nil {
		return "", err
	}
	if bytes.Contains(got, []byte(sendPlace)) || bytes.Contains(got, []byte("LOCATION")) || !bytes.Contains(file, []byte(sendPlace)) {
		return "", errors.New("the place is in the workspace")
	}
	at := bytes.Index(clip, []byte("\x1f\x43\xb6\x75")) // the first cluster: from there it is all pictures
	if len(got) != len(file) || at < 0 || !bytes.Equal(got[at:len(clip)], clip[at:]) {
		return "", fmt.Errorf("%d bytes arrived of %d, or other pictures", len(got), len(file))
	}

	if err := r.c.reloadTo(st.App.Selected, sessionOf(st.App.Selected)); err != nil {
		return "", err
	}
	if _, err := r.until(path, "idle after the reload", is("idle")); err != nil {
		return "", err
	}
	v, err := r.bring(path)
	if err != nil {
		return "", err
	}
	if err := r.tap(v.Box); err != nil {
		return "", err
	}
	if v, err = r.until(path, "playing", func(v chatVideo) bool { return v.State == "playing" && v.Pos > 0.5 && v.Dur == clipLen }); err != nil {
		return "", err
	}
	if _, err := r.onTile(path, 1); err != nil {
		return "", err
	}
	_, err = r.c.shot("video-send-"+r.tag+"-chat.png", time.Second)
	return fmt.Sprintf("cancelled at %d of %d bytes: nothing sent, text and clip back; sent again: %s has the same pictures and no place, and plays after a reload", up.Sent, up.Size, path), err
}

// sessionOf is the name select() wants for a ref as Selected shows it.
func sessionOf(ref string) string {
	if _, s, _ := strings.Cut(ref, "/"); s != "default" {
		return s
	}
	return ""
}
