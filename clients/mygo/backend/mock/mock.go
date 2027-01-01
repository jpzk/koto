// Package mock is an in-memory backend.Backend with fixture data shaped
// like a real koto install, and a streaming assistant reply to every
// message sent. It emits exactly the event kinds the koto-web bridge will.
package mock

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"koto/clients/mygo/backend"
)

// Options tune the mock.
type Options struct {
	// Delay is the pause between streamed chunks. Zero streams as fast as
	// the subscriber reads, which tests use.
	Delay time.Duration
	// Hold, when set, stops every turn after its first chunk until Hold is
	// closed or the turn is interrupted. Tests that act on a running turn
	// use it, so the turn cannot end first on a slow host.
	Hold <-chan struct{}
	// Now stamps messages; nil uses time.Now.
	Now func() time.Time
	// Files are what ReadFile serves, keyed "group/path".
	Files map[string]backend.File
	// OnReadFile, when set, answers ReadFile instead of Files.
	OnReadFile func(ctx context.Context, group, path string) (backend.File, error)
	// OnReadPreview, when set, answers ReadPreview; else ReadFile does.
	OnReadPreview func(ctx context.Context, group, path string) (backend.File, error)
	// OnSend, when set, sees every Send (tests check what was sent).
	OnSend func(group, session, text string, img *backend.Image)
	// OnSendVideo, when set, sees every SendVideo first; its error is the
	// answer. It may block.
	OnSendVideo func(ctx context.Context, group, session, text string, v backend.Video, sent func(int64)) error
	// OnSendNow, when set, sees every SendNow first; its error is the answer.
	OnSendNow func(group, session string, q backend.Queued) error
	// OnSession, when set, sees every CreateSession ("create"), DeleteSession
	// ("delete"), ClearSession ("clear") and SetSessionMode ("mode plan") first; its error is the answer. It may block.
	OnSession func(op, group, session string) error
	// OnPin, when set, sees every PinGroup (session "") and PinSession first;
	// its error is the answer. It may block.
	OnPin func(group, session string, on bool) error
	// NoPins is a daemon from before there were pins.
	NoPins bool
	// OnConfig, when set, sees every SetGroupConfig first; its error is the
	// answer. It may block.
	OnConfig func(group string, set map[string]string, restart bool) error
	// LongInbox starts the inbox with LongInbox instead of the short
	// fixtures (layout checks, ?mock=1&inbox=long).
	LongInbox bool
	// MixedInbox starts it with MixedInbox (?mock=1&inbox=mixed).
	MixedInbox bool
	// Layout seeds the sessions of seedLayout instead of the short
	// fixtures (layout checks, ?mock=1&list=long).
	Layout bool
	// HighUsage puts the memory and both rate limits past the warning mark
	// (?mock=1&usage=high).
	HighUsage bool
	// Pictures adds sessions whose messages show images, with their files
	// (?mock=1&images=1).
	Pictures bool
	// StatsEvery resends the stats that often, as the bridge does; 0 sends
	// them once per Subscribe and WatchStats.
	StatsEvery time.Duration
	// Long adds the session main/long with that many entries of LongChat
	// (?mock=1&long=5000).
	Long int
	// Links adds sessions and inbox items with links (?mock=1&links=1).
	Links bool
	// Voice, when set, is the engine for voice messages: it turns a recording
	// into text. It may block.
	Voice func(ctx context.Context, pcm []byte) (string, error)
}

type key struct{ group, session string }

type sessionData struct {
	log         []backend.Event // msg and tool events, in order
	usage       backend.Event
	turn        string
	stats       *backend.Stats // sent instead of the default ones (seedLayout)
	subs        map[int]chan backend.Event
	interrupted bool
	stop        chan struct{} // closed when the running turn is interrupted
	queue       []waiting     // what waits for the turn (queue.go)
}

