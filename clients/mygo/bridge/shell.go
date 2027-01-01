package main

import (
	"context"
	"encoding/base64"
	"io"
	"log"
	"regexp"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"koto-protocol/pb"
)

// Shared terminal (contract: sh_* frames). The bridge relays one daemon
// AttachShell stream per socket: the tmux session in a group's VM that the
// TUI's /shell and the group's own agent ($KOTO_SHELL_SESSION) share.
// It is a shell in the guest, so it is off unless koto-web runs -shell.
//
//	client -> bridge  sh_open   group, session (tmux name), cols, rows
//	                  sh_in     data (base64 bytes for the pty)
//	                  sh_resize cols, rows
//	                  sh_close
//	bridge -> client  sh_data   data (base64 pty output)
//	                  sh_end    msg ("" when the guest side ended cleanly)
//
// Raw guest bytes reach the browser only as data for the client's terminal
// emulator, never as markup: the UI draws the emulator's cell grid.

const (
	shellRatePerSec = 400.0 // sh_in/sh_resize frames: keystrokes, not RPCs
	shellRateBurst  = 800.0
	maxShellIn      = 64 << 10 // one sh_in payload (a paste)
	maxShellDim     = 1000
)

// shellAPI is the daemon call the shell relay needs; pb.KotoClient has it.
type shellAPI interface {
	AttachShell(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[pb.ShellInput, pb.ShellFrame], error)
}

// tmuxName is what sh_open accepts as a session: the TUI's names
// ("koto-shell", "koto-shell-<chat session>") and anything as tame.
var tmuxName = regexp.MustCompile(`^[A-Za-z0-9._-]{0,64}$`)

type (
	shDataFrame struct {
		T    string `json:"t"`
		Data string `json:"data"`
	}
	shEndFrame struct {
		T   string `json:"t"`
		Msg string `json:"msg"`
	}
)

// shellConn is a socket's open shell: the stream and its cancel. Sends
// happen on the socket's read loop only (handle), so they never race.
type shellConn struct {
	group  string
	stream grpc.BidiStreamingClient[pb.ShellInput, pb.ShellFrame]
	cancel context.CancelFunc
	once   sync.Once
}

func (s *shellConn) stop() { s.once.Do(s.cancel) }

func validDim(n uint32) bool { return n > 0 && n <= maxShellDim }

// shellFrame handles one sh_* frame.
func (c *conn) shellFrame(f inFrame) {
	if f.T == "sh_close" {
		c.closeShell()
		return
	}
	if !c.h.shell {
		if f.T == "sh_open" { // an end, or the client takes it for open and sends each key
			c.logErr("shell off", nil)
			_ = c.send(shEndFrame{T: "sh_end", Msg: "the shared terminal is off (koto-web runs without -shell)"})
		}
		return
	}
	switch f.T {
	case "sh_open":
		c.openShell(f)
	case "sh_in":
		data, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil || len(data) > maxShellIn {
			c.errf("shell: bad sh_in data")
			return
		}
		c.shellSend(&pb.ShellInput_Data{Data: data})
	case "sh_resize":
		if !validDim(f.Cols) || !validDim(f.Rows) {
			c.errf("shell: bad size")
			return
		}
		c.shellSend(&pb.ShellInput_Resize{Resize: &pb.ShellResize{Cols: f.Cols, Rows: f.Rows}})
	}
}

func (c *conn) closeShell() {
	c.mu.Lock()
	s := c.sh
	c.sh = nil
	c.mu.Unlock()
	if s != nil {
		_ = s.stream.Send(&pb.ShellInput{Group: s.group, Input: &pb.ShellInput_Close{Close: true}})
		s.stop()
	}
}

func (c *conn) shellSend(in any) {
	c.mu.Lock()
	s := c.sh
	c.mu.Unlock()
	if s == nil {
		return // it ended, and the client hears that by sh_end
	}
	msg := &pb.ShellInput{Group: s.group}
	switch v := in.(type) {
	case *pb.ShellInput_Data:
		msg.Input = v
	case *pb.ShellInput_Resize:
		msg.Input = v
	}
	if err := s.stream.Send(msg); err != nil {
		s.stop() // the reader reports the end
	}
}

func (c *conn) openShell(f inFrame) {
	api, ok := c.h.api.(shellAPI)
	if !ok {
		_ = c.send(shEndFrame{T: "sh_end", Msg: "not supported by this daemon client"})
		return
	}
	if f.Group == "" || !tmuxName.MatchString(f.Session) || !validDim(f.Cols) || !validDim(f.Rows) {
		_ = c.send(shEndFrame{T: "sh_end", Msg: "bad sh_open"})
		return
	}
	c.closeShell()
	ctx, cancel := context.WithCancel(c.ctx)
	st, err := api.AttachShell(ctx)
	if err != nil {
		cancel()
		_ = c.send(shEndFrame{T: "sh_end", Msg: "attach: " + err.Error()})
		return
	}
	s := &shellConn{group: f.Group, stream: st, cancel: cancel}
	if err := st.Send(&pb.ShellInput{Group: f.Group, Input: &pb.ShellInput_Open{Open: &pb.ShellOpen{
		Session: f.Session, Cols: f.Cols, Rows: f.Rows}}}); err != nil {
		cancel()
		_ = c.send(shEndFrame{T: "sh_end", Msg: "attach: " + err.Error()})
		return
	}
	c.mu.Lock()
	c.sh = s
	c.mu.Unlock()
	log.Printf("ws: shell open group=%s session=%q", f.Group, f.Session)
	go c.shellPump(ctx, s)
}

// shellPump relays the daemon's frames until the stream ends. A stream
// replaced by a newer sh_open (or closed by sh_close) ends silently.
func (c *conn) shellPump(ctx context.Context, s *shellConn) {
	defer s.stop()
	msg := ""
	for {
		fr, err := s.stream.Recv()
		if err != nil {
			if err != io.EOF {
				msg = "shell: " + err.Error()
			}
			break
		}
		if fr.GetEvent() == "data" {
			if c.send(shDataFrame{T: "sh_data", Data: base64.StdEncoding.EncodeToString(fr.GetChunk())}) != nil {
				return
			}
			continue
		}
		if fr.GetEvent() == "error" {
			msg = "shell: " + fr.GetError()
		}
		break
	}
	c.mu.Lock()
	current := c.sh == s
	if current {
		c.sh = nil
	}
	c.mu.Unlock()
	if current && c.ctx.Err() == nil {
		if ctx.Err() != nil && msg != "" {
			msg = ""
		}
		_ = c.send(shEndFrame{T: "sh_end", Msg: msg})
	}
}

// isShellFrame reports whether raw is a sh_* frame, which the read loop
// rate-limits by its own, larger bucket: typing is many small frames.
// A cheap prefix check; handle still parses the frame properly.
func isShellFrame(raw []byte) bool {
	s := string(raw)
	if len(s) > 32 {
		s = s[:32]
	}
	return strings.Contains(s, `"t":"sh_`)
}
