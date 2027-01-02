// Package ws is the backend.Backend over the koto-web bridge WebSocket
// (/ws), per the shared contract (goal/mygo-plan/contract.md).
//
// One Client keeps one socket open: it dials, re-dials with exponential
// backoff when the socket drops, and on every (re)connect sends "list" and
// re-sends the active "sub" plus a "history" request, so a subscriber sees
// the transcript again and never silently stops receiving. Frames with an
// unknown "t" are ignored (forward compatible).
//
// The bridge allows one active subscription per socket, so Subscribe
// replaces the previous one: the older channel is closed.
package ws

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"koto/clients/mygo/backend"
)

// Conn is one open WebSocket carrying JSON text frames.
type Conn interface {
	// Read blocks for the next text frame.
	Read() ([]byte, error)
	// Write sends one text frame. Safe to call from one goroutine at a
	// time; Client serialises writes.
	Write([]byte) error
	Close() error
}

// Dialer opens a socket to the bridge.
type Dialer func(ctx context.Context) (Conn, error)

// Options tune a Client.
type Options struct {
	// MinBackoff is the first re-dial delay, doubled per failure up to
	// MaxBackoff and reset after a connection that delivered a frame.
	// Defaults: 250ms and 10s.
	MinBackoff, MaxBackoff time.Duration
	// OnState, if set, is called with true when a socket opens and false
	// when it drops. It runs on the Client's goroutine; do not block.
	OnState func(connected bool)
	// OnLoggedOut, if set, is called once when the bridge does not know the
	// login any more (ErrLoggedOut). The Client has stopped then.
	OnLoggedOut func()
	// OnReload, if set, is called when the bridge reports a new build of
	// the web UI ("reload" frame, sent only with koto-web -watch-static).
	// It runs on the Client's goroutine; do not block.
	OnReload func(rev string)
}

// EvReload is the bridge frame announcing a new web UI build.
const EvReload = "reload"

// ErrOffline is returned by calls that need the socket while it is down.
var ErrOffline = errors.New("ws: not connected to the bridge")

// ErrClosed is returned after Close.
var ErrClosed = errors.New("ws: client closed")

// Client implements backend.Backend.
type Client struct {
	dial Dialer
	opt  Options
	ctx  context.Context
	stop context.CancelFunc
	done chan struct{}

	wmu     sync.Mutex // serialises Conn.Write
	watchMu sync.Mutex // orders the stats_watch frames
	subMu   sync.Mutex // orders the sub frames; taken before mu
	mu      sync.Mutex
	conn    Conn
	sub     *subscription
	want    []chan []backend.Group   // Groups calls waiting for the next "groups"
	sh      *wsShell                 // the open shared terminal (shell.go)
	acts    map[string]backend.Event // every group's live phase, replayed to a new sub
	inbox   *backend.Event           // the latest inbox snapshot, replayed to a new sub
	watch   []backend.SessionRef     // what WatchStats last asked for (stats.go)
	noShell bool                     // the bridge has no shared terminal
	// statsHeld: ShowStats(false), the open session's stats are not shown.
	statsHeld bool
	// Calls waiting for their inbox_result or sent frame, by req (ask).
	actWait map[int]chan error
	actSeq  int
	// sessOps are the session and config calls waiting for their ack.
	sessOps map[sessionOp]chan sessionResult
}

var _ backend.Backend = (*Client)(nil)

