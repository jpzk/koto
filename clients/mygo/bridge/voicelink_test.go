//go:build voicelink

package main

// The client's line of pieces against the real /voice, on made-up networks. It
// needs two modules: see voicelink.work for how to run it.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/voice"
)

// link is a phone's network with koto-web behind it. It is a ws.Fetcher.
type link struct {
	h       http.Handler
	login   loggedIn
	up      float64 // bits a second
	delay   time.Duration
	offline [2]time.Duration // from, to
	drop    map[int]float64  // try, from 1: the connection ends after this share
	lose    map[int]bool     // try: the answer does not arrive
	start   time.Time
	tries   int
	refused int // for the rate
}

var errLink = errors.New("network error")

func (l *link) down() bool {
	d := time.Since(l.start)
	return d >= l.offline[0] && d < l.offline[1]
}

// slowBody is a recording as it arrives. koto-web sets its deadline.
type slowBody struct {
	l        *link
	ctx      context.Context
	b        []byte
	end      int // the connection ends with this many bytes left
	deadline time.Time
	hangUp   func()
}

func (s *slowBody) Close() error { return nil }

func (s *slowBody) Read(p []byte) (int, error) {
	if len(s.b) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), len(s.b), 4096)
	select {
	case <-s.ctx.Done():
		return 0, s.ctx.Err()
	case <-time.After(time.Duration(float64(n) * 8 / s.l.up * float64(time.Second))):
	}
	if !s.deadline.IsZero() && time.Now().After(s.deadline) {
		return 0, os.ErrDeadlineExceeded
	}
	if s.l.down() || len(s.b) <= s.end {
		s.hangUp()
		return 0, io.ErrUnexpectedEOF
	}
	copy(p, s.b[:n])
	s.b = s.b[n:]
	return n, nil
}

type slowWriter struct {
	*httptest.ResponseRecorder
	body *slowBody
}

func (w slowWriter) SetReadDeadline(t time.Time) error { w.body.deadline = t; return nil }

func (l *link) Fetch(ctx context.Context, r ws.Request) (*ws.Response, error) {
	l.tries++
	try := l.tries
	time.Sleep(l.delay / 2)
	if l.down() {
		return nil, errLink
	}
	ctx, hangUp := context.WithCancel(ctx)
	defer hangUp()
	body := &slowBody{l: l, ctx: ctx, b: r.Body, end: -1, hangUp: hangUp}
	if share, ok := l.drop[try]; ok {
		body.end = int(share * float64(len(r.Body)))
	}
	q := httptest.NewRequestWithContext(ctx, r.Method, r.URL, body)
	q.ContentLength = int64(len(r.Body))
	q.Header.Set("Origin", testOrigin)
	q.Header.Set("Content-Type", r.ContentType)
	l.login.on(q)
	w := slowWriter{httptest.NewRecorder(), body}
	func() {
		defer func() { // as net/http does
			if e := recover(); e != nil && e != http.ErrAbortHandler {
				panic(e)
			}
		}()
		l.h.ServeHTTP(w, q)
	}()
	if w.Code == http.StatusTooManyRequests {
		l.refused++
	}
	time.Sleep(l.delay / 2)
	if ctx.Err() != nil || l.lose[try] || l.down() {
		return nil, errLink
	}
	return &ws.Response{StatusCode: w.Code, ContentLength: -1, Body: io.NopCloser(bytes.NewReader(w.Body.Bytes()))}, nil
}

// oneEngine works on one recording at a time, for all logins. It reads the
// numbers of the seconds that linkPiece writes.
type oneEngine struct {
	takes time.Duration
	taken chan struct{}
}

func (e *oneEngine) Installed(context.Context) bool { return true }

func (e *oneEngine) Opus(context.Context) bool { return true }

func (e *oneEngine) Text(ctx context.Context, opus bool, pcm []byte) (string, error) {
	select {
	case e.taken <- struct{}{}:
		defer func() { <-e.taken }()
	default:
		return "", errVoiceBusy
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(e.takes):
	}
	second := 2 * voice.Rate
	if opus {
		second = linkOpus
	}
	var s []string
	for ; len(pcm) > 0; pcm = pcm[min(len(pcm), second):] {
		s = append(s, fmt.Sprint("s", binary.LittleEndian.Uint16(pcm)))
	}
	return strings.Join(s, " "), nil
}

// linkOpus is how many bytes a second of speech has as Opus of 24 kbit/s, with
// the lengths of the packets: 2.8 to 3.1 kB were measured (docs/voice.md).
const linkOpus = 3100

// linkCoder is an encoder as far as size goes. It keeps the seconds' numbers.
type linkCoder struct{}

func (linkCoder) Code(_ context.Context, pcm []byte) (backend.VoiceSound, error) {
	b := make([]byte, len(pcm)/(2*voice.Rate)*linkOpus)
	for i := 0; i < len(b)/linkOpus; i++ {
		copy(b[i*linkOpus:], pcm[i*2*voice.Rate:][:2])
	}
	return backend.VoiceSound{Type: backend.VoiceOpus, Data: b}, nil
}

