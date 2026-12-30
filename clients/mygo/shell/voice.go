package shell

// voice.go: voice messages (docs/DESIGN.md, "Voice messages"). Holding the
// send button records, letting go turns it into text in the operator's own
// koto-web and sends that. What the platform does is behind Microphone; all
// else is here, for every platform. voiceview.go draws it.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
	"koto/clients/mygo/voice"
)

// Microphone is the platform's microphone.
type Microphone interface {
	// Open turns the microphone on and tells on what comes of it, one event
	// after the other, never from within Open. It does not block. close turns
	// it off, also while the user is still being asked; it may be called more
	// than once, and from any goroutine.
	Open(on func(MicEvent)) (close func())
}

// MicEvent is what a microphone tells: first MicOpen, then MicSound until it
// is closed. MicFailed ends it at any time.
type MicEvent struct {
	Kind  MicKind
	Rate  int       // MicOpen: samples a second
	Sound []float32 // MicSound: one channel, -1 to 1
	Err   MicError  // MicFailed
}

// MicKind is the kind of a MicEvent.
type MicKind int

// The kinds.
const (
	// MicAsking: the platform asks the user for permission. That ends a hold,
	// whose finger is needed for the answer.
	MicAsking MicKind = iota
	MicOpen
	MicSound
	MicFailed
)

// MicError is why there is no sound.
type MicError string

// The reasons.
const (
	MicDenied   MicError = "denied"
	MicMissing  MicError = "missing"
	MicInsecure MicError = "insecure"
	MicLost     MicError = "lost"
)

func (e MicError) Error() string {
	switch e {
	case MicDenied:
		return "The microphone is blocked. Allow it in the settings for this app or page, then hold again."
	case MicMissing:
		return "No microphone found."
	case MicInsecure:
		return "The microphone needs a secure page: open koto over https or on localhost."
	}
	return "The microphone stopped. Hold to try again."
}

const (
	// holdTime is how long the button is held before it records; shorter is a tap.
	holdTime = 250 * time.Millisecond
	// slideCancel and slideLock are how far, in DIPs, the finger slides from
	// where it landed: left to cancel, up to lock.
	slideCancel, slideLock = 80, 64
	// micWait is how long a microphone may take to open.
	micWait = 10 * time.Second
	// barTime is the sound one bar shows.
	barTime = 100 * time.Millisecond
	// hintTime is how long a hint stays.
	hintTime = 4 * time.Second
	// echoWait is how long a sent text waits for its message to come.
	echoWait = time.Minute
)

// voiceState is all there is about voice messages.
type voiceState struct {
	mic Microphone // nil: the platform has none
	on  bool       // koto-web has an engine

	// The press on the send button.
	held    bool
	spent   bool // it did what it does: the rest of it does nothing
	pointer bool // the click to come is a finger's or a mouse's
	built   bool // the button was in the last frame
	at      time.Time
	from    ui.Point
	fingers map[uint64]bool // on the screen as it began

	rec    *recording
	notes  []*voiceNote // in the order they were spoken
	notesN int

	hint      string // for a while, above the message box
	hintBad   bool
	hintUntil time.Time
}

// recording is a voice message being spoken.
type recording struct {
	ref    Ref
	since  time.Time
	locked bool // it goes on without the finger
	asking bool // the platform asks for permission
	over   bool // the question ended the hold: the answer starts nothing
	sound  *voice.Recording
	opened time.Time
	bars   []float32
	close  func()
}

type noteState int

const (
	noteWaiting noteState = iota // for the note before it
	noteTurning                  // into text
	noteSending
	noteSent // its message has not come yet
	noteFailed
)

// voiceNote is a spoken message on its way, at the user's side of the chat. The
// sound is in memory only, until there is a text.
type voiceNote struct {
	id     int
	ref    Ref
	state  noteState
	pcm    []byte
	bars   []float32
	text   string
	why    string
	retry  bool
	cancel context.CancelFunc
	sentAt time.Time
}

// SetMicrophone gives the app the platform's microphone; nil: none.
func (a *App) SetMicrophone(m Microphone) { a.voice.mic = m }

// voiceReady: the send button records when held.
func (a *App) voiceReady() bool { return a.voice.mic != nil && a.voice.on && a.hasSel }

// probeVoice asks koto-web whether it has an engine. Without an answer things
// stay as they are.
func (a *App) probeVoice() {
	be, ok := a.be.(backend.VoiceBackend)
	if !ok {
		return
	}
	ctx := a.ctx
	go func() {
		if on, err := be.Voice(ctx); err == nil {
			a.post(func() { a.voice.on = on })
		}
	}()
}

// ---- the button ----

