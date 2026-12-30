// Package telemetry counts what the client does and how long it takes, and
// sends it in batches to koto-web, which passes it to the operator's own daemon
// (#288). docs/client-telemetry.md lists every name.
//
// It never has a text: a caller gives a name of this package and a number, so
// no prompt, session or file name, address or secret can get in. A crash is its
// kind and its stack (crash.go), not the message of the panic.
//
// It costs a frame a few additions under a lock, no allocation and no message.
// All methods are safe on a nil Collector, which does nothing, and for
// concurrent use.
package telemetry

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// name is an enum of protocol/koto.proto: the values below are its names, so
// the wire has names and not numbers.
type (
	// Doing is what the client did during a frame.
	Doing uint8
	// What is a measured value.
	What uint8
	// Event is an error or a warning.
	Event uint8
)

const (
	Idle Doing = iota
	Scrolling
	Typing
	Streaming
	Opening
	doings
)

var doingNames = [doings]string{"IDLE", "SCROLLING", "TYPING", "STREAMING", "OPENING"}

const (
	Start         What = iota // start until usable
	SessionOpen               // first show of a session until its messages are there
	SessionSwitch             // the same for one shown before
	Send                      // sending until the message shows
	Reconnect                 // connection lost until it is back
	heap
	gcPause
	gcRuns
	whats
)

var whatNames = [whats]string{"START", "SESSION_OPEN", "SESSION_SWITCH", "SEND", "RECONNECT", "HEAP", "GC_PAUSE", "GC_RUNS"}

const (
	LoadFailed Event = iota
	SubscribeFailed
	SendFailed
	InterruptFailed
	ImageFailed
	VideoFailed
	FileFailed
	ConfigFailed
	SessionFailed
	DaemonError
	LinkLost
	LoggedOut
	events
)

var eventNames = [events]string{"LOAD_FAILED", "SUBSCRIBE_FAILED", "SEND_FAILED", "INTERRUPT_FAILED", "IMAGE_FAILED",
	"VIDEO_FAILED", "FILE_FAILED", "CONFIG_FAILED", "SESSION_FAILED", "DAEMON_ERROR", "LINK_LOST", "LOGGED_OUT"}

// bounds are the upper borders of the frame buckets in ms, as in koto.proto.
var bounds = [...]float64{1, 2, 4, 8, 16, 33, 50, 100, 250}

// chats are the size of the open chat, as a range (chatRange).
var chats = [...]string{"NONE", "UNDER_100", "UNDER_1000", "UNDER_5000", "FROM_5000"}

func chatRange(messages int) int {
	switch {
	case messages <= 0:
		return 0
	case messages < 100:
		return 1
	case messages < 1000:
		return 2
	case messages < 5000:
		return 3
	}
	return 4
}

const (
	firstBatch = 10 * time.Second // after the start
	batchEvery = time.Minute
	sendWait   = 20 * time.Second

	// The daemon refuses a batch over its limits (protocol/clientcheck), so
	// what is over them is not counted.
	maxFrames  = 20000
	maxTimings = 60 // and the three of the memory
	maxCount   = 1e6
	maxMS      = 600e3
	maxCrashes = 4
)

type frames struct {
	count [len(bounds) + 1]uint32
	sum   [len(bounds) + 1]float64
	worst float64
}

type timing struct {
	what  What
	value float64
}

// Keep is where events wait for the next start of the client: after a crash
// there is no time to send them. shell.Store is one.
type Keep interface {
	Get(key string) (string, bool)
	Set(key, value string)
}

// keepKey is the key in a Keep.
const keepKey = "koto.telemetry"

// Options say what the client is and how a batch goes out.
type Options struct {
	App      bool   // not a browser
	Platform string // of Platform
	Version  string // "1.19.1"; anything else is "dev"
	// Send posts a batch: the HTTP status of the answer, and whether the
	// daemon collects metrics. An error is no answer.
	Send func(ctx context.Context, body []byte) (status int, metrics bool, err error)
	Keep Keep // nil: a crash is lost
}

