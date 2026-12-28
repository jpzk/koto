//go:build !js

package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"koto/clients/mygo/backend/dirtyimg"
)

// metadataFlow attaches and sends one file per type, each full of metadata,
// and looks at the file the daemon stored for it under .cs/uploads (the
// daemon half copies it to stored/ in ws).
func metadataFlow(c *cdp, ws string) (string, error) {
	var sizes []string
	for _, f := range dirtyimg.All(6) {
		if left := f.Left(f.Data); len(left) != len(f.Gone) {
			return "", fmt.Errorf("%s: the picked file has only %q", f.Name, left)
		}
		before, _ := filepath.Glob(filepath.Join(ws, "stored", "*"))
		err := c.act(fmt.Sprintf("window.__kotoE2E.attach(%q, %q)", f.Name, base64.StdEncoding.EncodeToString(f.Data)))
		if err == nil {
			_, err = c.until("the chip of "+f.Name, 10*time.Second, func(s state) bool { return s.App.Attached == f.Name })
		}
		if err == nil && f.Mime == "image/jpeg" {
			_, err = c.shot("desktop-metadata.png", 1500*time.Millisecond)
		}
		if err == nil {
			err = c.act(fmt.Sprintf("window.__kotoE2E.send(%q)", "keep "+f.Name))
		}
		if err == nil {
			_, err = c.until(f.Name+" sent", 45*time.Second, func(s state) bool {
				for _, m := range s.App.Messages {
					if m.Role == "user" && m.ImageMime == f.Mime && m.Thumb && strings.Contains(m.Text, "keep "+f.Name) {
						return !s.App.Running && s.App.Attached == ""
					}
				}
				return false
			})
		}
		if err != nil {
			return "", err
		}
		after, _ := filepath.Glob(filepath.Join(ws, "stored", "*"))
		if len(after) != len(before)+1 {
			return "", fmt.Errorf("%s: the daemon stored %d files, not 1", f.Name, len(after)-len(before))
		}
		var got []byte
		for _, p := range after {
			if !strings.Contains(strings.Join(before, "\n"), p) {
				if got, err = os.ReadFile(p); err != nil {
					return "", err
				}
			}
		}
		if left := f.Left(got); left != nil {
			return "", fmt.Errorf("%s: the stored file has %q", f.Name, left)
		}
		was, _, err1 := image.Decode(bytes.NewReader(f.Data))
		is, _, err2 := image.Decode(bytes.NewReader(got))
		if err := errors.Join(err1, err2); err != nil {
			return "", fmt.Errorf("%s: %w", f.Name, err)
		}
		if !reflect.DeepEqual(was, is) {
			return "", fmt.Errorf("%s: the stored picture differs", f.Name)
		}
		if f.Mime != "image/gif" && !bytes.Contains(got, []byte("\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06")) {
			return "", fmt.Errorf("%s: the stored file lost its orientation", f.Name)
		}
		sizes = append(sizes, fmt.Sprintf("%s %d -> %d bytes", f.Name, len(f.Data), len(got)))
	}
	return "stored by the daemon without metadata, same pixels, orientation 6 kept: " + strings.Join(sizes, ", "), nil
}