// Mock implements backend.Backend.
type Mock struct {
	opt     Options
	mu      sync.Mutex
	groups  []backend.Group
	sess    map[key]*sessionData
	nextID  int
	subID   int
	unwatch func() // ends the running WatchStats
	unshow  func() // ends the running ShowStats
	inbox   []backend.InboxItem
	live    []backend.Event              // sent to every subscriber after its replay (seedLayout)
	conf    map[string]map[string]string // changed group configurations (config.go)
	sent    map[string]backend.File      // pictures of prompts, in the workspace as the daemon leaves them
}

var (
	_ backend.Backend       = (*Mock)(nil)
	_ backend.FileReader    = (*Mock)(nil)
	_ backend.PreviewReader = (*Mock)(nil)
)

// ErrUnknownSession is returned for a session the mock does not have.
var ErrUnknownSession = errors.New("mock: unknown session")

// New returns a mock filled with fixtures.
func New(opt Options) *Mock {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	m := &Mock{opt: opt, sess: map[key]*sessionData{}}
	if opt.Layout {
		m.seedLayout()
	} else {
		m.seed()
	}
	if opt.Pictures {
		m.seedPictures()
	}
	if opt.Long > 0 {
		m.add(&m.groups[0], backend.Session{Name: "long"}, 40, 90000, 4000)
		m.sess[key{m.groups[0].Name, "long"}].log = LongChat(opt.Long)
	}
	for i := range m.groups {
		m.groups[i].CanPin = !opt.NoPins
	}
	m.inbox = m.inboxFixtures()
	if opt.Links {
		m.seedLinks()
		m.inbox = m.linkInbox()
	}
	if opt.LongInbox {
		m.inbox = LongInbox(opt.Now())
	}
	if opt.MixedInbox {
		m.inbox = MixedInbox(opt.Now())
	}
	return m
}

func (m *Mock) ts(offset time.Duration) float64 {
	return float64(m.opt.Now().Add(offset).UnixMilli()) / 1000
}

func (m *Mock) id() string { m.nextID++; return fmt.Sprintf("m%d", m.nextID) }

// line is one fixture transcript entry: a message, or a tool call if name
// is set.
type line struct{ role, text, name, summary, mime string }

func user(t string) line      { return line{role: backend.RoleUser, text: t} }
func assistant(t string) line { return line{role: backend.RoleAssistant, text: t} }
func tool(name, summary, out string) line {
	return line{role: backend.RoleTool, name: name, summary: summary, text: out}
}

func (m *Mock) add(g *backend.Group, s backend.Session, ctxPct float64, in, out int, lines ...line) {
	g.Sessions = append(g.Sessions, s)
	sd := &sessionData{turn: backend.TurnIdle, subs: map[int]chan backend.Event{}}
	for i, l := range lines {
		ev := backend.Event{Group: g.Name, Session: s.Name, ID: m.id(), TS: m.ts(time.Duration(i-len(lines)) * time.Minute)}
		if l.name != "" {
			ev.T, ev.Name, ev.Summary, ev.Out = backend.EvTool, l.name, l.summary, l.text
		} else {
			ev.T, ev.Role, ev.Text, ev.ImageMime = backend.EvMsg, l.role, l.text, l.mime
		}
		sd.log = append(sd.log, ev)
	}
	sd.usage = backend.Event{T: backend.EvUsage, Group: g.Name, Session: s.Name, CtxPct: ctxPct, TokensIn: in, TokensOut: out}
	m.sess[key{g.Name, s.Name}] = sd
}

// allModes are what a group on claude has.
var allModes = []string{"plan", "confirm", "yolo"}

