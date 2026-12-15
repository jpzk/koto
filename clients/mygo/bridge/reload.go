package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// reloadHub tells connected UIs that the web build in the static dir
// changed (koto-web -watch-static), so a page picks up a new build without
// a bridge restart: sessions live in the bridge's memory, so a restart
// would log every browser out. Only index.html is watched: build-web.sh
// writes it last, naming the new hashed wasm.
type reloadHub struct {
	mu   sync.Mutex
	subs map[chan string]struct{}
	rev  string
}

func newReloadHub() *reloadHub { return &reloadHub{subs: map[chan string]struct{}{}} }

// sub returns a channel that gets each new revision; unsub releases it.
func (h *reloadHub) sub() chan string {
	ch := make(chan string, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *reloadHub) unsub(ch chan string) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

// set records rev; a change from a known revision is broadcast. A slow
// client keeps only the newest revision (buffer of one, replaced).
func (h *reloadHub) set(rev string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if rev == "" || rev == h.rev {
		return false
	}
	first := h.rev == ""
	h.rev = rev
	if first {
		return false
	}
	for ch := range h.subs {
		select {
		case <-ch:
		default:
		}
		ch <- rev
	}
	return true
}

// indexRev is the revision of the build in dir: index.html's sha256
// prefix, "" while it is missing or unreadable (mid-copy).
func indexRev(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil || len(b) == 0 {
		return ""
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:8])
}

// watch polls dir every interval until stop closes.
func (h *reloadHub) watch(dir string, every time.Duration, stop <-chan struct{}, onChange func(rev string)) {
	h.set(indexRev(dir))
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if rev := indexRev(dir); h.set(rev) && onChange != nil {
				onChange(rev)
			}
		}
	}
}

// reloadFrame is the bridge->client frame for a new build.
type reloadFrame struct {
	T   string `json:"t"`
	Rev string `json:"rev"`
}
