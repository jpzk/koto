package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeEngine answers with say; nil: it hears nothing.
type fakeEngine struct {
	say func(ctx context.Context, pcm []byte) (string, error)
}

func (fakeEngine) Installed(context.Context) bool { return true }

func (fakeEngine) Opus(context.Context) bool { return true }

func (f fakeEngine) Text(ctx context.Context, _ bool, pcm []byte) (string, error) {
	if f.say == nil {
		return "", nil
	}
	return f.say(ctx, pcm)
}

func says(text string, err error) fakeEngine {
	return fakeEngine{func(context.Context, []byte) (string, error) { return text, err }}
}

func voiceReq(l loggedIn, body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPost, testOrigin+"/voice", body)
	r.Header.Set("Origin", testOrigin)
	l.on(r)
	return r
}

func samples(n int) io.Reader { return bytes.NewReader(make([]byte, n)) }

func wantVoice(t *testing.T, what string, w *httptest.ResponseRecorder, code int, want voiceAnswer) {
	t.Helper()
	var got voiceAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != code || got != want {
		t.Errorf("%s: %d %q (%v), want %d %+v", what, w.Code, w.Body.String(), err, code, want)
	}
}

// Without cookie, secret and the page's own Origin the engine hears nothing.
func TestVoiceWantsLoginOriginSecret(t *testing.T) {
	s, _, code := testServer(t)
	asked := 0
	s.voice = fakeEngine{func(context.Context, []byte) (string, error) { asked++; return "hello", nil }}
	h := s.handler()
	l := login(t, h, code)
	for _, c := range []struct {
		name string
		do   func(r *http.Request)
		want int
	}{
		{"no login", func(r *http.Request) { r.Header.Del("Cookie"); r.Header.Del(secretHeader) }, 401},
		{"no secret", func(r *http.Request) { r.Header.Del(secretHeader) }, 401},
		{"wrong secret", func(r *http.Request) { r.Header.Set(secretHeader, randHex(32)) }, 401},
		{"no cookie", func(r *http.Request) { r.Header.Del("Cookie") }, 401},
		{"no Origin", func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"other Origin", func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:3000") }, 403},
		{"other port, same site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }, 403},
	} {
		r := voiceReq(l, samples(320))
		c.do(r)
		if w := do(h, r); w.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, w.Code, c.want)
		}
	}
	if asked != 0 {
		t.Fatalf("the engine heard %d refused requests", asked)
	}
	r := httptest.NewRequest(http.MethodGet, testOrigin+"/voice", nil)
	if w := do(h, r); w.Code != 401 {
		t.Errorf("GET without a login: %d", w.Code)
	}
	wantVoice(t, "with all", do(h, voiceReq(l, samples(320))), 200, voiceAnswer{Text: "hello"})
}

