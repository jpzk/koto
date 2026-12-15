package main

// Sessions on disk (-session-file), so a koto-web restart does not log
// every browser out. The file holds SHA-256 hashes of the cookie values,
// never the values: reading it does not let anyone log in.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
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
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var m map[string]int64
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	for k, ts := range m {
		if len(k) == 64 {
			a.sessions[k] = time.Unix(ts, 0)
		}
	}
	a.pruneLocked()
	return nil
}

// saveLocked writes the store to its file (0600, atomic rename); caller
// holds mu. A write error is logged: the sessions stay valid in memory.
func (a *authStore) saveLocked() {
	if a.path == "" {
		return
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
}
