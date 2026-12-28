package shell

import (
	"net/http"
	"testing"
)

// TestSniffImageMatchesNetHTTP: for the four accepted image types the
// local sniffer agrees with net/http; anything else is not an image.
func TestSniffImageMatchesNetHTTP(t *testing.T) {
	for _, d := range [][]byte{
		[]byte("\x89PNG\x0D\x0A\x1A\x0Arest"),
		[]byte("\xFF\xD8\xFF\xE0jfif"),
		[]byte("GIF87a.."), []byte("GIF89a.."),
		[]byte("RIFF\x10\x20\x30\x40WEBPVP8 x"),
	} {
		if got, want := sniffImage(d), http.DetectContentType(d); got != want {
			t.Errorf("%q: got %s, net/http %s", d, got, want)
		}
	}
	for _, d := range [][]byte{nil, []byte("hello"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), []byte("BM....")} {
		if got := sniffImage(d); ImageMimes[got] != "" {
			t.Errorf("%q sniffed as image %s", d, got)
		}
	}
}
