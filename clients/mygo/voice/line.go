package voice

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"koto/clients/mygo/backend"
)

// Coder makes Opus of a piece's samples (Rate, 16 bit little endian), see
// Opus. With an error the piece goes as samples.
type Coder interface {
	Code(ctx context.Context, pcm []byte) (backend.VoiceSound, error)
}

// Turner turns one piece into text, once. A backend.VoiceError says why not;
// any other error is the network's.
type Turner func(ctx context.Context, pcm []byte) (string, error)

const (
	// tryTime ends a try that hangs: koto-web's minute for the upload, its 90 s
	// for the engine, and some for the way.
	tryTime = 160 * time.Second
	// patience is how long after the last word, or after the last piece that
	// went well, a piece is tried again. Before End it is longer than anybody
	// talks: a recording left lying must not ask for ever.
	patience     = 3 * time.Minute
	talkPatience = 10 * time.Minute
	// hostTries is how often a piece is given to an engine that fails on it.
	hostTries = 3
	// koto-web takes 12 pieces of a login in a minute. A few are left for
	// another tab.
	maxTries  = 10
	triesPer  = 61 * time.Second
	ratePause = 15 * time.Second
	busyPause = 6 * time.Second // the engine takes 12 s and more for a piece
)

// pauses are between tries. The last one repeats.
var pauses = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second}

// Line has recordings turned into text piece by piece, one at a time and in the
// order they were spoken, as the host works on one. It keeps the sound of a
// piece until its text is there. The zero value is ready.
type Line struct {
	// For tests; zero: the values above.
	Pauses   []time.Duration
	Patience time.Duration

	mu    sync.Mutex
	talks []*Talk // with something left to do, or failed
	busy  bool    // work runs
	tries []time.Time
}

// Talk is one recording on its way to one text.
type Talk struct {
	l      *Line
	ctx    context.Context
	cancel context.CancelFunc
	turn   Turner
	done   func(text string, err error)
	kick   chan struct{} // ends a pause between tries

	// Under l.mu.
	pieces []*piece
	ended  bool
	failed error
	since  time.Time // patience counts from here
}

type piece struct {
	pcm  []byte // nil: turned into text
	text string
	host int // how often the engine failed on it
}

// Start begins a recording. done is told how it ended, from another goroutine:
// once after End, and once more after each Retry; never after Cancel. The text
// is whole or there is an error, never a part.
func (l *Line) Start(ctx context.Context, turn Turner, done func(text string, err error)) *Talk {
	ctx, cancel := context.WithCancel(ctx)
	t := &Talk{l: l, ctx: ctx, cancel: cancel, turn: turn, done: done, kick: make(chan struct{}, 1), since: time.Now()}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.talks = append(l.talks, t)
	return t
}

// Add gives the next piece. One in which nobody speaks, nil, is left out.
func (t *Talk) Add(pcm []byte) {
	if len(pcm) == 0 {
		return
	}
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	if !t.ended {
		t.pieces = append(t.pieces, &piece{pcm: pcm})
		t.l.wake()
	}
}

// End says that there are no more pieces. What failed so far is tried again.
func (t *Talk) End() { t.again(true) }

// Retry tries again after an error, only what has no text yet.
func (t *Talk) Retry() { t.again(false) }

func (t *Talk) again(end bool) {
	l := t.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.ended && t.failed == nil {
		return // it is at it, or done
	}
	if !end && !t.ended {
		return
	}
	t.ended, t.failed, t.since = true, nil, time.Now()
	for _, p := range t.pieces {
		p.host = 0
	}
	select {
	case t.kick <- struct{}{}:
	default:
	}
	l.wake()
}

// Cancel forgets the sound and the texts and stops what runs.
func (t *Talk) Cancel() {
	t.cancel()
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	t.pieces = nil
	t.l.drop(t)
}

// Kick tries again at once what waits for its next try: the network is back.
func (l *Line) Kick() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, t := range l.talks {
		select {
		case t.kick <- struct{}{}:
		default:
		}
	}
}

func (l *Line) drop(t *Talk) {
	l.talks = slices.DeleteFunc(l.talks, func(o *Talk) bool { return o == t })
}

// wake has the work done, by one goroutine. l.mu is held.
func (l *Line) wake() {
	if !l.busy {
		l.busy = true
		go l.work()
	}
}

