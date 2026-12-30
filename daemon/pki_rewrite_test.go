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

// Minting a name again leaves its older certificate valid. The command says so
// and names the lines to delete, and deleting them is enough.
func TestPKIClientSaysThatTheOlderCertificateStays(t *testing.T) {
	creds := filepath.Join(t.TempDir(), "creds")
	if err := pkiInit(creds, nil); err != nil {
		t.Fatal(err)
	}
	mint := func(name string) string {
		t.Helper()
		return captureStdout(t, func() { pkiCliMain([]string{"client", "-creds", creds, name}) })
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(creds, "clients.allow"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if out := mint("phone") + mint("phone2"); strings.Contains(out, "STILL VALID") {
		t.Errorf("a first certificate was announced as an older one:\n%s", out)
	}
	older, _, _ := strings.Cut(read(), "\n") // the line of phone
	out := mint("phone")
	if !strings.Contains(out, "STILL VALID") || !strings.Contains(out, "  "+older+"\n") || !strings.Contains(out, "clients.allow") {
		t.Errorf("the output does not name the older line %q:\n%s", older, out)
	}
	if strings.Contains(out, " phone2") {
		t.Errorf("the output names a line of another client:\n%s", out)
	}
	if n := strings.Count(read(), "\n"); n != 3 || !strings.Contains(read(), older) {
		t.Errorf("clients.allow has %d lines, want all 3 kept:\n%s", n, read())
	}
}