// New starts a Client that dials with d until Close.
func New(d Dialer, opt Options) *Client {
	if opt.MinBackoff <= 0 {
		opt.MinBackoff = 250 * time.Millisecond
	}
	if opt.MaxBackoff < opt.MinBackoff {
		opt.MaxBackoff = 10 * time.Second
		if opt.MaxBackoff < opt.MinBackoff {
			opt.MaxBackoff = opt.MinBackoff
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	c := &Client{dial: d, opt: opt, ctx: ctx, stop: stop, done: make(chan struct{})}
	go c.run()
	return c
}

// Close drops the socket, stops re-dialling and closes the subscription.
func (c *Client) Close() error {
	c.stop()
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.mu.Unlock()
	<-c.done
	return nil
}

// Connected reports whether a socket is open.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// Backoff returns the delay before re-dial attempt n (0-based): min * 2^n,
// capped at max.
func Backoff(n int, min, max time.Duration) time.Duration {
	d := min
	for i := 0; i < n && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

func (c *Client) run() {
	defer close(c.done)
	defer func() {
		c.mu.Lock()
		if c.sub != nil {
			c.sub.end()
			c.sub = nil
		}
		c.mu.Unlock()
	}()
	fails := 0
	for c.ctx.Err() == nil {
		conn, err := c.dial(c.ctx)
		if errors.Is(err, ErrLoggedOut) {
			c.stop()
			if c.opt.OnLoggedOut != nil {
				c.opt.OnLoggedOut()
			}
			return
		}
		if err != nil {
			if !c.sleep(Backoff(fails, c.opt.MinBackoff, c.opt.MaxBackoff)) {
				return
			}
			fails++
			continue
		}
		if c.serve(conn) {
			fails = 0
		} else {
			fails++
		}
		if !c.sleep(Backoff(fails, c.opt.MinBackoff, c.opt.MaxBackoff)) {
			return
		}
	}
}

func (c *Client) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-c.ctx.Done():
		return false
	}
}

// serve runs one socket until it drops. It reports whether any frame
// arrived, which resets the backoff.
func (c *Client) serve(conn Conn) (gotFrame bool) {
	c.mu.Lock()
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		_ = conn.Close()
		return false
	}
	c.conn = conn
	sub := c.sub
	c.mu.Unlock()
	if c.opt.OnState != nil {
		c.opt.OnState(true)
	}
	defer func() {
		c.mu.Lock()
		c.conn = nil
		// Phases go stale with the socket; the next list re-sends them.
		for g := range c.acts {
			if c.sub != nil {
				c.sub.push(backend.Event{T: backend.EvActivity, Group: g})
			}
		}
		c.acts = nil
		c.dropActs()
		c.dropSessionOps()
		c.mu.Unlock()
		c.dropShell()
		_ = conn.Close()
		if c.opt.OnState != nil {
			c.opt.OnState(false)
		}
	}()
	// First that nothing is to be polled, if so: the bridge starts with the sub.
	c.mu.Lock()
	held := c.statsHeld
	c.mu.Unlock()
	if held {
		c.sendShown()
	}
	// Resubscribe before anything else, then refresh the tree.
	if sub != nil && !c.resubscribe(conn, sub) {
		return false
	}
	if c.writeOn(conn, frame{T: "list"}) != nil {
		return false
	}
	c.mu.Lock()
	watching := len(c.watch) > 0
	c.mu.Unlock()
	if watching {
		c.sendWatch()
	}
	for {
		raw, err := conn.Read()
		if err != nil {
			return gotFrame
		}
		gotFrame = true
		c.dispatch(raw)
	}
}

// resubscribe sends sub on a new socket, unless a Subscribe since then
// replaced it: that one has sent its own frames.
func (c *Client) resubscribe(conn Conn, sub *subscription) bool {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	c.mu.Lock()
	current := c.sub == sub
	c.mu.Unlock()
	return !current ||
		c.writeOn(conn, frame{T: "sub", Group: sub.group, Session: sub.session, Hold: true, Grow: true}) == nil &&
			c.writeOn(conn, frame{T: "history", Group: sub.group, Session: sub.session, Batch: true}) == nil
}

// dispatch routes one bridge frame. Unknown kinds and frames that do not
// parse are dropped.
func (c *Client) dispatch(raw []byte) {
	var ev backend.Event
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	if ev.T == evShellData || ev.T == evShellEnd {
		c.shellFrame(ev.T, raw)
		return
	}
	if ev.T == evInboxResult || ev.T == evSent {
		c.inboxResult(raw)
		return
	}
	if ev.T == evSessionAck || ev.T == evConfigAck {
		c.sessionAcked(raw)
		return
	}
	if ev.T == EvReload {
		if c.opt.OnReload != nil {
			var r struct {
				Rev string `json:"rev"`
			}
			_ = json.Unmarshal(raw, &r)
			c.opt.OnReload(r.Rev)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch ev.T {
	case backend.EvGroups:
		c.noShell = ev.NoShell
		for _, w := range c.want {
			w <- ev.Groups // buffered 1, each waiter served once
		}
		c.want = nil
		if c.sub != nil {
			c.sub.push(ev)
		}
	case backend.EvActivity: // every group's phase rides the sub
		if c.acts == nil {
			c.acts = map[string]backend.Event{}
		}
		if ev.Phase == "" {
			delete(c.acts, ev.Group)
		} else {
			c.acts[ev.Group] = ev
		}
		if c.sub != nil {
			c.sub.push(ev)
		}
	case backend.EvInbox:
		c.inbox = &ev
		if c.sub != nil {
			c.sub.push(ev)
		}
	case backend.EvErr, backend.EvFleet, backend.EvCleared:
		if c.sub != nil {
			c.sub.push(ev)
		}
	case backend.EvMsg, backend.EvDelta, backend.EvTool, backend.EvToolGrow, backend.EvUsage, backend.EvTurn, backend.EvStats, backend.EvQueue, backend.EvHistory:
		if c.sub != nil && ev.Group == c.sub.group && ev.Session == c.sub.session {
			c.sub.push(ev)
		}
	}
}

// frame is a client->bridge frame.
type frame struct {
	T         string   `json:"t"`
	Group     string   `json:"group,omitempty"`
	Session   string   `json:"session,omitempty"`
	Text      string   `json:"text,omitempty"`
	Before    float64  `json:"before,omitempty"`
	Image     string   `json:"image,omitempty"`
	ImageMime string   `json:"image_mime,omitempty"`
	Data      string   `json:"data,omitempty"`
	Cols      int      `json:"cols,omitempty"`
	Rows      int      `json:"rows,omitempty"`
	Kind      string   `json:"kind,omitempty"` // inbox_act
	ID        string   `json:"id,omitempty"`
	IDs       []string `json:"ids,omitempty"`
	Allow     bool     `json:"allow,omitempty"`
	Option    int      `json:"option,omitempty"`
	Req       int      `json:"req,omitempty"`
	// config_set, config_models
	Set      map[string]string    `json:"set,omitempty"`
	Restart  bool                 `json:"restart,omitempty"`
	Provider string               `json:"provider,omitempty"`
	Refs     []backend.SessionRef `json:"refs,omitempty"`  // stats_watch
	Force    bool                 `json:"force,omitempty"` // session_delete
	Mode     string               `json:"mode,omitempty"`  // session_mode
	On       bool                 `json:"on,omitempty"`    // pin_group, pin_session
	Hold     bool                 `json:"hold,omitempty"`  // sub: live events wait for the history
	Grow     bool                 `json:"grow,omitempty"`  // sub: EvToolGrow is known here
	Batch    bool                 `json:"batch,omitempty"` // history: in one frame
}

func (c *Client) writeOn(conn Conn, f frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return conn.Write(b)
}

func (c *Client) write(f frame) error {
	if c.ctx.Err() != nil {
		return ErrClosed
	}
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return ErrOffline
	}
	return c.writeOn(conn, f)
}

// Groups asks for the tree and waits for the next "groups" frame. While
// the socket is down it waits for the reconnect, which sends "list".
func (c *Client) Groups(ctx context.Context) ([]backend.Group, error) {
	w := make(chan []backend.Group, 1)
	c.mu.Lock()
	c.want = append(c.want, w)
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		_ = c.writeOn(conn, frame{T: "list"}) // on failure the reconnect lists
	}
	select {
	case g := <-w:
		return g, nil
	case <-ctx.Done():
		c.drop(w)
		return nil, ctx.Err()
	case <-c.ctx.Done():
		return nil, ErrClosed
	}
}