func (l *Line) work() {
	for {
		l.mu.Lock()
		t, p := l.next()
		if t == nil {
			l.busy = false
			l.mu.Unlock()
			return
		}
		if p == nil { // it has all its texts
			l.drop(t)
			var said []string
			for _, p := range t.pieces {
				if p.text != "" {
					said = append(said, p.text)
				}
			}
			l.mu.Unlock()
			if len(said) == 0 {
				t.tell("", backend.VoiceNothing)
			} else {
				t.tell(strings.Join(said, " "), nil)
			}
			continue
		}
		pcm := p.pcm
		l.mu.Unlock()

		text, err := l.turnPiece(t, p, pcm)

		l.mu.Lock()
		if t.ctx.Err() != nil {
			l.drop(t)
			l.mu.Unlock()
			continue
		}
		failed := false
		if err == nil {
			p.text, p.pcm, t.since = strings.TrimSpace(text), nil, time.Now()
		} else {
			// While the user still talks nobody is told: End tries again.
			t.failed, failed = err, t.ended
		}
		l.mu.Unlock()
		if failed {
			t.tell("", err)
		}
	}
}

func (t *Talk) tell(text string, err error) {
	if t.ctx.Err() == nil {
		t.done(text, err)
	}
}

// next is the first piece without a text; without a piece, a recording that is
// done. l.mu is held.
func (l *Line) next() (*Talk, *piece) {
	for _, t := range l.talks {
		if t.failed != nil {
			continue
		}
		for _, p := range t.pieces {
			if p.pcm != nil {
				return t, p
			}
		}
		if t.ended {
			return t, nil
		}
	}
	return nil, nil
}

// turnPiece tries until there is a text, or no point in trying.
func (l *Line) turnPiece(t *Talk, p *piece, pcm []byte) (string, error) {
	for n := 0; ; n++ {
		if err := l.slot(t.ctx); err != nil {
			return "", err
		}
		// What asked for a try before this one has it now.
		select {
		case <-t.kick:
		default:
		}
		ctx, cancel := context.WithTimeout(t.ctx, tryTime)
		text, err := t.turn(ctx, pcm)
		late := ctx.Err() != nil
		cancel()
		switch {
		case t.ctx.Err() != nil:
			return "", t.ctx.Err()
		case err == nil, errors.Is(err, backend.VoiceNothing):
			// Nobody says anything in it, whatever the client took for a voice.
			return text, nil
		case late && errors.Is(err, context.DeadlineExceeded):
			err = backend.VoiceTimeout
		}
		wait := l.pause(n)
		switch {
		case errors.Is(err, backend.VoiceTooLong), errors.Is(err, backend.VoiceNotInstalled), errors.Is(err, backend.VoiceLogin):
			return "", err
		case errors.Is(err, backend.VoiceFailed), errors.Is(err, backend.VoiceTimeout):
			l.mu.Lock()
			p.host++
			over := p.host >= hostTries
			l.mu.Unlock()
			if over {
				return "", err
			}
		case errors.Is(err, backend.VoiceRate):
			wait = max(wait, l.least(ratePause))
		case errors.Is(err, backend.VoiceBusy):
			wait = max(wait, l.least(busyPause))
		}
		l.mu.Lock()
		most := talkPatience
		if t.ended {
			most = l.patience()
		}
		over := time.Since(t.since)+wait > most
		l.mu.Unlock()
		if over {
			return "", err
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-t.kick:
			n = -1
		case <-t.ctx.Done():
		}
		timer.Stop()
	}
}

func (l *Line) pause(n int) time.Duration {
	p := l.Pauses
	if p == nil {
		p = pauses
	}
	return p[min(n, len(p)-1)]
}

// least is d, but for tests with pauses of their own.
func (l *Line) least(d time.Duration) time.Duration {
	if l.Pauses != nil {
		return 0
	}
	return d
}

func (l *Line) patience() time.Duration {
	if l.Patience > 0 {
		return l.Patience
	}
	return patience
}

// slot waits until one more try fits into what koto-web allows. Only work
// calls it.
func (l *Line) slot(ctx context.Context) error {
	for {
		now := time.Now()
		l.tries = slices.DeleteFunc(l.tries, func(at time.Time) bool { return now.Sub(at) >= triesPer })
		if len(l.tries) < maxTries {
			if ctx.Err() == nil {
				l.tries = append(l.tries, now)
			}
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(triesPer - now.Sub(l.tries[0])):
		}
	}
}
