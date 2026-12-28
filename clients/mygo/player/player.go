// Package player plays the bridge's videos in a browser's video element.
//
// The element's address needs a ticket (ws.Site.VideoURL), and tickets end
// before videos do: after some minutes, and with the koto-web process. The
// player's next request, after a seek or a long pause, is then refused and the
// element gives up. The Player gets a new ticket, loads the video again and
// goes on where it was, playing or paused.
package player

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/shell"
)

// Element is a video element in the page. All calls are on the UI thread.
type Element interface {
	// Open makes a new element without a source, closing the last one. on runs
	// on the UI thread with its events, never after the next Open or Close.
	Open(on func(Event))
	// Load gives it a source, from the start. It then no longer plays.
	Load(src string)
	// State is what it does now; Failed is not set.
	State() shell.VideoState
	Play()
	Pause()
	// Seek before the source is known is where it will start.
	Seek(to time.Duration)
	Mute(on bool)
	Place(box, clip ui.Rect, zoom float32)
	Hide()
	Close()
}

// Event is what an Element tells.
type Event int

const (
	Changed Event = iota // its State
	Loaded               // length and size of the source are known
	Broke                // it gave up on the source
)

const (
	askTimeout = 20 * time.Second // one question to the bridge
	// maxRenewals bounds the reloads of one video in renewalSpan, so that a
	// source that breaks each time does not go round for ever.
	maxRenewals = 3
	renewalSpan = time.Minute
)

// restartWaits are the pauses between the tries to reach a bridge that does
// not answer, while a video is open: a restart takes some seconds.
var restartWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

// Player is the shell.VideoPlayer over an Element.
type Player struct {
	Element
	site ws.Site
	post func(func())
	cur  *playing // nil while nothing is open
}

// playing is one open video.
type playing struct {
	group, path string
	changed     func(shell.VideoState)
	ctx         context.Context // ends with Close
	stop        func()
	src         string
	// last is the last state of a working source. While there is none (away),
	// it is what the user sees and changes, and what the next source takes over.
	last     shell.VideoState
	away     bool
	asking   bool // away, and the next source is not there yet
	renewals int  // since
	since    time.Time
}

// New returns a player of site's videos in el. post runs a func on the UI
// thread.
func New(site ws.Site, el Element, post func(func())) *Player {
	return &Player{Element: el, site: site, post: post}
}

func (p *Player) Open(group, path string, changed func(shell.VideoState)) {
	p.Close()
	v := &playing{group: group, path: path, changed: changed, last: shell.VideoState{Playing: true}, away: true, asking: true}
	v.ctx, v.stop = context.WithCancel(context.Background())
	p.cur = v
	p.Element.Open(func(e Event) {
		if p.cur == v {
			p.event(v, e)
		}
	})
	// The ticket comes after the event of the tap. Playing the still empty
	// element inside it is what lets the browser start the sound later.
	p.Element.Play()
	go p.load(v, false)
}

func (p *Player) Close() {
	if p.cur != nil {
		p.cur.stop()
		p.cur = nil
		p.Element.Close()
	}
}

// tell reports the state: the element's, or while it has no source the last.
func (p *Player) tell(v *playing) {
	now := p.State()
	if v.away {
		v.last.Muted = now.Muted
		v.last.Waiting = v.last.Playing
	} else {
		v.last = now
	}
	v.changed(v.last)
}

func (p *Player) event(v *playing, e Event) {
	switch {
	case e == Broke:
		if !v.asking {
			p.broke(v)
		}
		return
	case e == Loaded && v.away && !v.asking:
		v.away = false
		// It starts there by itself if the browser took the Seek of load.
		if d := p.State().Pos - v.last.Pos; d < -time.Second || d > time.Second {
			p.Element.Seek(v.last.Pos)
		}
	}
	p.tell(v)
}

// broke finds out why the element gave up, and starts again if only the
// address was at fault or the bridge is away for the moment.
func (p *Player) broke(v *playing) {
	begun, src := v.last.Ready, v.src
	v.away, v.asking = true, true
	if now := time.Now(); now.Sub(v.since) > renewalSpan {
		v.since, v.renewals = now, 0
	}
	v.renewals++
	again := v.renewals <= maxRenewals
	p.tell(v)
	go func() {
		ctx, cancel := context.WithTimeout(v.ctx, askTimeout)
		status, text := p.site.ProbeVideo(ctx, src)
		cancel()
		if again && (status == 401 || begun && unreachable(status)) {
			p.load(v, begun)
			return
		}
		p.fail(v, status, text, begun)
	}()
}

// unreachable: no answer, or a proxy's in front of the bridge.
func unreachable(status int) bool { return status == 0 || status == 502 }

// load gets an address and gives it to the element. With wait it bears with a
// bridge that is away. Not on the UI thread.
func (p *Player) load(v *playing, wait bool) {
	for try := 0; ; try++ {
		ctx, cancel := context.WithTimeout(v.ctx, askTimeout)
		src, status, err := p.site.VideoURL(ctx, v.group, v.path)
		cancel()
		if err == nil {
			p.on(v, func() {
				v.src, v.asking = src, false
				p.Element.Load(src)
				if v.last.Pos > 0 {
					p.Element.Seek(v.last.Pos)
				}
				if v.last.Playing {
					p.Element.Play()
				} else { // the Play of Open may still stand
					p.Element.Pause()
				}
			})
			return
		}
		if !wait || !unreachable(status) || try == len(restartWaits) {
			p.fail(v, status, "", false)
			return
		}
		select {
		case <-v.ctx.Done():
			return
		case <-time.After(restartWaits[try]):
		}
	}
}

func (p *Player) fail(v *playing, status int, text string, begun bool) {
	p.on(v, func() {
		v.last.Failed = shell.VideoFailure(status, text, begun)
		p.tell(v)
	})
}

// on runs fn on the UI thread if v is still open.
func (p *Player) on(v *playing, fn func()) {
	p.post(func() {
		if p.cur == v {
			fn()
		}
	})
}

func (p *Player) Play() { p.set(p.Element.Play, func(st *shell.VideoState) { st.Playing = true }) }

func (p *Player) Pause() { p.set(p.Element.Pause, func(st *shell.VideoState) { st.Playing = false }) }

func (p *Player) Seek(to time.Duration) {
	p.set(func() { p.Element.Seek(to) }, func(st *shell.VideoState) { st.Pos, st.Ended = to, false })
}

// set does what the user asked: to the element, whose events tell, and to the
// state the next source takes over, should this one be gone.
func (p *Player) set(do func(), note func(*shell.VideoState)) {
	v := p.cur
	if v == nil {
		return
	}
	note(&v.last)
	if !v.asking {
		do()
	}
	if v.away {
		p.tell(v)
	}
}