// Collector is the counts since the last batch.
type Collector struct {
	opt Options

	mu       sync.Mutex
	off      bool // koto-web has no /telemetry: nothing is counted or sent
	noNumber bool // the daemon collects no metrics: events only
	phone    bool
	rows     [doings][len(chats)]frames
	drawn    int
	timings  [maxTimings]timing
	timed    int
	counts   [events]uint32
	crashes  []event
	dropped  uint32
	last     time.Time // start of the last frame, if that was a scrolling one
	refresh  [4]int    // scrolling frames that came at 60, 90, 120 Hz or faster
	gcs      uint32    // collections up to the last batch

	// What is in Keep. io orders its use, which may block, so mu is not held.
	io      sync.Mutex
	loaded  bool
	kept    bool
	crashed bool // once a run: an outer Catch sees the same panic again
}

// New returns a Collector. Run loads what the last run kept, and sends.
func New(o Options) *Collector {
	if !versionRE.MatchString(o.Version) {
		o.Version = "dev"
	}
	c := &Collector{opt: o}
	return c
}

var versionRE = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)

// Platform is the platform in broad terms, from a browser's user agent or from
// runtime.GOOS. Nothing else of the user agent is used.
func Platform(s string) string {
	s = strings.ToLower(s)
	for _, p := range [][2]string{{"android", "ANDROID"}, {"iphone", "IOS"}, {"ipad", "IOS"}, {"ios", "IOS"},
		{"windows", "WINDOWS"}, {"mac os", "MACOS"}, {"darwin", "MACOS"}, {"linux", "LINUX"}} {
		if strings.Contains(s, p[0]) {
			return p[1]
		}
	}
	return "OTHER_PLATFORM"
}

// Frame counts a frame that began at start and took took, in a chat of this
// many messages, on the phone's layout or the desktop's.
func (c *Collector) Frame(d Doing, messages int, phone bool, start time.Time, took time.Duration) {
	if c == nil || d >= doings || took < 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.phone = phone
	if c.off || c.noNumber || c.drawn >= maxFrames {
		return
	}
	ms := min(float64(took)/float64(time.Millisecond), maxMS)
	b := 0
	for b < len(bounds) && ms > bounds[b] {
		b++
	}
	f := &c.rows[d][chatRange(messages)]
	f.count[b]++
	f.sum[b] += ms
	f.worst = max(f.worst, ms)
	c.drawn++
	if d != Scrolling {
		c.last = time.Time{}
		return
	}
	// While it scrolls, frames come as fast as the screen shows them.
	if !c.last.IsZero() {
		switch hz := float64(time.Second) / float64(start.Sub(c.last)); {
		case hz > 55 && hz < 65:
			c.refresh[0]++
		case hz > 84 && hz < 96:
			c.refresh[1]++
		case hz > 112 && hz < 128:
			c.refresh[2]++
		case hz >= 128 && hz < 1000:
			c.refresh[3]++
		}
	}
	c.last = start
}

// Counting reports whether frames are counted: if not, there is no need to
// measure one.
func (c *Collector) Counting() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.off && !c.noNumber
}

// Took counts one measured time.
func (c *Collector) Took(w What, d time.Duration) {
	if c == nil || w >= heap || d < 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.off || c.noNumber || c.timed == maxTimings {
		return
	}
	c.timings[c.timed] = timing{w, min(float64(d)/float64(time.Millisecond), maxMS)}
	c.timed++
}

