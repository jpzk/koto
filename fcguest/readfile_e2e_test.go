package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestReadFileE2EGuest is the GUEST half of scripts/e2e-readfile.sh. The
// script runs this test binary in a throwaway container whose /workspace is
// a fresh host dir (the test group's workspace) and whose /e2e is the
// exchange dir shared with the daemon half. It plays the agent and fc-agent:
//
//   - as the agent, writes a real PNG to /workspace/e2e/chart.png and its
//     sha256 to /e2e/chart.sha256, plus a symlink pointing out of /workspace
//     (/workspace/e2e/escape.png -> /etc/passwd) for the refusal check;
//   - as fc-agent, serves the REAL agent dispatch (agentHandle, the same
//     function the vsock listener calls) on /e2e/agent.sock, which the
//     daemon half's stand-in Firecracker vsock socket forwards to.
//
// Serves until /e2e/daemon.done appears. Skipped unless
// KOTO_READFILE_E2E_GUEST=1 (it writes under the real /workspace).
func TestReadFileE2EGuest(t *testing.T) {
	if os.Getenv("KOTO_READFILE_E2E_GUEST") != "1" {
		t.Skip("KOTO_READFILE_E2E_GUEST=1 not set (scripts/e2e-readfile.sh)")
	}
	const x = "/e2e"
	logf := func(f string, a ...any) { t.Logf("E2E guest "+f, a...) }

	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for xx := 0; xx < 64; xx++ {
			img.Set(xx, y, color.RGBA{uint8(xx * 4), uint8(y * 5), 0x80, 0xff})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(readFileRoot, "e2e"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readFileRoot, "e2e", "chart.png"), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(readFileRoot, "e2e", "escape.png")); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b.Bytes())
	if err := os.WriteFile(filepath.Join(x, "chart.sha256"), []byte(hex.EncodeToString(sum[:])+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	logf("agent wrote /workspace/e2e/chart.png (%d bytes, sha256 %x) and symlink escape.png -> /etc/passwd", b.Len(), sum)

	sock := filepath.Join(x, "agent.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var served atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			f, err := c.(*net.UnixConn).File()
			c.Close()
			if err != nil {
				continue
			}
			served.Add(1)
			go agentHandle(&vconn{f})
		}
	}()
	if err := os.WriteFile(filepath.Join(x, "guest.ready"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	logf("fc-agent dispatch listening on %s", sock)

	dl := time.Now().Add(5 * time.Minute)
	for time.Now().Before(dl) {
		if _, err := os.Stat(filepath.Join(x, "daemon.done")); err == nil {
			logf("daemon.done seen after %d agent connection(s), shutting down", served.Load())
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the daemon half never wrote daemon.done")
}