func (m *Mock) seed() {
	main := &backend.Group{Name: "main", Running: true, Model: "claude-opus-5", Effort: "high", NewMode: "plan", Modes: allModes}
	m.add(main, backend.Session{Name: "default", Jobs: []backend.Job{{ID: "etfvt6fv", Status: "done", Cmd: "git clone koto"}}},
		20.6, 41200, 3100,
		user("sup, what is running right now?"),
		assistant("Two goals are active: mygo-web on builder (iteration 1/8) and btc-signal on researcher. One job finished cleanly."),
		tool("bash", "cs-job list", "$ cs-job list\netfvt6fv  done  rc=0  git clone koto"),
		assistant("Clone finished in 27s, branch feat/mygo-client is ready."),
	)
	m.add(main, backend.Session{Name: "triage", Unread: 1, Mode: "confirm", Pending: 1},
		4.9, 9800, 640,
		user("anything red in CI?"),
		assistant("No. All 5 modules green on develop at 14be7fb; govulncheck and osv clean."),
	)
	res := &backend.Group{Name: "researcher", Running: true, Model: "claude-opus-5", Effort: "medium", NewMode: "plan", Modes: allModes}
	m.add(res, backend.Session{Name: "btc-signal", Mode: "plan",
		Goals: []backend.Goal{{Name: "btc-signal", Status: "running", Iteration: 4, Max: 10}},
		Jobs:  []backend.Job{{ID: "Kq2b9xLm", Status: "running", Cmd: "go run ./backtest"}}},
		75.6, 151300, 12800,
		user("backtest the funding-rate signal on 2024-2026 data"),
		assistant("Backtest running. Early Sharpe on the 2024 split is 0.9 before fees; fees will eat most of it."),
		tool("bash", "go run ./backtest", "$ go run ./backtest -from 2024-01-01\nloaded 912 days\nsharpe(pre-fee)=0.91 maxdd=-18.2%"),
	)
	// builder is stopped: the daemon pauses its running/planning goals on
	// stop (goalPauseOnStop, PausedReason "stopped") and its jobs die with
	// the VM (cs-job "orphaned"), so nothing on it reads running.
	bld := &backend.Group{Name: "builder", Running: false, Model: "claude-opus-5", NewMode: "plan", Modes: allModes}
	m.add(bld, backend.Session{Name: "goal-mygo-web",
		Goals: []backend.Goal{{Name: "mygo-web", Status: "paused", Iteration: 1, Max: 8}},
		Jobs: []backend.Job{
			{ID: "wasm01", Status: "orphaned", Cmd: "GOOS=js GOARCH=wasm go build"},
			{ID: "vuln01", Status: "failed", Cmd: "govulncheck ./..."},
		}},
		49.9, 99900, 8800,
		user("scaffold the mygo web client, phase 1"),
		assistant("Ledger created with 12 items. Starting with the clone and the v0.7.4 docs."),
	)
	m.groups = []backend.Group{*main, *res, *bld}
}

func cloneGroups(gs []backend.Group) []backend.Group {
	out := make([]backend.Group, len(gs))
	for i, g := range gs {
		out[i] = g
		out[i].Sessions = make([]backend.Session, len(g.Sessions))
		for j, s := range g.Sessions {
			out[i].Sessions[j] = s
			out[i].Sessions[j].Goals = append([]backend.Goal(nil), s.Goals...)
			out[i].Sessions[j].Jobs = append([]backend.Job(nil), s.Jobs...)
		}
	}
	return out
}

// Groups implements backend.Backend.
func (m *Mock) Groups(ctx context.Context) ([]backend.Group, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneGroups(m.groups), nil
}

func (m *Mock) lookup(group, session string) (*sessionData, error) {
	sd, ok := m.sess[key{group, session}]
	if !ok {
		return nil, fmt.Errorf("%w: %s/%s", ErrUnknownSession, group, session)
	}
	return sd, nil
}

// Subscribe implements backend.Backend.
func (m *Mock) Subscribe(ctx context.Context, group, session string) (<-chan backend.Event, error) {
	m.mu.Lock()
	sd, err := m.lookup(group, session)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	ch := make(chan backend.Event, 256+len(sd.log))
	// Replay under the lock so no live event can slip in before it.
	ch <- backend.Event{T: backend.EvHistory, Group: group, Session: session, Events: slices.Clone(sd.log)}
	ch <- sd.usage
	ch <- m.sessionStats(group, session, sd)
	ch <- backend.Event{T: backend.EvTurn, Group: group, Session: session, State: sd.turn}
	ch <- m.inboxEvent()
	ch <- m.queueEvent(group, session, sd)
	for _, ev := range m.live {
		ch <- ev
	}
	m.subID++
	id := m.subID
	sd.subs[id] = ch
	m.mu.Unlock()

	go func() {
		<-ctx.Done()
		m.mu.Lock()
		delete(sd.subs, id)
		close(ch)
		m.mu.Unlock()
	}()
	return ch, nil
}