func linkPiece(from, to int) []byte {
	b := make([]byte, (to-from)*2*voice.Rate)
	for i := from; i < to; i++ {
		binary.LittleEndian.PutUint16(b[(i-from)*2*voice.Rate:], uint16(i))
	}
	return b
}

// Two minutes of talk in pieces of 10, 20 and 30 seconds, on the networks of
// issue #304: all of the text, in order and once, or one error and Retry. The
// wait after Send is logged.
func TestVoicePiecesOnNetworks(t *testing.T) {
	const talk = 120
	want := make([]string, talk)
	for i := range want {
		want[i] = fmt.Sprint("s", i)
	}
	mobile := func(kbit float64) *link { return &link{up: kbit * 1000, delay: 300 * time.Millisecond} }
	for _, c := range []struct {
		name string
		slow bool // too slow for samples: with them an error is right as well
		net  func(rnd *rand.Rand, e *oneEngine) *link
	}{
		{"wifi", false, func(*rand.Rand, *oneEngine) *link { return &link{up: 20e6, delay: 20 * time.Millisecond} }},
		{"64 kbit/s", true, func(*rand.Rand, *oneEngine) *link { return mobile(64) }},
		{"128 kbit/s", true, func(*rand.Rand, *oneEngine) *link { return mobile(128) }},
		{"256 kbit/s", false, func(*rand.Rand, *oneEngine) *link { return mobile(256) }},
		{"drops", false, func(rnd *rand.Rand, _ *oneEngine) *link {
			l := mobile(1000)
			l.drop = map[int]float64{1 + rnd.IntN(3): rnd.Float64(), 4 + rnd.IntN(2): rnd.Float64()}
			return l
		}},
		{"offline 20 s", false, func(rnd *rand.Rand, _ *oneEngine) *link {
			l, off := mobile(1000), time.Duration(5+rnd.IntN(115))*time.Second
			l.offline = [2]time.Duration{off, off + 20*time.Second}
			return l
		}},
		{"lost answer", false, func(rnd *rand.Rand, _ *oneEngine) *link {
			l := mobile(1000)
			l.lose = map[int]bool{1 + rnd.IntN(3): true, 4 + rnd.IntN(2): true}
			return l
		}},
		{"slow host", false, func(_ *rand.Rand, e *oneEngine) *link { e.takes = 45 * time.Second; return mobile(1000) }},
		{"busy host", false, func(rnd *rand.Rand, e *oneEngine) *link {
			e.taken <- struct{}{} // another login's
			time.AfterFunc(time.Duration(40+rnd.IntN(100))*time.Second, func() { <-e.taken })
			return mobile(1000)
		}},
	} {
		for i := range 6 {
			size, kind, coder := 10*(1+i%3), "samples", voice.Coder(nil)
			if i >= 3 {
				kind, coder = "Opus", linkCoder{}
			}
			var waits []string
			for seed := range uint64(4) {
				t.Run(fmt.Sprintf("%s/%s/%d s/%d", c.name, kind, size, seed), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						s, _, _ := testServer(t)
						s.auth.now = time.Now
						h := s.handler()
						e := &oneEngine{takes: 12 * time.Second, taken: make(chan struct{}, 1)}
						s.voice = e
						l := c.net(rand.New(rand.NewPCG(seed, 304)), e)
						l.h, l.login, l.start = h, login(t, h, s.auth.rotate()), time.Now()
						site := ws.Site{Fetch: l, Base: testOrigin, Secrets: ws.NewSecrets(nil)}
						turn := (&voice.Sender{Coder: coder, Post: site.Transcribe}).Turn
						type outcome struct {
							text string
							err  error
						}
						out := make(chan outcome, 8)
						k := (&voice.Line{}).Start(t.Context(), turn, func(text string, err error) { out <- outcome{text, err} })
						for at := 0; at < talk; at += size {
							time.Sleep(time.Duration(size) * time.Second)
							k.Add(linkPiece(at, at+size))
						}
						k.End()
						sent := time.Now()
						one := func() outcome {
							t.Helper()
							var o outcome
							select {
							case o = <-out:
							case <-time.After(time.Hour):
								t.Fatal("an endless wait")
							}
							return o
						}
						o := one()
						wait := time.Since(sent)
						if o.err != nil && c.slow && coder == nil && o.text == "" {
							waits = append(waits, fmt.Sprintf("error after %.0f s", wait.Seconds()))
							l.up = 20e6
							k.Retry()
							o = one()
						} else {
							waits = append(waits, fmt.Sprintf("%.0f s", wait.Seconds()))
						}
						if o.err != nil || o.text != strings.Join(want, " ") {
							t.Errorf("%v, text %q", o.err, o.text)
						}
						time.Sleep(time.Hour)
						if len(out) != 0 {
							t.Errorf("a second outcome: %+v", <-out)
						}
						if l.refused != 0 {
							t.Errorf("%d tries over the rate", l.refused)
						}
					})
				})
			}
			t.Logf("%-12s %-7s %d s pieces, wait after Send: %s", c.name, kind, size, strings.Join(waits, ", "))
		}
	}
}