// voicePress follows the press on send button b, once a frame. used: this
// frame's click belongs to it, and is no tap.
func (a *App) voicePress(c *ui.Context, b ui.Element) (used bool) {
	v := &a.voice
	v.built = true
	btn, down := b.PressedButton()
	down = down && btn == 0
	// Only a release that is seen counts. A finger the system takes away just
	// stops pressing, PressCanceled does not tell (mygo 0.11.1).
	_, _, slid := b.DragEnded()
	released := slid || b.Clicked()
	x, y, _ := b.PointerPosition()
	at := ui.Point{X: x, Y: y}
	switch {
	case down && !v.held:
		if v.rec != nil && v.rec.over { // a question nobody answered
			a.dropVoice()
		}
		v.held, v.spent, v.at, v.from, v.fingers = true, false, c.Now(), at, nil
		v.hint = ""
		c.After(holdTime)
	case down && !v.spent:
		if v.rec == nil {
			if wait := holdTime - c.Now().Sub(v.at); wait > 0 {
				c.After(wait)
				return false
			}
			a.record(c, false)
		}
		a.slide(at)
	case !down && v.held:
		v.held = false
		switch {
		case v.spent:
			return true
		case v.rec == nil:
			// A tap, unless a frame that came late kept a hold from
			// recording: that must not send the text.
			if c.Now().Sub(v.at) < 2*holdTime || !released {
				return false
			}
			a.voiceHint(c, "Hold to talk", false)
			return true
		case v.rec.locked: // before this press: a tap ends it
			return false
		case !released:
			a.dropVoice()
			return true
		}
		if a.slide(at); v.rec != nil && !v.rec.locked {
			a.finishVoice(c)
		}
		return true
	}
	return v.held
}

// slide has the finger at p: far enough left cancels, up locks.
func (a *App) slide(p ui.Point) {
	v := &a.voice
	if v.rec == nil || v.rec.locked || v.rec.over {
		return
	}
	left, up := v.from.X-p.X, v.from.Y-p.Y
	switch {
	case left >= slideCancel && left >= up:
		a.dropVoice()
	case up >= slideLock:
		v.spent, v.rec.locked = true, true
	}
}

// voiceSend is the send button b while voice messages are on: held it records,
// and a click does what the button does. The keyboard and a screen reader cannot
// hold it: with nothing typed their click records without a finger.
func (a *App) voiceSend(c *ui.Context, b ui.Element) {
	v := &a.voice
	b.ObserveInput(func(ev ui.InputEvent) {
		switch ev.Kind {
		case ui.InputPointerDown:
			v.pointer = true
		case ui.InputKeyDown:
			v.pointer = false
		}
	})
	used, clicked, finger := a.voicePress(c, b), b.Clicked(), v.pointer
	if !v.held {
		v.pointer = false
	}
	if used || !clicked {
		return
	}
	switch {
	case a.voice.rec != nil:
		if a.voice.rec.locked {
			a.finishVoice(c)
		}
	case a.canSubmit():
		a.submit()
	case finger:
		a.voiceHint(c, "Hold to talk", false)
	default:
		a.record(c, true)
	}
}

func (a *App) voiceHint(c *ui.Context, text string, bad bool) {
	v := &a.voice
	v.hint, v.hintBad, v.hintUntil = text, bad, c.Now().Add(hintTime)
	if bad {
		v.hintUntil = c.Now().Add(2 * hintTime)
	}
	c.Announce(text)
	c.AnimationFrame()
}

// ---- the recording ----

// record opens the microphone for a message to the selected session. UI thread.
func (a *App) record(c *ui.Context, locked bool) {
	v := &a.voice
	if v.rec != nil || !a.voiceReady() {
		return
	}
	r := &recording{ref: a.selected, since: c.Now(), locked: locked}
	v.rec, v.hint = r, ""
	off := sync.OnceFunc(v.mic.Open(func(ev MicEvent) { a.post(func() { a.micEvent(r, ev) }) }))
	stop := context.AfterFunc(a.ctx, off) // logged out
	r.close = func() { stop(); off() }
	c.Announce("Recording")
}

// micEvent is news of r's microphone. UI thread.
func (a *App) micEvent(r *recording, ev MicEvent) {
	v := &a.voice
	if v.rec != r {
		return // closed already
	}
	say := func(text string, bad bool) {
		a.dropVoice()
		v.hint, v.hintBad, v.hintUntil = text, bad, time.Time{} // from the next frame on
	}
	switch ev.Kind {
	case MicAsking:
		r.asking, r.over = true, !r.locked
		v.spent = true
	case MicOpen:
		if r.over {
			say("Hold to talk", false)
			return
		}
		s, err := voice.NewRecording(ev.Rate)
		if err != nil {
			say(MicMissing.Error(), true)
			return
		}
		r.asking, r.sound = false, s
	case MicSound:
		if r.sound == nil {
			return
		}
		r.sound.Add(ev.Sound)
		i := int(r.sound.Len() / barTime)
		for len(r.bars) <= i {
			r.bars = append(r.bars, 0)
		}
		r.bars[i] = max(r.bars[i], float32(voice.Level(ev.Sound)))
		if r.sound.Full() {
			a.endVoice()
		}
	case MicFailed:
		say(ev.Err.Error(), true)
	}
}

