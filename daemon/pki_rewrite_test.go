package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// webDropAllow reads clients.allow, leaves lines out and renames the rest into
// place, under the lock. A client minted meanwhile must not lose its line.
func TestPKIClientWaitsWithTheAllowlist(t *testing.T) {
	creds := filepath.Join(t.TempDir(), "creds")
	if err := pkiInit(creds, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pkiClient(creds, "first", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	allow := filepath.Join(creds, "clients.allow")
	unlock, err := pkiLockCreds(creds)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(allow)
	if err != nil {
		t.Fatal(err)
	}
	minted := make(chan error, 1)
	go func() {
		_, err := pkiClient(creds, "second", []string{"admin"})
		minted <- err
	}()
	// Time for the mint to come to the lock, or past it.
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if now, _ := os.ReadFile(allow); string(now) != string(before) {
			break
		}
	}
	if err := os.WriteFile(allow+".new", before, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(allow+".new", allow); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-minted; err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(allow); !strings.Contains(string(b), " first\n") || !strings.Contains(string(b), " second\n") {
		t.Errorf("clients.allow lost a line:\n%s", b)
	}
}