// History implements backend.Backend.
func (m *Mock) History(ctx context.Context, group, session string, before float64) ([]backend.Msg, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sd, err := m.lookup(group, session)
	if err != nil {
		return nil, err
	}
	var out []backend.Msg
	for _, ev := range sd.log {
		if ev.T == backend.EvMsg && (before == 0 || ev.TS < before) {
			out = append(out, ev.AsMsg())
		}
	}
	return out, nil
}

// publish records ev in the transcript and fans it out. Caller holds mu.
// A subscriber whose buffer is full loses the event rather than stalling
// everyone; its buffer is far larger than a reply.
func (m *Mock) publish(sd *sessionData, ev backend.Event) {
	switch ev.T {
	case backend.EvMsg, backend.EvTool:
		sd.log = append(sd.log, ev)
	case backend.EvDelta:
		for i := range sd.log {
			if sd.log[i].ID == ev.ID {
				sd.log[i].Text += ev.Text
			}
		}
	case backend.EvUsage:
		sd.usage = ev
	case backend.EvTurn:
		sd.turn = ev.State
	}
	for _, ch := range sd.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Send implements backend.Backend: it echoes the message, then runs a turn
// that streams a reply in chunks, adds a tool call and bumps the usage.
func (m *Mock) Send(ctx context.Context, group, session, text string, img *backend.Image) error {
	text = strings.TrimSpace(text)
	if text == "" && img == nil {
		return errors.New("mock: empty message")
	}
	if m.opt.OnSend != nil {
		m.opt.OnSend(group, session, text, img)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sd, err := m.lookup(group, session)
	if err != nil {
		return err
	}
	if sd.turn == backend.TurnRunning {
		m.enqueue(sd, group, session, text, img)
		return nil
	}
	m.start(sd, group, session, text, img, "")
	return nil
}

// start echoes a prompt and runs its turn; qid is its id in the queue, if it
// waited. Caller holds mu.
func (m *Mock) start(sd *sessionData, group, session, text string, img *backend.Image, qid string) {
	echo := backend.Event{T: backend.EvMsg, Group: group, Session: session, ID: m.id(), Role: backend.RoleUser, Text: text, TS: m.ts(0), QID: qid}
	if img != nil {
		echo.ImageMime = img.Mime()
		name := fmt.Sprintf(".cs/uploads/img-%d-%x.%s", m.nextID, m.nextID, strings.Replace(strings.TrimPrefix(img.Mime(), "image/"), "jpeg", "jpg", 1))
		if m.sent == nil {
			m.sent = map[string]backend.File{}
		}
		m.sent[group+"/"+name] = backend.File{Data: img.Data(), Mime: img.Mime()}
		echo.Text = strings.TrimPrefix(text+"\n[image: "+name+"]", "\n")
	}
	m.publish(sd, echo)
	m.publish(sd, backend.Event{T: backend.EvTurn, Group: group, Session: session, State: backend.TurnRunning})
	sd.interrupted = false
	sd.stop = make(chan struct{})
	said, _, video := strings.Cut("\n"+text, "\n[video: ") // the agent talks of the words, not of the file
	if said = strings.TrimSpace(said); said == "" && video {
		said = "a video"
	}
	go m.turn(sd, sd.stop, group, session, m.id(), m.id(), said)
}

// Steer implements backend.Backend: the text shows as a system note.
func (m *Mock) Steer(ctx context.Context, group, session, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sd, err := m.lookup(group, session)
	if err != nil {
		return err
	}
	if sd.turn != backend.TurnRunning {
		return errors.New("mock: no turn to steer")
	}
	m.publish(sd, backend.Event{T: backend.EvMsg, Group: group, Session: session, ID: m.id(), Role: backend.RoleSystem, Text: "steer: " + text, TS: m.ts(0)})
	return nil
}

// Interrupt implements backend.Backend: the running turn stops after its
// current chunk.
func (m *Mock) Interrupt(ctx context.Context, group, session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sd, err := m.lookup(group, session)
	if err != nil {
		return err
	}
	m.interrupt(sd)
	return nil
}

// interrupt ends the running turn, if any. Caller holds mu.
func (m *Mock) interrupt(sd *sessionData) {
	if sd.turn == backend.TurnRunning && !sd.interrupted {
		sd.interrupted = true
		if sd.stop != nil {
			close(sd.stop)
		}
	}
}

// ReplyChunks is the reply the mock streams for text, chunk by chunk.
func ReplyChunks(text string) []string {
	return []string{
		"Got it: ", "\"" + text + "\". ", "Checking ", "the ", "session ", "ledger ", "now. ",
		"Nothing ", "is ", "blocked; ", "next ", "step ", "is ", "the ", "wasm ", "build.",
	}
}

func (m *Mock) turn(sd *sessionData, stop <-chan struct{}, group, session, replyID, toolID, text string) {
	pause := func() {
		if m.opt.Delay > 0 {
			time.Sleep(m.opt.Delay)
		}
	}
	// emit publishes ev unless the turn was interrupted.
	emit := func(ev backend.Event) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		if sd.interrupted {
			return false
		}
		ev.Group, ev.Session = group, session
		m.publish(sd, ev)
		return true
	}
	finish := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if sd.interrupted {
			m.publish(sd, backend.Event{T: backend.EvMsg, Group: group, Session: session, ID: m.id(), Role: backend.RoleSystem, Text: "interrupted", TS: m.ts(0)})
		}
		sd.interrupted = false
		m.publish(sd, backend.Event{T: backend.EvTurn, Group: group, Session: session, State: backend.TurnIdle})
		m.next(sd, group, session)
	}
	defer finish()

	pause()
	if !emit(backend.Event{T: backend.EvMsg, ID: replyID, Role: backend.RoleAssistant, TS: m.ts(0)}) {
		return
	}
	for i, c := range ReplyChunks(text) {
		pause()
		if !emit(backend.Event{T: backend.EvDelta, ID: replyID, Text: c}) {
			return
		}
		if i == 0 && m.opt.Hold != nil {
			select {
			case <-m.opt.Hold:
			case <-stop:
			}
		}
	}
	pause()
	if !emit(backend.Event{T: backend.EvTool, ID: toolID, Name: "bash", Summary: "count open ledger items",
		Out: "$ jq '.items|map(select(.done|not))|length' goal/ledger.json\n7"}) {
		return
	}
	m.mu.Lock()
	u := sd.usage
	m.mu.Unlock()
	u.TokensIn += 1200 + 4*len(text)
	u.TokensOut += 4 * len(strings.Join(ReplyChunks(text), ""))
	u.CtxPct += float64(1200+4*len(text)) / 2000 // of a 200k window
	emit(u)
}

// ReadPreview serves Options.OnReadPreview, or the file itself, as an old
// guest does.
func (m *Mock) ReadPreview(ctx context.Context, group, path string) (backend.File, error) {
	if m.opt.OnReadPreview != nil {
		return m.opt.OnReadPreview(ctx, group, path)
	}
	return m.ReadFile(ctx, group, path)
}

// ReadFile serves Options.Files, keyed "group/path"; anything else is
// backend.ErrFileNotFound, as the bridge answers a missing file.
func (m *Mock) ReadFile(ctx context.Context, group, path string) (backend.File, error) {
	if err := ctx.Err(); err != nil {
		return backend.File{}, err
	}
	if m.opt.OnReadFile != nil {
		return m.opt.OnReadFile(ctx, group, path)
	}
	if f, ok := m.opt.Files[group+"/"+path]; ok {
		return f, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if f, ok := m.sent[group+"/"+path]; ok {
		return f, nil
	}
	return backend.File{}, backend.ErrFileNotFound
}
