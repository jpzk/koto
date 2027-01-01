package ws

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sync"

	"koto/clients/mygo/backend"
)

var _ backend.ShellBackend = (*Client)(nil)

// Shell frames (bridge contract, koto-web -shell).
const (
	evShellData = "sh_data"
	evShellEnd  = "sh_end"
)

// ShellOff reports that the bridge has no shared terminal.
func (c *Client) ShellOff() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.noShell
}

// wsShell is the socket's one shared terminal. Its output is queued
// without bound, as a subscription's, so the socket never waits on the UI.
type wsShell struct {
	c    *Client
	out  chan backend.ShellOut
	stop chan struct{}
	once sync.Once

	qmu   sync.Mutex
	queue []backend.ShellOut
	wake  chan struct{}
}

// Shell opens the shared terminal tmux of group, replacing any open one
// (the bridge relays one per socket). It ends when ctx is done, on Close,
// when the guest side ends, and when the socket drops: reattach then.
func (c *Client) Shell(ctx context.Context, group, tmux string, cols, rows int) (backend.Shell, error) {
	s := &wsShell{c: c, out: make(chan backend.ShellOut), stop: make(chan struct{}), wake: make(chan struct{}, 1)}
	c.mu.Lock()
	old := c.sh
	c.sh = s
	c.mu.Unlock()
	if old != nil {
		old.end("")
	}
	if err := c.write(frame{T: "sh_open", Group: group, Session: tmux, Cols: cols, Rows: rows}); err != nil {
		c.mu.Lock()
		if c.sh == s {
			c.sh = nil
		}
		c.mu.Unlock()
		return nil, err
	}
	go s.pump()
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-s.stop:
		}
	}()
	return s, nil
}

// shellFrame routes a sh_* frame to the open shell.
func (c *Client) shellFrame(t string, raw []byte) {
	var f struct {
		Data string `json:"data"`
		Msg  string `json:"msg"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return
	}
	c.mu.Lock()
	s := c.sh
	if t == evShellEnd {
		c.sh = nil
	}
	c.mu.Unlock()
	if s == nil {
		return
	}
	if t == evShellEnd {
		s.end(f.Msg)
		return
	}
	if b, err := base64.StdEncoding.DecodeString(f.Data); err == nil && len(b) > 0 {
		s.push(backend.ShellOut{Data: b})
	}
}

// dropShell ends the open shell when its socket drops: the bridge closed
// the stream with it.
func (c *Client) dropShell() {
	c.mu.Lock()
	s := c.sh
	c.sh = nil
	c.mu.Unlock()
	if s != nil {
		s.end("connection to koto-web lost")
	}
}

func (s *wsShell) Out() <-chan backend.ShellOut { return s.out }

func (s *wsShell) live() bool {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	return s.c.sh == s
}

func (s *wsShell) Write(p []byte) error {
	if !s.live() {
		return ErrOffline
	}
	return s.c.write(frame{T: "sh_in", Data: base64.StdEncoding.EncodeToString(p)})
}

func (s *wsShell) Resize(cols, rows int) error {
	if !s.live() {
		return ErrOffline
	}
	return s.c.write(frame{T: "sh_resize", Cols: cols, Rows: rows})
}

func (s *wsShell) Close() error {
	s.c.mu.Lock()
	mine := s.c.sh == s
	if mine {
		s.c.sh = nil
	}
	s.c.mu.Unlock()
	if mine {
		_ = s.c.write(frame{T: "sh_close"})
	}
	s.end("")
	return nil
}

func (s *wsShell) push(o backend.ShellOut) {
	s.qmu.Lock()
	s.queue = append(s.queue, o)
	s.qmu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// end queues the end and stops the shell once the reader has it all.
func (s *wsShell) end(msg string) {
	s.once.Do(func() {
		s.push(backend.ShellOut{End: true, Err: msg})
	})
}

func (s *wsShell) pump() {
	defer close(s.out)
	defer close(s.stop)
	for {
		s.qmu.Lock()
		q := s.queue
		s.queue = nil
		s.qmu.Unlock()
		for _, o := range q {
			s.out <- o
			if o.End {
				return
			}
		}
		<-s.wake
	}
}