// dropVoice ends the recording and forgets it, and the press with it: a finger
// still down does not start another. UI thread.
func (a *App) dropVoice() {
	a.voice.spent = true
	if r := a.voice.rec; r != nil {
		a.voice.rec = nil
		r.close()
	}
}

// finishVoice ends the recording and sends it on.
func (a *App) finishVoice(c *ui.Context) {
	a.endVoice()
	c.AnimationFrame()
}

// endVoice makes a message of the recording, or says why there is none. UI thread.
func (a *App) endVoice() {
	v := &a.voice
	r := v.rec
	if r == nil {
		return
	}
	a.dropVoice()
	pcm, err := []byte(nil), voice.ErrShort
	if r.sound != nil {
		pcm, err = r.sound.Samples()
	}
	if errors.Is(err, voice.ErrShort) {
		v.hint, v.hintBad, v.hintUntil = "Too short. Hold the button while you talk.", false, time.Time{}
		return
	}
	v.notesN++
	n := &voiceNote{id: v.notesN, ref: r.ref, pcm: pcm, bars: r.bars}
	if err != nil {
		n.pcm, n.state, n.why = nil, noteFailed, "Nothing heard. Is the microphone muted?"
	}
	v.notes = append(v.notes, n)
	a.chatScroll.toEnd() // where it shows
	a.deskChat.toEnd()
	a.nextNote()
}

// voiceTick runs once a frame, before the message box is built.
func (a *App) voiceTick(c *ui.Context) {
	v := &a.voice
	built := v.built
	v.built = false
	if !built { // another screen took the button away
		v.held = false
		a.dropVoice()
	}
	if v.held && !v.spent && (v.rec == nil || !v.rec.locked) && a.newFinger(c) {
		a.dropVoice()
	}
	if r := v.rec; r != nil {
		if r.sound != nil && r.opened.IsZero() {
			r.opened = c.Now()
		}
		switch {
		case !a.hasSel || a.selected != r.ref:
			a.dropVoice()
		case c.Shortcut(0, ui.KeyEscape):
			a.dropVoice()
		case r.asking:
		case c.WindowHidden():
			a.dropVoice()
		case r.sound == nil && c.Now().Sub(r.since) > micWait:
			a.dropVoice()
			a.voiceHint(c, MicLost.Error(), true)
		case r.sound != nil && c.Now().Sub(r.opened) > voice.Max+2*time.Second:
			// The sound comes slower than the clock runs.
			a.endVoice()
		default:
			c.After(time.Second)
		}
	}
	if v.hint != "" {
		if v.hintUntil.IsZero() {
			a.voiceHint(c, v.hint, v.hintBad)
		}
		if left := v.hintUntil.Sub(c.Now()); left > 0 {
			c.After(left)
		} else {
			v.hint = ""
		}
	}
	a.tidyNotes(c)
}

// newFinger: another finger landed since the press began.
func (a *App) newFinger(c *ui.Context) bool {
	v := &a.voice
	first := v.fingers == nil
	if first {
		v.fingers = map[uint64]bool{}
	}
	for _, t := range c.Root().Touches() {
		if first {
			v.fingers[t.ID] = true
		} else if !v.fingers[t.ID] {
			return true
		}
	}
	return false
}

// ---- the messages ----

// nextNote takes on the first note that waits, one at a time: koto-web turns
// one recording of a login into text, and they are sent as they were spoken.
// UI thread.
func (a *App) nextNote() {
	var n *voiceNote
	for _, o := range a.voice.notes {
		switch {
		case o.state == noteTurning || o.state == noteSending:
			return
		case o.state == noteWaiting && n == nil:
			n = o
		}
	}
	if n == nil {
		return
	}
	if n.text != "" {
		a.sendNote(n)
		return
	}
	be, ok := a.be.(backend.VoiceBackend)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	n.state, n.cancel = noteTurning, cancel
	pcm := n.pcm
	go func() {
		text, err := be.Transcribe(ctx, pcm)
		a.post(func() {
			gone := ctx.Err() != nil // canceled, or logged out
			cancel()
			if gone || !slices.Contains(a.voice.notes, n) {
				return
			}
			if text = strings.TrimSpace(text); err == nil && text == "" {
				err = backend.VoiceNothing
			}
			if err != nil {
				n.state = noteFailed
				n.why, n.retry = voiceWhy(err)
				if !n.retry {
					n.pcm = nil
				}
				a.nextNote()
				return
			}
			n.text, n.pcm = text, nil
			a.sendNote(n)
		})
	}()
}

