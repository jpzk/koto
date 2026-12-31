package main

// voice_test.go: the socket, the install check and the jail of voice messages,
// all through the real socket and the real shim. The helper is a stand-in
// (testdata/voicehelper) that does what the "recording" says. The real one
// takes a compiler and a 60 MB model, so it only runs on request:
//
//	KOTO_VOICE_DIR=<helper and model> KOTO_VOICE_CLIP=<jfk.wav of whisper.cpp>
//
// The jail needs a range of ids, like the daemon: as a normal user the test
// runs itself again behind the daemon's own bootstrap (userns.go).

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const voiceTestNS = "KOTO_TEST_VOICE_NS"

// voiceTestDispatch is called first by TestMain: this binary is also the shim,
// and it is the daemon that enters its user namespace.
func voiceTestDispatch() {
	if len(os.Args) > 1 && os.Args[1] == "voicejail" {
		voicejailMain()
	}
	if os.Getenv(voiceTestNS) != "" {
		if err := usernsEnsure(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

// voiceInNS returns true when the test can build jails. If not, it has run the
// test again where it can.
func voiceInNS(t *testing.T) bool {
	t.Helper()
	if os.Getuid() == 0 {
		return true
	}
	if _, err := exec.LookPath("newuidmap"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("the jail was not tested: no newuidmap")
		}
		t.Skip("newuidmap not installed")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=5m")
	cmd.Env = append(os.Environ(), voiceTestNS+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--- PASS: "+t.Name())) {
		t.Fatalf("in the user namespace: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	return false
}

// voiceTestServer serves on a socket of its own, with the stand-in helper.
func voiceTestServer(t *testing.T, change func(*voiceServer)) *voiceServer {
	t.Helper()
	dir, err := os.MkdirTemp("", "kv") // short: the path of a socket is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	v := newVoiceServer(dir, dir)
	run(t, "go", "build", "-o", v.helper.Path, "./testdata/voicehelper")
	if err := os.WriteFile(v.model.Path, []byte("a model"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*voiceFile{&v.helper, &v.model} {
		if f.SHA256, err = voiceHash(f.Path); err != nil {
			t.Fatal(err)
		}
	}
	v.limits.MemBytes = 2 << 30 // Go reserves far more than it uses
	v.limits.Procs = 32
	v.wall = 30 * time.Second
	if change != nil {
		change(v)
	}
	if err := v.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.stop)
	return v
}

// voicePCM is a "recording" that tells the stand-in what to do.
func voicePCM(what string) []byte {
	return append([]byte(what), make([]byte, 2+len(what)%2)...)
}

func voiceDial(t *testing.T, v *voiceServer, req []byte) *net.UnixConn {
	t.Helper()
	c, err := net.Dial("unix", v.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(90 * time.Second)) // as koto-web, longer than the daemon tries
	if _, err := c.Write(req); err != nil {
		t.Fatal(err)
	}
	return c.(*net.UnixConn)
}

func voiceRequest(pcm []byte) []byte {
	return append(binary.LittleEndian.AppendUint32(nil, uint32(len(pcm))), pcm...)
}

func voiceOpusRequest(sound []byte) []byte {
	return append(binary.LittleEndian.AppendUint32(nil, uint32(len(sound))|voiceOpusBit), sound...)
}

// voiceReply reads a whole reply, to the end of the connection, and closes it as
// koto-web does: until then, or for 2 s, it has one of voiceMaxConns places.
func voiceReply(t *testing.T, c net.Conn) (byte, string) {
	t.Helper()
	b, err := io.ReadAll(c)
	c.Close()
	if err != nil || len(b) < 5 || int(binary.LittleEndian.Uint32(b[1:5])) != len(b)-5 {
		t.Fatalf("reply %.60q (%d bytes), %v", b, len(b), err)
	}
	return b[0], string(b[5:])
}

func voiceAsk(t *testing.T, v *voiceServer, pcm []byte) (byte, string) {
	t.Helper()
	return voiceReply(t, voiceDial(t, v, voiceRequest(pcm)))
}

func voiceWant(t *testing.T, v *voiceServer, pcm []byte, st byte, text string) {
	t.Helper()
	if gst, got := voiceAsk(t, v, pcm); gst != st || got != text {
		t.Errorf("%.20q: status %d, text %.80q, want %d, %.80q", pcm, gst, got, st, text)
	}
}

// voiceHelperPid finds the running helper, a child of this process.
func voiceHelperPid(t *testing.T) string {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if p := voiceHelperPids(); len(p) == 1 {
			return p[0]
		}
	}
	t.Fatal("no helper is running")
	return ""
}

func voiceHelperPids() (pids []string) {
	all, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range all {
		b, _ := os.ReadFile(p)
		_, rest, _ := strings.Cut(string(b), ") ")
		f := strings.Fields(rest)
		if len(f) > 1 && f[0] != "Z" && f[1] == strconv.Itoa(os.Getpid()) && strings.Contains(string(b), "(helper)") {
			pids = append(pids, filepath.Base(filepath.Dir(p)))
		}
	}
	return pids
}

func voiceNoHelper(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); len(voiceHelperPids()) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the helper still runs")
		}
	}
}

// ---- without a jail --------------------------------------------------------

func TestVoicePins(t *testing.T) {
	for _, n := range []string{voiceHelperName, voiceModelName} {
		if len(voicePin(n)) != 64 {
			t.Errorf("daemon/voice.sha256 has no hash for %s", n)
		}
	}
	if voicePin("other") != "" {
		t.Error("a hash for a file that is not pinned")
	}
}

// Only the pinned files count as installed. Everything else is answered with
// "not installed", koto-web does not hear of the socket, nothing is started.
func TestVoiceInstalled(t *testing.T) {
	for name, spoil := range map[string]func(v *voiceServer) error{
		"no helper":         func(v *voiceServer) error { return os.Remove(v.helper.Path) },
		"no model":          func(v *voiceServer) error { return os.Remove(v.model.Path) },
		"other helper":      func(v *voiceServer) error { return os.WriteFile(v.helper.Path, []byte("#!/bin/sh"), 0o755) },
		"other model":       func(v *voiceServer) error { return os.WriteFile(v.model.Path, []byte("A model"), 0o644) },
		"no pin":            func(v *voiceServer) error { v.helper.SHA256 = ""; return nil },
		"helper unreadable": func(v *voiceServer) error { return os.Chmod(v.helper.Path, 0o700) },
		"link": func(v *voiceServer) error {
			if err := os.Rename(v.model.Path, v.model.Path+"2"); err != nil {
				return err
			}
			return os.Symlink(v.model.Path+"2", v.model.Path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := voiceTestServer(t, nil)
			if err := v.installed(); err != nil {
				t.Fatalf("the right files: %v", err)
			}
			voiceWant(t, v, nil, voiceOK, "") // the question "are you there?"
			// Same size, and a moment later: the remembered hash must not count.
			time.Sleep(20 * time.Millisecond)
			if err := spoil(v); err != nil {
				t.Fatal(err)
			}
			voiceWant(t, v, nil, voiceAbsent, "")
			voiceWant(t, v, voicePCM("say hello"), voiceAbsent, "")
		})
	}
}

func TestVoiceSocketRefuses(t *testing.T) {
	v := voiceTestServer(t, func(v *voiceServer) { v.readWait = 300 * time.Millisecond })
	if fi, err := os.Stat(v.sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket: %v, %v", fi.Mode(), err)
	}
	// Too long is said right after the length, and also to a client that sends
	// everything before it reads.
	c := voiceDial(t, v, binary.LittleEndian.AppendUint32(nil, voiceMaxBytes+1))
	if st, _ := voiceReply(t, c); st != voiceTooLong {
		t.Errorf("one byte too long: status %d", st)
	}
	voiceWant(t, v, make([]byte, 2*voiceMaxBytes), voiceTooLong, "")
	voiceWant(t, v, make([]byte, 3), voiceFailed, "") // half a sample
	// The same limit for Opus, and the question whether it is taken.
	if st, _ := voiceReply(t, voiceDial(t, v, binary.LittleEndian.AppendUint32(nil, voiceOpusBit|(voiceMaxBytes+1)))); st != voiceTooLong {
		t.Errorf("Opus, one byte too long: status %d", st)
	}
	if st, _ := voiceReply(t, voiceDial(t, v, voiceOpusRequest(nil))); st != voiceOK {
		t.Errorf("does it take Opus: status %d", st)
	}
	// A request that stops halfway gets no answer, and no helper.
	for _, req := range [][]byte{{1, 0}, append(voiceRequest(nil)[:0], 100, 0, 0, 0, 1, 2, 3)} {
		if b, err := io.ReadAll(voiceDial(t, v, req)); err != nil || len(b) != 0 {
			t.Errorf("request %v: %q, %v", req, b, err)
		}
	}
	// Clients that only connect cannot fill the memory of the daemon.
	v.conns <- struct{}{}
	for len(v.conns) < cap(v.conns) {
		v.conns <- struct{}{}
	}
	voiceWant(t, v, nil, voiceBusy, "")
}

func TestVoiceClean(t *testing.T) {
	got := voiceClean([]byte(" one\x1b[31m\r\ntwo\u202e \x00three\u2028\xff ä "))
	if got != "one[31m two three ä" {
		t.Errorf("%q", got)
	}
}

// ---- in the jail -----------------------------------------------------------

func TestVoiceAnswers(t *testing.T) {
	if !voiceInNS(t) {
		return
	}
	v := voiceTestServer(t, nil)
	voiceWant(t, v, voicePCM("say ask not what"), voiceOK, "ask not what")
	voiceWant(t, v, voicePCM("say"), voiceOK, "") // nothing heard
	full := append([]byte("size"), make([]byte, voiceMaxBytes-4)...)
	voiceWant(t, v, full, voiceOK, "960000") // the longest recording arrives whole
	voiceWant(t, v, voicePCM("format"), voiceOK, "1")
	// Opus goes to the helper as it came, also with an odd length.
	for sound, want := range map[string]string{"format": "2", "size x": "6", "size xy": "7"} {
		if st, got := voiceReply(t, voiceDial(t, v, voiceOpusRequest([]byte(sound)))); st != voiceOK || got != want {
			t.Errorf("Opus %q: status %d, %q, want %q", sound, st, got, want)
		}
	}
	long := strings.Repeat("x", voiceMaxText)
	voiceWant(t, v, voicePCM("say "+long), voiceOK, long)
	voiceWant(t, v, voicePCM("say "+long+"x"), voiceFailed, "")
}

func TestVoiceBusy(t *testing.T) {
	if !voiceInNS(t) {
		return
	}
	v := voiceTestServer(t, nil)
	c := voiceDial(t, v, voiceRequest(voicePCM("hang")))
	voiceHelperPid(t)
	voiceWant(t, v, voicePCM("say hello"), voiceBusy, "")
	voiceWant(t, v, nil, voiceOK, "") // "are you there?" does not wait
	// Nobody waits for the first one any more: it ends, and the next one runs.
	c.Close()
	voiceNoHelper(t)
	time.Sleep(100 * time.Millisecond)
	voiceWant(t, v, voicePCM("say hello"), voiceOK, "hello")
	// The daemon stops: so does the helper.
	voiceDial(t, v, voiceRequest(voicePCM("hang")))
	voiceHelperPid(t)
	v.stop()
	if p := voiceHelperPids(); len(p) != 0 {
		t.Errorf("helper %v outlived the server", p)
	}
}

// Whatever the helper does, the answer is "failed", without the half of a text
// it may have printed, and the next recording works.
func TestVoiceBadHelper(t *testing.T) {
	if !voiceInNS(t) {
		return
	}
	v := voiceTestServer(t, func(v *voiceServer) {
		v.wall = 10 * time.Second
	})
	for _, what := range []string{"exit", "fault", "flood", "hang"} {
		began := time.Now()
		voiceWant(t, v, voicePCM(what), voiceFailed, "")
		voiceNoHelper(t)
		took := time.Since(began)
		t.Logf("%s: %s", what, took.Round(time.Millisecond))
		// Too much text is cut off at once, a sleeping helper by the wall time.
		if what == "flood" && took >= v.wall {
			t.Errorf("flood ended only after %s", took)
		}
		if what == "hang" && (took < v.wall || took > v.wall+5*time.Second) {
			t.Errorf("hang ended after %s, the limit is %s", took, v.wall)
		}
		voiceWant(t, v, voicePCM("say next"), voiceOK, "next")
	}
}

// The limit on CPU time works on its own: the wall time is far away.
func TestVoiceLimits(t *testing.T) {
	if !voiceInNS(t) {
		return
	}
	v := voiceTestServer(t, func(v *voiceServer) {
		v.wall = 10 * time.Minute
		v.limits.CPUSecs = 1
	})
	voiceWant(t, v, voicePCM("burn"), voiceFailed, "")
	for what, max := range map[string]int{"mem": int(v.limits.MemBytes >> 20), "fork": int(v.limits.Procs)} {
		st, text := voiceAsk(t, v, voicePCM(what))
		if n, err := strconv.Atoi(text); st != voiceOK || err != nil || n < 1 || n >= max {
			t.Errorf("%s: status %d, got %q, the limit is %d", what, st, text, max)
		}
		voiceNoHelper(t)
	}
}

// The files are hashed again in the jail, so a file that was swapped after the
// first check does not run.
func TestVoiceSwappedFile(t *testing.T) {
	if !voiceInNS(t) {
		return
	}
	v := voiceTestServer(t, nil)
	for _, f := range []*voiceFile{&v.helper, &v.model} {
		right := f.SHA256
		if err := v.installed(); err != nil {
			t.Fatal(err)
		}
		// As if the file had been another one when it was checked.
		f.SHA256 = strings.Repeat("0", 64)
		v.mu.Lock()
		seen := v.was[f.Path]
		seen.sha = f.SHA256
		v.was[f.Path] = seen
		v.mu.Unlock()
		if err := v.installed(); err != nil {
			t.Fatalf("the first check was to be fooled: %v", err)
		}
		voiceWant(t, v, voicePCM("say hello"), voiceAbsent, "")
		f.SHA256 = right
		v.mu.Lock()
		clear(v.was)
		v.mu.Unlock()
		voiceWant(t, v, voicePCM("say hello"), voiceOK, "hello")
	}
}

// The jail as the helper sees it, then as the kernel reports it from outside.
func TestVoiceJail(t *testing.T) {
	if !voiceInNS(t) {
		return
	}
	t.Setenv("KOTO_TEST_SECRET", "x")
	v := voiceTestServer(t, nil)
	st, text := voiceAsk(t, v, voicePCM("probe"))
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); st != voiceOK || err != nil {
		t.Fatalf("status %d, %v, %q", st, err, text)
	}
	for k, want := range map[string]any{
		"args": []any{"/helper"}, "env": []any{}, "uid": float64(voiceJailUID), "gid": float64(voiceJailUID),
		"groups": 0.0, "pid": 1.0, "host": "voice",
		"files":    []any{"/", "/helper", "/model"},
		"open":     nil, // descriptors besides the standard ones
		"allowed":  nil, // of everything the probe tried
		"deathsig": float64(syscall.SIGKILL),
	} {
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("%s: %v, want %v", k, got[k], want)
		}
	}

	voiceDial(t, v, voiceRequest(voicePCM("hang")))
	pid := voiceHelperPid(t)
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("/proc", pid, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, ns := range []string{"user", "mnt", "pid", "net", "ipc", "uts", "cgroup"} {
		mine, err1 := os.Readlink("/proc/self/ns/" + ns)
		its, err2 := os.Readlink("/proc/" + pid + "/ns/" + ns)
		if err1 != nil || err2 != nil || mine == its {
			t.Errorf("%s namespace: %s and %s, %v %v", ns, mine, its, err1, err2)
		}
	}
	status := strings.Join(strings.Fields(read("status")), " ")
	id := fmt.Sprintf(" %d %[1]d %[1]d %[1]d ", voiceJailUID)
	none := " 0000000000000000"
	for _, want := range []string{"Uid:" + id, "Gid:" + id, "Groups: NStgid", "CapInh:" + none, "CapPrm:" + none,
		"CapEff:" + none, "CapBnd:" + none, "CapAmb:" + none, "NoNewPrivs: 1", "Seccomp: 2"} {
		if !strings.Contains(status, want) {
			t.Errorf("no %q in %s", want, status)
		}
	}
	if env := read("environ"); env != "" {
		t.Errorf("environment %q", env)
	}
	// Three mounts, all read only: the root, the helper, the model.
	mounts := strings.Split(strings.TrimSpace(read("mountinfo")), "\n")
	for _, m := range mounts {
		if f := strings.Fields(m); len(f) < 6 || !strings.HasPrefix(f[5], "ro,") || !strings.Contains(f[5], "nosuid") {
			t.Errorf("mount %s", m)
		}
	}
	if len(mounts) != 3 {
		t.Errorf("%d mounts: %q", len(mounts), mounts)
	}
	// No interface but its own loopback, and no route.
	if dev := strings.Split(strings.TrimSpace(read("net/dev")), "\n"); len(dev) != 3 || !strings.Contains(dev[2], "lo:") {
		t.Errorf("interfaces %q", dev)
	}
	if r := strings.Split(strings.TrimSpace(read("net/route")), "\n"); len(r) > 1 {
		t.Errorf("routes %q", r)
	}
	limits := strings.Join(strings.Fields(read("limits")), " ")
	for name, max := range map[string]uint64{"address space": v.limits.MemBytes, "cpu time": v.limits.CPUSecs,
		"processes": v.limits.Procs, "open files": 16, "file size": 0, "core file size": 0, "locked memory": 0} {
		if want := fmt.Sprintf("Max %s %d %[2]d ", name, max); !strings.Contains(limits, want) {
			t.Errorf("no %q in %s", want, limits)
		}
	}
}

// TestVoiceRealHelper: see the top of this file.
func TestVoiceRealHelper(t *testing.T) {
	dir, clip := os.Getenv("KOTO_VOICE_DIR"), os.Getenv("KOTO_VOICE_CLIP")
	if dir == "" || clip == "" {
		t.Skip("set KOTO_VOICE_DIR and KOTO_VOICE_CLIP")
	}
	if !voiceInNS(t) {
		return
	}
	wav, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal(err)
	}
	_, data, ok := bytes.Cut(wav, []byte("data"))
	if !ok {
		t.Fatal("no samples in the clip")
	}
	state, err := os.MkdirTemp("", "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(state)
	v := newVoiceServer(state, dir) // everything as in the daemon
	if err := v.installed(); err != nil {
		t.Fatal(err)
	}
	if err := v.start(); err != nil {
		t.Fatal(err)
	}
	defer v.stop()
	// The words are what was said. Commas and capitals are the model's choice.
	const want = "and so my fellow americans ask not what your country can do for you ask what you can do for your country"
	began := time.Now()
	st, text := voiceAsk(t, v, data[4:])
	t.Logf("%.1f s of speech in %s: %q", float64(len(data)-4)/32000, time.Since(began).Round(10*time.Millisecond), text)
	words := strings.Join(strings.Fields(strings.NewReplacer(",", " ", ".", " ").Replace(strings.ToLower(text))), " ")
	if st != voiceOK || words != want {
		t.Errorf("status %d, words %q, want %q", st, words, want)
	}
	voiceWant(t, v, make([]byte, 5*32000), voiceOK, "")
	hum := make([]byte, 5*32000) // below the limit for silence, not zero
	for i := 0; i < len(hum); i += 2 {
		hum[i] = byte(i / 2 % 20)
	}
	voiceWant(t, v, hum, voiceOK, "")
}