func (c *Client) drop(w chan []backend.Group) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, x := range c.want {
		if x == w {
			c.want = append(c.want[:i], c.want[i+1:]...)
			return
		}
	}
}

// Subscribe makes (group, session) the socket's subscription, replacing
// (and closing) any previous one. The transcript is requested with
// "history" and arrives as one EvHistory, as after every reconnect, so
// subscribers must take it as the new state. A bridge that is older sends
// it as msg and tool events: a repeated id is an update. Offline, the sub is
// sent when the socket comes back. Callers may race: a call whose ctx is
// done by its turn replaces nothing and returns ctx's error.
func (c *Client) Subscribe(ctx context.Context, group, session string) (<-chan backend.Event, error) {
	if c.ctx.Err() != nil {
		return nil, ErrClosed
	}
	c.subMu.Lock()
	defer c.subMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := newSubscription(group, session)
	c.mu.Lock()
	if c.ctx.Err() != nil { // closed while this call waited
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if c.sub != nil {
		c.sub.end()
	}
	c.sub = s
	for _, ev := range c.acts {
		s.push(ev)
	}
	if c.inbox != nil {
		s.push(*c.inbox)
	}
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		_ = c.writeOn(conn, frame{T: "sub", Group: group, Session: session, Hold: true, Grow: true})
		_ = c.writeOn(conn, frame{T: "history", Group: group, Session: session, Batch: true})
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-s.stop:
			return
		}
		c.mu.Lock()
		if c.sub == s {
			c.sub = nil
		}
		s.end()
		c.mu.Unlock()
	}()
	return s.out, nil
}

// History requests older messages. They come as one EvHistory with that Before
// on the subscription of the session, and History returns none.
func (c *Client) History(_ context.Context, group, session string, before float64) ([]backend.Msg, error) {
	return nil, c.write(frame{T: "history", Group: group, Session: session, Before: before, Batch: true})
}

// Interrupt stops the running turn.
func (c *Client) Interrupt(_ context.Context, group, session string) error {
	return c.write(frame{T: "interrupt", Group: group, Session: session})
}

// subscription queues events without bounding the reader: the socket
// goroutine never blocks on a slow UI.
type subscription struct {
	group, session string
	out            chan backend.Event
	stop           chan struct{}
	once           sync.Once

	qmu   sync.Mutex
	queue []backend.Event
	wake  chan struct{}
}

func newSubscription(group, session string) *subscription {
	s := &subscription{group: group, session: session, out: make(chan backend.Event),
		stop: make(chan struct{}), wake: make(chan struct{}, 1)}
	go s.pump()
	return s
}

func (s *subscription) push(ev backend.Event) {
	s.qmu.Lock()
	s.queue = append(s.queue, ev)
	s.qmu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *subscription) end() { s.once.Do(func() { close(s.stop) }) }

func (s *subscription) pump() {
	defer close(s.out)
	for {
		s.qmu.Lock()
		q := s.queue
		s.queue = nil
		s.qmu.Unlock()
		for _, ev := range q {
			select {
			case s.out <- ev:
			case <-s.stop:
				return
			}
		}
		select {
		case <-s.wake:
		case <-s.stop:
			return
		}
	}
}
