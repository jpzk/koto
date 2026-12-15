package mock

import (
	"bytes"
	"context"
	"fmt"
	"sync"

	"koto/clients/mygo/backend"
)

var _ backend.ShellBackend = (*Mock)(nil)

// Shell is a pretend terminal: it greets, echoes what is typed and answers
// Enter with a new prompt, enough to exercise the UI without a VM.
func (m *Mock) Shell(ctx context.Context, group, tmux string, cols, rows int) (backend.Shell, error) {
	m.mu.Lock()
	known := false
	for _, g := range m.groups {
		known = known || g.Name == group
	}
	m.mu.Unlock()
	if !known {
		return nil, fmt.Errorf("%w: %s", ErrUnknownSession, group)
	}
	s := &mockShell{out: make(chan backend.ShellOut, 64), done: make(chan struct{})}
	s.out <- backend.ShellOut{Data: []byte("\x1b[1mmock shell\x1b[0m " + group + " (" + tmux + ")\r\n$ ")}
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-s.done:
		}
	}()
	return s, nil
}

type mockShell struct {
	mu   sync.Mutex
	out  chan backend.ShellOut
	done chan struct{}
	once sync.Once
	// Sizes records every Resize, for tests.
	sizes [][2]int
}

func (s *mockShell) Out() <-chan backend.ShellOut { return s.out }

func (s *mockShell) Write(p []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
		return context.Canceled
	default:
	}
	echo := bytes.ReplaceAll(p, []byte("\r"), []byte("\r\n$ "))
	select {
	case s.out <- backend.ShellOut{Data: echo}:
	default: // a slow reader loses echo, as a real pty would block
	}
	return nil
}

func (s *mockShell) Resize(cols, rows int) error {
	s.mu.Lock()
	s.sizes = append(s.sizes, [2]int{cols, rows})
	s.mu.Unlock()
	return nil
}

func (s *mockShell) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		close(s.done)
		s.out <- backend.ShellOut{End: true}
		close(s.out)
		s.mu.Unlock()
	})
	return nil
}
