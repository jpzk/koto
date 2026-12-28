package main

// Sessions on disk (-session-file), so a koto-web restart does not log
// every browser out. The file holds SHA-256 hashes of the cookie values,
// never the values: reading it does not let anyone log in.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// sessKey is what the store keeps for a session cookie value.
func sessKey(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// loadSessions reads path into the store, dropping expired entries; a
// missing file is an empty store. Later changes are written back to path.
func (a *authStore) loadSessions(path string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.path = path
	// Whoever can write the file or its directory can mint a login (the
	// hash of a value they chose): refuse anything not private to us.
	if err := privateToUs(filepath.Dir(path), true); err != nil {
		return err
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err := privateFile(f); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return err
	}
	var m map[string]int64
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	now := a.now()
	for k, ts := range m {
		t := time.Unix(ts, 0)
		// a key is a sha256 hex; an issue time in the future would never
		// expire nor be evicted, so it is dropped (1 minute of clock skew)
		if !isHex64(k) || t.After(now.Add(time.Minute)) {
			continue
		}
		a.sessions[k] = t
	}
	a.pruneLocked()
	for a.maxLive > 0 && len(a.sessions) > a.maxLive {
		a.evictOldestLocked()
	}
	return nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// privateFile checks an open session file: a regular file we own that no
// one else may write (and, holding hashes of logins, read).
func privateFile(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file", f.Name())
	}
	return ownedPrivate(f.Name(), fi, 0o077)
}

// privateToUs checks the directory holding the file: ours, and not
// writable by group or others (they could swap the file).
func privateToUs(dir string, isDir bool) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if isDir && !fi.IsDir() {
		return fmt.Errorf("%s: not a directory", dir)
	}
	return ownedPrivate(dir, fi, 0o022)
}

func ownedPrivate(name string, fi os.FileInfo, deny os.FileMode) error {
	if fi.Mode().Perm()&deny != 0 {
		return fmt.Errorf("%s: mode %v lets others in (want no %v bits): refusing it", name, fi.Mode().Perm(), deny)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s: owned by uid %d, not us (%d): refusing it", name, st.Uid, os.Getuid())
	}
	return nil
}

// saveLocked writes the store to its file (0600, atomic rename); caller
// holds mu. A write error is logged: the sessions stay valid in memory.
func (a *authStore) saveLocked() error {
	if a.path == "" {
		return nil
	}
	m := make(map[string]int64, len(a.sessions))
	for k, t := range a.sessions {
		m[k] = t.Unix()
	}
	b, _ := json.Marshal(m)
	tmp, err := os.CreateTemp(filepath.Dir(a.path), ".sessions-*")
	if err == nil {
		_, err = tmp.Write(b)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(tmp.Name(), 0o600)
		}
		if err == nil {
			err = os.Rename(tmp.Name(), a.path)
		}
		if err != nil {
			os.Remove(tmp.Name())
		}
	}
	if err != nil {
		log.Printf("koto-web: saving sessions: %v", err)
	}
	return err
}
