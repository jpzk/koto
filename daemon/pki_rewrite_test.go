package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A credential that is written again is as private as a new one, however open
// the file was. A mode that is tighter than koto's own stays.
func TestPKIRewriteTightensTheMode(t *testing.T) {
	creds := filepath.Join(t.TempDir(), "creds")
	if err := pkiInit(creds, nil); err != nil {
		t.Fatal(err)
	}
	mint := func() {
		t.Helper()
		if _, err := pkiClient(creds, "phone", []string{"admin"}); err != nil {
			t.Fatal(err)
		}
	}
	mint()
	key, tok, crt := filepath.Join(creds, "client-phone.key"), filepath.Join(creds, "token-phone"), filepath.Join(creds, "client-phone.crt")
	for _, c := range []struct{ was, key, crt os.FileMode }{{0o666, 0o600, 0o644}, {0o600, 0o600, 0o600}} {
		for _, p := range []string{key, tok, crt} {
			if err := os.Chmod(p, c.was); err != nil {
				t.Fatal(err)
			}
		}
		mint()
		for p, want := range map[string]os.FileMode{key: c.key, tok: c.key, crt: c.crt} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != want {
				t.Errorf("%s was %o, written again it is %o, want %o", filepath.Base(p), c.was, fi.Mode().Perm(), want)
			}
		}
	}
}