// sendNote sends n's text as a typed message goes, but leaves the message box
// alone: it steers the running turn, or waits for it. UI thread.
func (a *App) sendNote(n *voiceNote) {
	n.state = noteSending
	ch := a.chats[n.ref]
	steer := ch != nil && a.subRef == n.ref && ch.turn == backend.TurnRunning
	go func() {
		send := func(ctx context.Context, g, s, text string) error { return a.be.Send(ctx, g, s, text, nil) }
		if steer {
			send = a.be.Steer
		}
		err := send(a.ctx, n.ref.Group, n.ref.Session, n.text)
		a.post(func() {
			// Its message may have come first: then it is done.
			n.state, n.sentAt = noteSent, time.Time{}
			if err != nil {
				n.state, n.why, n.retry = noteFailed, "Not sent: "+err.Error(), true
				a.tel.fail(telemetry.SendFailed, err)
			}
			a.nextNote()
		})
	}()
}

// voiceWhy words why there is no text, and whether trying again may help.
func voiceWhy(err error) (string, bool) {
	var e backend.VoiceError
	if !errors.As(err, &e) {
		return "Could not reach koto: " + err.Error(), true
	}
	switch e {
	case backend.VoiceNothing:
		return "Nothing heard.", false
	case backend.VoiceTooLong:
		return "Too long.", false
	case backend.VoiceNotInstalled:
		return "This koto cannot turn speech into text.", false
	case backend.VoiceBusy:
		return "Another recording is being turned into text.", true
	case backend.VoiceRate:
		return "Too many voice messages at once. Wait a minute.", true
	case backend.VoiceTimeout:
		return "That took too long.", true
	}
	return "That did not work.", true
}

func (a *App) retryNote(n *voiceNote) {
	if n.state == noteFailed && n.retry {
		n.state, n.why, n.retry = noteWaiting, "", false
		a.nextNote()
	}
}

// removeNote is Cancel, or Dismiss. What is on its way to the session stays.
func (a *App) removeNote(n *voiceNote) {
	if n.state == noteSending || n.state == noteSent {
		return
	}
	if n.cancel != nil {
		n.cancel()
	}
	a.dropNote(n)
	a.nextNote()
}

func (a *App) dropNote(n *voiceNote) {
	a.voice.notes = slices.DeleteFunc(a.voice.notes, func(o *voiceNote) bool { return o == n })
}

// voiceEcho: the message it came in as has the bars of the note that was
// spoken, which goes. UI thread.
func (a *App) voiceEcho(ch *chat, it *item) {
	if it.Role != backend.RoleUser {
		return
	}
	for _, n := range a.voice.notes {
		if (n.state == noteSending || n.state == noteSent) && a.chats[n.ref] == ch && strings.TrimSpace(it.Text) == n.text {
			it.voice = n.bars
			a.dropNote(n)
			return
		}
	}
}

// noteQueued: n's text is in the list of prompts that wait, which shows it.
func noteQueued(ch *chat, n *voiceNote) bool {
	if n.state != noteSent && n.state != noteSending {
		return false
	}
	is := func(q backend.Queued) bool {
		return q.Text == n.text || q.Cut && q.Text != "" && strings.HasPrefix(n.text, q.Text)
	}
	return slices.ContainsFunc(ch.queue.list, is) || ch.queue.start != nil && is(*ch.queue.start)
}

// chatNotes are the notes that show in ch.
func (a *App) chatNotes(ch *chat) (out []*voiceNote) {
	for _, n := range a.voice.notes {
		if a.chats[n.ref] == ch && !noteQueued(ch, n) {
			out = append(out, n)
		}
	}
	return out
}

// tidyNotes lets go of sent notes whose message does not come under their own
// text, as a daemon may change it.
func (a *App) tidyNotes(c *ui.Context) {
	for _, n := range slices.Clone(a.voice.notes) {
		if n.state != noteSent {
			continue
		}
		ch := a.chats[n.ref]
		if n.sentAt.IsZero() || ch != nil && noteQueued(ch, n) {
			n.sentAt = c.Now()
		}
		left := echoWait - c.Now().Sub(n.sentAt)
		if left <= 0 {
			a.dropNote(n)
			continue
		}
		c.After(left)
	}
}

func (a *App) snapVoice() *SnapVoice {
	v := &a.voice
	if !a.voiceReady() {
		return nil
	}
	s := &SnapVoice{Hint: v.hint, Notes: []string{}}
	if r := v.rec; r != nil {
		s.Recording, s.Locked = true, r.locked
		if r.sound != nil {
			s.Seconds = r.sound.Len().Seconds()
		}
	}
	for _, n := range v.notes {
		s.Notes = append(s.Notes, [...]string{"waiting", "turning", "sending", "sent", "failed: " + n.why}[n.state])
	}
	return s
}