func TestVoiceAnswers(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	l := login(t, h, code)
	for _, c := range []struct {
		name   string
		engine voiceEngine
		body   io.Reader
		code   int
		want   voiceAnswer
	}{
		{"no engine", nil, samples(320), 501, voiceAnswer{Reason: "not_installed"}},
		{"engine gone", says("", errVoiceAbsent), samples(320), 501, voiceAnswer{Reason: "not_installed"}},
		{"engine busy", says("", errVoiceBusy), samples(320), 409, voiceAnswer{Reason: "busy"}},
		{"30 s", says("all of it", nil), samples(maxVoice), 200, voiceAnswer{Text: "all of it"}},
		{"longer than 30 s", says("x", nil), samples(maxVoice + 2), 413, voiceAnswer{Reason: "too_long"}},
		{"longer, length not said", says("x", nil), io.MultiReader(samples(maxVoice), samples(2)), 413, voiceAnswer{Reason: "too_long"}},
		{"empty", says("x", nil), samples(0), 400, voiceAnswer{Reason: "bad_request"}},
		{"half a sample", says("x", nil), samples(321), 400, voiceAnswer{Reason: "bad_request"}},
		{"nobody speaks", fakeEngine{}, samples(320), 422, voiceAnswer{Reason: "nothing_heard"}},
		{"only control characters", says("\x00\x1b\u202e\n", nil), samples(320), 422, voiceAnswer{Reason: "nothing_heard"}},
		{"failed", says("", errVoiceFailed), samples(320), 502, voiceAnswer{Reason: "failed"}},
	} {
		s.voice = c.engine
		clear(s.voices) // the rate limit has its own test
		w := do(h, voiceReq(l, c.body))
		wantVoice(t, c.name, w, c.code, c.want)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", c.name, w.Header())
		}
	}
	s.voice = nil
	r := httptest.NewRequest(http.MethodGet, testOrigin+"/voice", nil)
	l.on(r)
	if w := do(h, r); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"installed":false,"opus":false}` {
		t.Errorf("GET without an engine: %d %q", w.Code, w.Body.String())
	}
	s.voice = fakeEngine{}
	if w := do(h, r); strings.TrimSpace(w.Body.String()) != `{"installed":true,"opus":true}` {
		t.Errorf("GET with an engine: %q", w.Body.String())
	}
	if got := do(h, httptest.NewRequest(http.MethodGet, testOrigin+"/", nil)).Header().Get("Permissions-Policy"); got != "microphone=(self)" {
		t.Errorf("Permissions-Policy %q", got)
	}
}

func TestVoiceTextIsCleaned(t *testing.T) {
	for in, want := range map[string]string{
		" run\tthe\r\ntests ":            "run the tests",
		"a\x00b\x1b[31mc\x7f\u0085d":     "ab[31mc d",
		"no\u202eturn\u2066ing\u200b":    "noturning",
		"bad \xff\xfe bytes":             "bad bytes",
		"Grüße, 日本 🙂":                    "Grüße, 日本 🙂",
		strings.Repeat("é", 5000):        strings.Repeat("é", maxVoiceRunes),
		strings.Repeat("a ", 5000) + "b": strings.TrimSpace(strings.Repeat("a ", maxVoiceRunes/2)),
	} {
		if got := cleanVoice(in); got != want {
			t.Errorf("%.40q: %.60q, want %.60q", in, got, want)
		}
	}
}

// One recording at a time and so many a minute, per login: another browser has
// its own count.
func TestVoiceBusyAndRate(t *testing.T) {
	s, clk, code := testServer(t)
	h := s.handler()
	one := login(t, h, code)
	two := login(t, h, s.auth.rotate())
	in, out := make(chan bool, 1), make(chan bool)
	s.voice = fakeEngine{func(context.Context, []byte) (string, error) { in <- true; <-out; return "first", nil }}
	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- do(h, voiceReq(one, samples(320))) }()
	<-in
	wantVoice(t, "second of one login", do(h, voiceReq(one, samples(320))), 409, voiceAnswer{Reason: "busy"})
	other := make(chan *httptest.ResponseRecorder)
	go func() { other <- do(h, voiceReq(two, samples(320))) }()
	<-in
	out <- true
	out <- true
	wantVoice(t, "first", <-first, 200, voiceAnswer{Text: "first"})
	wantVoice(t, "other login", <-other, 200, voiceAnswer{Text: "first"})

	s.voice = says("ok", nil)
	for i := 1; i < maxVoiceRate; i++ { // the refused one did not count
		wantVoice(t, "within the rate", do(h, voiceReq(one, samples(320))), 200, voiceAnswer{Text: "ok"})
	}
	wantVoice(t, "over the rate", do(h, voiceReq(one, samples(320))), 429, voiceAnswer{Reason: "rate"})
	wantVoice(t, "other login", do(h, voiceReq(two, samples(320))), 200, voiceAnswer{Text: "ok"})
	clk.t = clk.t.Add(voicePer)
	wantVoice(t, "a minute later", do(h, voiceReq(one, samples(320))), 200, voiceAnswer{Text: "ok"})
}

// The answer does not wait for an engine that hangs, but the login does.
func TestVoiceTimeout(t *testing.T) {
	defer func(d time.Duration) { voiceTimeout = d }(voiceTimeout)
	voiceTimeout = 30 * time.Millisecond
	s, _, code := testServer(t)
	h := s.handler()
	l := login(t, h, code)
	ended, out := make(chan bool, 1), make(chan bool)
	s.voice = fakeEngine{func(ctx context.Context, _ []byte) (string, error) {
		<-ctx.Done()
		ended <- true
		<-out
		return "late", nil
	}}
	wantVoice(t, "hanging engine", do(h, voiceReq(l, samples(320))), 504, voiceAnswer{Reason: "timeout"})
	<-ended // it was told
	wantVoice(t, "while it hangs", do(h, voiceReq(l, samples(320))), 409, voiceAnswer{Reason: "busy"})
	close(out)
	s.voice = says("again", nil)
	for i := 0; ; i++ {
		if w := do(h, voiceReq(l, samples(320))); w.Code == 200 {
			break
		} else if i == 200 {
			t.Fatalf("still %d after the engine ended", w.Code)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A browser that sends for too long is cut, and one that is slower than the
// limit for a login code is not.
func TestVoiceSlowUpload(t *testing.T) {
	defer func(a, b time.Duration) { bodyTimeout, voiceUpload = a, b }(bodyTimeout, voiceUpload)
	bodyTimeout = 50 * time.Millisecond
	o := newOpenSite(t, time.Hour)
	o.srv.voice = says("slow", nil)
	post := func(upload, pause time.Duration) (int, string) {
		voiceUpload = upload
		pr, pw := io.Pipe()
		go func() {
			pw.Write(make([]byte, 320))
			time.Sleep(pause)
			pw.Write(make([]byte, 320))
			pw.Close()
		}()
		c := o.session()
		r, _ := http.NewRequest(http.MethodPost, "http://"+o.host+"/voice", pr)
		r.Header.Set("Origin", "http://"+o.host)
		loggedIn{&http.Cookie{Name: cookieName, Value: c.cookie}, c.secret}.on(r)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := post(time.Minute, 200*time.Millisecond); code != 200 || !strings.Contains(b, "slow") {
		t.Errorf("slow upload: %d %q", code, b)
	}
	if code, b := post(50*time.Millisecond, 5*time.Second); code == 200 {
		t.Errorf("endless upload: %d %q", code, b)
	}
}

// Neither the sound nor the text gets into the log or a file, whatever happens.
func TestVoiceLeavesNoTrace(t *testing.T) {
	tmp, cwd := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	s, _, code := testServer(t)
	h := s.handler()
	l := login(t, h, code)
	t.Chdir(cwd)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	pcm := bytes.Repeat([]byte("SOUND!"), maxVoice/6)
	during := func() {
		for _, dir := range []string{tmp, cwd} {
			if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
				t.Errorf("files in %s: %v %v", dir, left, err)
			}
		}
	}
	for _, err := range []error{nil, errVoiceFailed, errors.New("voice: broken pipe")} {
		s.voice = fakeEngine{func(_ context.Context, got []byte) (string, error) {
			if !bytes.Equal(got, pcm) {
				t.Error("the engine got other samples")
			}
			during()
			return "a secret plan", err
		}}
		if w := do(h, voiceReq(l, bytes.NewReader(pcm))); (w.Code == 200) != (err == nil) {
			t.Fatalf("%v: %d", err, w.Code)
		}
		during()
	}
	if s := logged.String(); strings.Contains(s, "SOUND") || strings.Contains(s, "secret plan") || strings.Contains(s, l.secret) {
		t.Errorf("logged: %.300q", s)
	}
}

// voiceDaemon is the daemon's side of the socket: serve gets each connection.
func voiceDaemon(t *testing.T, serve func(c net.Conn)) voiceSocket {
	t.Helper()
	path := filepath.Join(t.TempDir(), "v.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); serve(c) }()
		}
	}()
	return voiceSocket{path}
}

func readVoiceReq(c net.Conn) []byte {
	var n uint32
	if binary.Read(c, binary.LittleEndian, &n) != nil || n > maxVoice {
		return nil
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c, b); err != nil {
		return nil
	}
	return b
}

func voiceReply(st byte, text string) []byte {
	return append(binary.LittleEndian.AppendUint32([]byte{st}, uint32(len(text))), text...)
}

func TestVoiceSocket(t *testing.T) {
	pcm := bytes.Repeat([]byte{1, 2, 3, 4}, maxVoice/4)
	reply := func(b []byte) func(net.Conn) {
		return func(c net.Conn) {
			if got := readVoiceReq(c); len(got) != 0 && !bytes.Equal(got, pcm) {
				t.Errorf("the daemon got %d bytes, not what was sent", len(got))
			}
			c.Write(b)
		}
	}
	other := errors.New("any other")
	for _, c := range []struct {
		name      string
		serve     func(net.Conn)
		text      string
		err       error
		installed bool
	}{
		{"text", reply(voiceReply(0, "hello wörld")), "hello wörld", nil, true},
		{"nothing heard", reply(voiceReply(0, "")), "", nil, true},
		{"longest text", reply(voiceReply(0, strings.Repeat("a", maxVoiceReply))), strings.Repeat("a", maxVoiceReply), nil, true},
		{"busy", reply(voiceReply(1, "")), "", errVoiceBusy, true},
		{"busy, nothing read", func(c net.Conn) { c.Write(voiceReply(1, "")); time.Sleep(50 * time.Millisecond) }, "", errVoiceBusy, true},
		{"too long", reply(voiceReply(2, "")), "", errVoiceLong, false},
		{"failed", reply(voiceReply(3, "")), "", errVoiceFailed, true},
		{"not installed", reply(voiceReply(4, "")), "", errVoiceAbsent, false},
		{"unknown status", reply(voiceReply(9, "")), "", errVoiceFailed, true},
		{"text over the limit", reply(voiceReply(0, strings.Repeat("a", maxVoiceReply+1))), "", other, false},
		{"cut", reply(voiceReply(0, "hello")[:7]), "", other, false},
		{"closed", func(net.Conn) {}, "", other, false},
	} {
		v := voiceDaemon(t, c.serve)
		text, err := v.Text(t.Context(), false, pcm)
		if text != c.text || (c.err != other && !errors.Is(err, c.err)) || (c.err == nil) != (err == nil) {
			t.Errorf("%s: %.20q, %v, want %.20q, %v", c.name, text, err, c.text, c.err)
		}
		if got := v.Installed(t.Context()); got != c.installed {
			t.Errorf("%s: installed %v", c.name, got)
		}
	}
	v := voiceSocket{filepath.Join(t.TempDir(), "none")}
	if _, err := v.Text(t.Context(), false, pcm); !errors.Is(err, errVoiceAbsent) || v.Installed(t.Context()) {
		t.Errorf("no socket: %v", err)
	}
}

// Whoever is not waiting any more lets go of the daemon, which sees the
// connection end.
func TestVoiceSocketCancel(t *testing.T) {
	got, ended := make(chan bool, 1), make(chan bool, 1)
	v := voiceDaemon(t, func(c net.Conn) {
		readVoiceReq(c)
		got <- true
		_, err := c.Read(make([]byte, 1))
		ended <- err == io.EOF
	})
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-got; cancel() }()
	if _, err := v.Text(ctx, false, make([]byte, 320)); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	select {
	case ok := <-ended:
		if !ok {
			t.Error("the daemon did not see the end")
		}
	case <-time.After(10 * time.Second):
		t.Error("the connection stays open")
	}
}

// opusEngine keeps what it was given.
type opusEngine struct {
	fakeEngine
	opus  bool
	sound []byte
}

func (e *opusEngine) Text(_ context.Context, opus bool, sound []byte) (string, error) {
	e.opus, e.sound = opus, sound
	return "x", nil
}

// Opus goes to the daemon as it came, whatever is in it: koto-web looks at its
// size and nothing else. Any other type is samples, as before.
func TestVoiceOpus(t *testing.T) {
	s, _, code := testServer(t)
	h := s.handler()
	l := login(t, h, code)
	for _, c := range []struct {
		name, kind string
		size, code int
		opus       bool
	}{
		{"Opus", voiceOpus, 321, 200, true},
		{"nothing", voiceOpus, 0, 400, false},
		{"as long as it gets", voiceOpus, maxVoice, 200, true},
		{"too long", voiceOpus, maxVoice + 1, 413, false},
		{"samples of an older client", "application/octet-stream", 320, 200, false},
		{"no type", "", 320, 200, false},
		{"another type", voiceOpus + "; x=1", 321, 400, false},
	} {
		e := &opusEngine{}
		s.voice = e
		clear(s.voices)
		body := bytes.Repeat([]byte{0xf7}, c.size)
		r := voiceReq(l, bytes.NewReader(body))
		if c.kind != "" {
			r.Header.Set("Content-Type", c.kind)
		}
		if w := do(h, r); w.Code != c.code || e.opus != c.opus || w.Code == 200 && !bytes.Equal(e.sound, body) {
			t.Errorf("%s: %d, Opus %v, %d bytes", c.name, w.Code, e.opus, len(e.sound))
		}
	}
	s.voice = says("", errVoiceNoOpus)
	wantVoice(t, "an older daemon", do(h, voiceReq(l, samples(320))), 415, voiceAnswer{Reason: "no_opus"})
}

// The daemon hears by a bit of the byte count that it is Opus. One that does not
// know the bit says "too long", and koto-web asks for samples.
func TestVoiceSocketOpus(t *testing.T) {
	sound := []byte{3, 0, 1, 2, 3}
	daemon := func(knows bool) voiceSocket {
		return voiceDaemon(t, func(c net.Conn) {
			var n uint32
			if binary.Read(c, binary.LittleEndian, &n) != nil {
				return
			}
			if !knows && n > maxVoice {
				c.Write(voiceReply(voiceStTooLong, ""))
				return
			}
			b := make([]byte, n&^voiceOpusBit)
			io.ReadFull(c, b)
			if len(b) > 0 && (n&voiceOpusBit == 0 || !bytes.Equal(b, sound)) {
				t.Errorf("the daemon got count %#x and %v", n, b)
			}
			c.Write(voiceReply(voiceStOK, "said"))
		})
	}
	v := daemon(true)
	if text, err := v.Text(t.Context(), true, sound); text != "said" || err != nil || !v.Opus(t.Context()) || !v.Installed(t.Context()) {
		t.Errorf("a daemon with Opus: %q, %v", text, err)
	}
	v = daemon(false)
	if _, err := v.Text(t.Context(), true, sound); !errors.Is(err, errVoiceNoOpus) || v.Opus(t.Context()) || !v.Installed(t.Context()) {
		t.Errorf("a daemon without: %v", err)
	}
}
