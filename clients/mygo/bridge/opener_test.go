package main

import (
	"net/http"
	"testing"
	"time"
)

// Another site can open koto web, with a pairing link too, but gets no handle to
// steer that page on to the next link.
func TestPageHasNoOpener(t *testing.T) {
	o := newOpenSite(t, time.Hour)
	for _, site := range []string{"cross-site", "same-site", "none"} {
		r, _ := http.NewRequest("GET", "http://"+o.host+"/", nil)
		r.Header.Set("Sec-Fetch-Site", site)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if v := resp.Header.Get("Cross-Origin-Opener-Policy"); v != "same-origin" {
			t.Errorf("%s: Cross-Origin-Opener-Policy %q", site, v)
		}
	}
}