// Event counts an error or a warning.
func (c *Collector) Event(e Event) {
	if c == nil || e >= events {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.off && c.counts[e] < maxCount {
		c.counts[e]++
	}
}

// The JSON of pb.ClientTelemetryReq.
type (
	batch struct {
		Client  client  `json:"client"`
		Frames  []frame `json:"frames,omitempty"`
		Timings []value `json:"timings,omitempty"`
		Events  []event `json:"events,omitempty"`
		Dropped uint32  `json:"dropped,omitempty"`
	}
	client struct {
		Kind     string `json:"kind"`
		Platform string `json:"platform"`
		Layout   string `json:"layout"`
		Refresh  string `json:"refresh,omitempty"`
		Version  string `json:"version"`
	}
	frame struct {
		Doing string    `json:"doing"`
		Chat  string    `json:"chat"`
		Count []uint32  `json:"count"`
		Sum   []float64 `json:"sumMs"`
		Worst float64   `json:"worstMs"`
	}
	value struct {
		What  string  `json:"what"`
		Value float64 `json:"value"`
	}
	event struct {
		Kind  string   `json:"kind"`
		Count uint32   `json:"count"`
		Stack []string `json:"stack,omitempty"`
	}
)

// events empties the counts of the events. Caller holds mu.
func (c *Collector) takeEvents() []event {
	out := c.crashes
	for i, n := range c.counts {
		if n > 0 {
			out = append(out, event{Kind: eventNames[i], Count: n})
		}
	}
	c.crashes, c.counts = nil, [events]uint32{}
	return out
}

// giveEvents puts events back, or those of the last run. Caller holds mu.
func (c *Collector) giveEvents(evs []event) {
	for _, e := range evs {
		if isPanic(e.Kind) {
			if len(c.crashes) < maxCrashes {
				c.crashes = append(c.crashes, event{e.Kind, 1, cleanStack(e.Stack)})
			} else {
				c.dropped++
			}
			continue
		}
		for i, n := range eventNames {
			if n == e.Kind {
				c.counts[i] = min(c.counts[i]+min(e.Count, maxCount), maxCount)
			}
		}
	}
}

// take empties the counts into a batch, nil if there is nothing to tell.
func (c *Collector) take() *batch {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := &batch{Client: client{Kind: "BROWSER", Platform: c.opt.Platform, Layout: "DESKTOP", Version: c.opt.Version}}
	if c.opt.App {
		b.Client.Kind = "APP"
	}
	if c.phone {
		b.Client.Layout = "PHONE"
	}
	most := 30 // fewer say nothing
	for i, n := range c.refresh {
		if n >= most {
			b.Client.Refresh, most = [...]string{"HZ_60", "HZ_90", "HZ_120", "OTHER_REFRESH"}[i], n+1
		}
	}
	for d := range c.rows {
		for r := range c.rows[d] {
			if f := &c.rows[d][r]; f.count != ([len(bounds) + 1]uint32{}) {
				b.Frames = append(b.Frames, frame{doingNames[d], chats[r], append([]uint32(nil), f.count[:]...), append([]float64(nil), f.sum[:]...), f.worst})
			}
		}
	}
	for _, t := range c.timings[:c.timed] {
		b.Timings = append(b.Timings, value{whatNames[t.what], t.value})
	}
	b.Events, b.Dropped = c.takeEvents(), c.dropped
	c.rows, c.drawn, c.timed, c.dropped = [doings][len(chats)]frames{}, 0, 0, 0
	if b.Frames == nil && b.Timings == nil && b.Events == nil {
		return nil // nobody looks at the client
	}
	if !c.noNumber {
		b.Timings = append(b.Timings, c.memory()...)
	}
	return b
}

// memory is the memory in use and the collections since the last batch.
func (c *Collector) memory() []value {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out := []value{{whatNames[heap], float64(m.HeapAlloc)}}
	if n := m.NumGC - c.gcs; n > 0 {
		longest := uint64(0)
		for i := range min(n, uint32(len(m.PauseNs))) {
			longest = max(longest, m.PauseNs[(m.NumGC-1-i)%uint32(len(m.PauseNs))])
		}
		out = append(out, value{whatNames[gcPause], math.Min(float64(longest)/1e6, maxMS)}, value{whatNames[gcRuns], math.Min(float64(n), maxCount)})
	}
	c.gcs = m.NumGC
	return out
}

// Run sends a batch now and then until ctx is done, which a login lasts.
func (c *Collector) Run(ctx context.Context) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.off, c.noNumber = false, false // it may be another koto-web
	c.mu.Unlock()
	t := time.NewTimer(firstBatch)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.Flush(ctx)
		t.Reset(batchEvery)
	}
}

// Flush sends what there is. Numbers that do not get through are dropped; events
// wait for the next batch.
func (c *Collector) Flush(ctx context.Context) {
	if c == nil {
		return
	}
	c.load()
	b := c.take()
	if b == nil {
		return
	}
	body, err := json.Marshal(b)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sendWait)
	defer cancel()
	status, metrics, err := c.opt.Send(ctx, body)
	if !c.sent(b, status, metrics, err) {
		c.forget()
	}
}

// sent takes the answer to a batch; it reports whether its events wait.
func (c *Collector) sent(b *batch, status int, metrics bool, err error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err != nil || status == 401 || status == 429 || status >= 500 && status != 501:
		c.giveEvents(b.Events)
		return true // and what was kept stays kept
	case status == 200:
		c.noNumber = !metrics
	case status == 400 || status == 413: // it will not be better the next time
	default: // a koto-web without /telemetry
		c.off = true
	}
	return false
}
