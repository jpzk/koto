package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
	"koto-protocol/pb"
)

const (
	maxFrameBytes  = 12 << 20 // contract: max WebSocket frame 12 MiB
	ratePerSec     = 20.0     // per-socket token bucket refill (frames/s)
	rateBurst      = 40.0     // per-socket token bucket size
	rpcTimeout     = 15 * time.Second
	writeTimeout   = 10 * time.Second
	maxToolOut     = 64 << 10 // tool frame "out" is truncated to its tail
	maxPastToolOut = 8 << 10  // and in a history, which has many
	maxSummary     = 400
	groupsDebounce = time.Second
)

// daemonAPI is the subset of pb.KotoClient the bridge uses. pb.KotoClient
// satisfies it; tests plug in a fake.
type daemonAPI interface {
	List(ctx context.Context, in *pb.ListReq, opts ...grpc.CallOption) (*pb.ListResp, error)
	WatchState(ctx context.Context, in *pb.WatchReq, opts ...grpc.CallOption) (grpc.ServerStreamingClient[pb.StateFrame], error)
	GoalList(ctx context.Context, in *pb.GoalListReq, opts ...grpc.CallOption) (*pb.GoalListResp, error)
	SubscribeGroup(ctx context.Context, in *pb.SubscribeReq, opts ...grpc.CallOption) (grpc.ServerStreamingClient[pb.Event], error)
	History(ctx context.Context, in *pb.HistoryReq, opts ...grpc.CallOption) (*pb.HistoryResp, error)
	Send(ctx context.Context, in *pb.SendReq, opts ...grpc.CallOption) (*pb.BaseResp, error)
	Steer(ctx context.Context, in *pb.SendReq, opts ...grpc.CallOption) (*pb.SteerResp, error)
	Interrupt(ctx context.Context, in *pb.GroupReq, opts ...grpc.CallOption) (*pb.BaseResp, error)
	Metrics(ctx context.Context, in *pb.MetricsReq, opts ...grpc.CallOption) (*pb.MetricsResp, error)
}

// inFrame is every client -> bridge frame (contract.md, union of fields).
type inFrame struct {
	T         string  `json:"t"`
	Group     string  `json:"group"`
	Session   string  `json:"session"`
	Before    float64 `json:"before"`
	Text      string  `json:"text"`
	Image     string  `json:"image"`
	ImageMime string  `json:"image_mime"`
	Data      string  `json:"data"` // sh_in: base64 bytes for the pty
	Cols      uint32  `json:"cols"` // sh_open, sh_resize
	Rows      uint32  `json:"rows"`
	// inbox_act
	Kind   string   `json:"kind"`
	ID     string   `json:"id"`
	IDs    []string `json:"ids"`
	Allow  bool     `json:"allow"`
	Option int32    `json:"option"`
	Req    int      `json:"req"` // echoed in inbox_result and sent
	// config_set, config_models
	Set      map[string]string `json:"set"`
	Restart  bool              `json:"restart"`
	Provider string            `json:"provider"`
	// stats_watch: the sessions the Stats view shows; none ends it
	Refs []refIn `json:"refs"`
	On   bool    `json:"on"` // pin_group, pin_session: false lets it go
	// sub: the bridge sends the session's history in one frame, then what
	// happens, and keeps at it (follow.go).
	Hold  bool   `json:"hold"`
	Grow  bool   `json:"grow"`  // sub: the client knows toolGrowFrame
	Force bool   `json:"force"` // session_delete: also with live work
	Mode  string `json:"mode"`  // session_mode: plan, confirm or yolo
	// history: older messages, in one frame too.
	Batch bool `json:"batch"`
}

// Outgoing frames. Field names follow contract.md exactly.
type (
	goalOut struct {
		Name      string `json:"name"`
		Status    string `json:"status"`
		Iteration int32  `json:"iteration"`
		Max       int32  `json:"max"`
	}
	jobOut struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Cmd    string `json:"cmd"`
	}
	sessionOut struct {
		Name    string    `json:"name"`
		Unread  int       `json:"unread"`
		Goals   []goalOut `json:"goals"`
		Jobs    []jobOut  `json:"jobs"`
		Title   string    `json:"title,omitempty"`   // latest prompt (recent.go)
		Last    float64   `json:"last,omitempty"`    // latest event, unix seconds
		Mode    string    `json:"mode,omitempty"`    // permission mode: plan | confirm; "" = yolo
		Pending int       `json:"pending,omitempty"` // open tool approvals
		Gone    bool      `json:"gone,omitempty"`    // not a session the daemon lists, only named by a goal or job
		Queued  int32     `json:"queued,omitempty"`  // prompts that wait
		Pin     int64     `json:"pin,omitempty"`     // its place in the order of pinning; 0 = not pinned
	}
	groupOut struct {
		Name     string       `json:"name"`
		Running  bool         `json:"running"`
		Model    string       `json:"model"`
		Effort   string       `json:"effort,omitempty"` // the group's reasoning effort; "" = not set (never a made-up default)
		Sessions []sessionOut `json:"sessions"`
		// NewMode is the mode a session created here starts in ("" = yolo).
		NewMode string `json:"new_mode,omitempty"`
		// Modes are the ones a session here can be given (session_mode).
		Modes  []string `json:"modes,omitempty"`
		Pin    int64    `json:"pin,omitempty"`     // as a session's, in the same order
		CanPin bool     `json:"can_pin,omitempty"` // the daemon keeps pins (pins.go)
	}
	groupsFrame struct {
		NoShell bool       `json:"no_shell,omitempty"` // no shared terminal (koto-web without -shell)
		T       string     `json:"t"`
		Groups  []groupOut `json:"groups"`
	}
	msgFrame struct {
		T         string  `json:"t"`
		Group     string  `json:"group"`
		Session   string  `json:"session"`
		ID        string  `json:"id"`
		Role      string  `json:"role"`
		Text      string  `json:"text"`
		Ts        float64 `json:"ts"`
		ImageMime string  `json:"image_mime,omitempty"`
		QID       string  `json:"qid,omitempty"` // the waiting prompt this was (queue.go)
	}
	deltaFrame struct {
		T       string `json:"t"`
		Group   string `json:"group"`
		Session string `json:"session"`
		ID      string `json:"id"`
		Text    string `json:"text"`
	}
	toolFrame struct {
		T       string `json:"t"`
		Group   string `json:"group"`
		Session string `json:"session"`
		ID      string `json:"id"`
		Name    string `json:"name"`
		Summary string `json:"summary"`
		Out     string `json:"out"`
	}
	// toolGrowFrame has more output of a running tool: it goes to the end of
	// what the client has, of which the last maxToolOut bytes stay (truncTail).
	// Only for a client that asked for it (grow); others get all of it again
	// with every line.
	toolGrowFrame struct {
		T       string `json:"t"`
		Group   string `json:"group"`
		Session string `json:"session"`
		ID      string `json:"id"`
		Text    string `json:"text"`
	}
	usageFrame struct {
		T         string  `json:"t"`
		Group     string  `json:"group"`
		Session   string  `json:"session"`
		CtxPct    float64 `json:"ctx_pct"`
		TokensIn  int64   `json:"tokens_in"`
		TokensOut int64   `json:"tokens_out"`
	}
	turnFrame struct {
		T       string `json:"t"`
		Group   string `json:"group"`
		Session string `json:"session"`
		State   string `json:"state"`
	}
	errFrame struct {
		T   string `json:"t"`
		Msg string `json:"msg"`
	}
	// readyFrame tells the client that its login was accepted.
	readyFrame struct {
		T string `json:"t"`
	}
)

// normSession maps the daemon's default-session aliases to "" (the name the
// daemon stamps on Event.session for the default session).
func normSession(s string) string {
	if s == "-" || s == "default" {
		return ""
	}
	return s
}

// ---- groups ----

// buildGroups turns the daemon's group map + goal list into the contract's
// groups frame payload. The default session ("") is always present; goals
// nest under their origin session, jobs under their own session.
func buildGroups(groups map[string]*pb.GroupInfo, goals []*pb.GoalItem) []groupOut {
	names := make([]string, 0, len(groups))
	for n := range groups {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]groupOut, 0, len(names))
	for _, n := range names {
		gi := groups[n]
		idx := map[string]int{}
		var sess []sessionOut
		add := func(s string) int {
			if i, ok := idx[s]; ok {
				return i
			}
			idx[s] = len(sess)
			sess = append(sess, sessionOut{Name: s, Goals: []goalOut{}, Jobs: []jobOut{}, Gone: true})
			return idx[s]
		}
		listed := func(s string) {
			i := add(s) // first: add may move sess
			sess[i].Gone = false
		}
		listed("")
		for _, s := range gi.GetSessions() {
			listed(normSession(s))
		}
		for _, g := range goals {
			if g.GetGroup() != n {
				continue
			}
			i := add(normSession(g.GetOriginSession()))
			name := g.GetName()
			if name == "" { // an old record: its sessions go by the id (daemon goalSessionSlug)
				name = g.GetId()
			}
			sess[i].Goals = append(sess[i].Goals, goalOut{
				Name: name, Status: g.GetStatus(),
				Iteration: g.GetIteration(), Max: g.GetMaxIterations(),
			})
		}
		for _, j := range gi.GetJobs() {
			i := add(normSession(j.GetSession()))
			sess[i].Jobs = append(sess[i].Jobs, jobOut{ID: j.GetId(), Status: j.GetStatus(), Cmd: j.GetCmd()})
		}
		// Permission modes and open approvals; only sessions already listed
		// (a stale registry key does not invent a session).
		for k, m := range gi.GetSessionModes() {
			if i, ok := idx[normSession(k)]; ok && m != "yolo" {
				sess[i].Mode = m
			}
		}
		for k, w := range gi.GetQueuedSessions() {
			if i, ok := idx[normSession(k)]; ok {
				sess[i].Queued = w
			}
		}
		for k, p := range gi.GetSessionPins() {
			if i, ok := idx[normSession(k)]; ok && p > 0 {
				sess[i].Pin = p
			}
		}
		for k, p := range gi.GetPendingApprovals() {
			if i, ok := idx[normSession(k)]; ok && p > 0 {
				sess[i].Pending = int(p)
			}
		}
		out = append(out, groupOut{Name: n, Running: gi.GetRunning(), Model: gi.GetModel(), Effort: gi.GetEffort(), Sessions: sess, NewMode: newSessionMode(gi.GetProvider()), Modes: sessionModes(gi.GetProvider()),
			Pin: gi.GetPin(), CanPin: gi.GetCanPin()})
	}
	return out
}

// ---- event translation ----

// translator maps one session's daemon Event stream to contract frames.
// It is stateful: stream events carry the whole in-flight buffer (a tail
// snapshot of at most 64 KiB, daemon/logtail.go), which becomes an append
// delta against the previous snapshot; tool_result lines accumulate into the
// current tool frame. One instance per (socket, subscription) or per
// History call.
type translator struct {
	group, session string
	live           bool // emit delta frames for stream events
	grow           bool // emit toolGrowFrames
	turn           string
	seg            int
	// The reply being collected: the daemon reports each finished line on its
	// own ("done"), and lines up to the next prompt, tool or end are one msg.
	lines       []string
	linesTs     float64
	lastStream  string // the line in flight, as last seen
	toolID      string
	toolName    string
	toolSummary string
	toolOut     string
	// The user msg of the current turn while only its prompt line has been
	// seen: the daemon writes a sent image as an "[image: <path>]" line
	// after the ">>> " prompt, which its log parser reports as a plain
	// "done" line (see promptLine).
	prompt     *msgFrame
	promptOpen bool
}

func fmtTs(ts float64) string { return strconv.FormatFloat(ts, 'f', 6, 64) }

func (t *translator) assistantID() string {
	return "a-" + t.turn + "-" + strconv.Itoa(t.seg)
}

func truncHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && cut < len(s) && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "..."
}

func truncTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && (s[cut]&0xC0) == 0x80 {
		cut++
	}
	return s[cut:]
}

// appendDelta returns the text appended between two stream snapshots. When
// the snapshot window slid (buffer > 64 KiB), it finds where the new window
// starts inside the old one. ok=false: no overlap, the caller restarts.
func appendDelta(prev, cur string) (string, bool) {
	if strings.HasPrefix(cur, prev) {
		return cur[len(prev):], true
	}
	probe := cur
	if len(probe) > 256 {
		probe = probe[:256]
	}
	if probe == "" {
		return "", false
	}
	for off := 0; off < len(prev); {
		i := strings.Index(prev[off:], probe)
		if i < 0 {
			break
		}
		start := off + i
		if strings.HasPrefix(cur, prev[start:]) {
			return cur[len(prev)-start:], true
		}
		off = start + 1
	}
	return "", false
}

// line adds a finished line to the reply. What the client lacks of it is a
// delta; a line that is not what was streamed corrects the whole msg.
func (t *translator) line(text string, ts float64) []any {
	if text == "" && len(t.lines) == 0 && t.lastStream == "" {
		return nil
	}
	d, ok := appendDelta(t.lastStream, text)
	if t.lastStream == "" {
		d, ok = t.lineBreak()+text, true
	}
	t.lines, t.linesTs, t.lastStream = append(t.lines, text), ts, ""
	switch {
	case !t.live || ok && d == "":
		return nil
	case !ok:
		return []any{t.reply()}
	}
	return []any{deltaFrame{T: "delta", Group: t.group, Session: t.session, ID: t.assistantID(), Text: d}}
}

// lineBreak goes before a line that is not the reply's first.
func (t *translator) lineBreak() string {
	if len(t.lines) > 0 {
		return "\n"
	}
	return ""
}

// reply is the msg of the lines so far.
func (t *translator) reply() msgFrame {
	return msgFrame{T: "msg", Group: t.group, Session: t.session, ID: t.assistantID(), Role: "assistant",
		Text: strings.TrimRight(strings.Join(t.lines, "\n"), "\n"), Ts: t.linesTs}
}

// flushSegment ends the reply: its msg, if it has a finished line. What
// comes next has another id.
func (t *translator) flushSegment() []any {
	var f []any
	if len(t.lines) > 0 {
		if t.lastStream != "" { // a line that never ended
			t.lines = append(t.lines, t.lastStream)
		}
		f = []any{t.reply()}
	}
	if f != nil || t.lastStream != "" {
		t.seg++
	}
	t.lines, t.lastStream = nil, ""
	return f
}

// apply maps one Event (already filtered to this session) to 0..n frames.
// Unknown event kinds yield nothing (forward compatible).
func (t *translator) apply(ev *pb.Event) []any {
	g, s := t.group, t.session
	if t.turn == "" {
		t.turn = fmtTs(ev.GetTs())
	}
	if f, ok := t.promptLine(ev); ok {
		return f
	}
	switch ev.GetEvent() {
	case "prompt":
		f := t.flushSegment()
		t.turn, t.seg, t.toolID = fmtTs(ev.GetTs()), 0, ""
		m := msgFrame{T: "msg", Group: g, Session: s, ID: "u-" + t.turn, Role: "user", Text: ev.GetMsg(), Ts: ev.GetTs(), ImageMime: promptImageMime(ev.GetMsg())}
		t.prompt, t.promptOpen = &m, true
		if t.live {
			f = append(f, turnFrame{T: "turn", Group: g, Session: s, State: "running"})
		}
		return append(f, m)
	case "stream":
		if !t.live {
			return nil
		}
		cur := ev.GetText()
		d, ok := appendDelta(t.lastStream, cur)
		if !ok { // another line: the end of the last one never came
			t.lines, t.linesTs = append(t.lines, t.lastStream), ev.GetTs()
			t.lastStream = ""
		}
		if t.lastStream == "" && cur != "" {
			d = t.lineBreak() + cur
		}
		t.lastStream = cur
		if d == "" {
			return nil
		}
		return []any{deltaFrame{T: "delta", Group: g, Session: s, ID: t.assistantID(), Text: d}}
	case "done", "response":
		return t.line(ev.GetText(), ev.GetTs())
	case "tool":
		f := t.flushSegment()
		t.toolID = "t-" + fmtTs(ev.GetTs()) + "-" + strconv.Itoa(t.seg)
		t.toolName, t.toolSummary, t.toolOut = ev.GetName(), truncHead(ev.GetInput(), maxSummary), ""
		t.seg++
		return append(f, toolFrame{T: "tool", Group: g, Session: s, ID: t.toolID, Name: t.toolName, Summary: t.toolSummary})
	case "tool_result_done": // all of it, and all that a history has of it
		if t.toolID == "" || ev.GetBody() == "" {
			return nil
		}
		n := maxToolOut
		if !t.live {
			n = maxPastToolOut
		}
		t.toolOut = truncTail(ev.GetBody(), n)
		return []any{toolFrame{T: "tool", Group: g, Session: s, ID: t.toolID, Name: t.toolName, Summary: t.toolSummary, Out: t.toolOut}}
	case "tool_result":
		if t.toolID == "" {
			return nil
		}
		more, first := ev.GetText(), t.toolOut == ""
		if !first {
			more = "\n" + more
		}
		t.toolOut = truncTail(t.toolOut+more, maxToolOut)
		if t.grow && !first && len(more) <= maxToolOut { // a longer one leaves nothing of what was there
			return []any{toolGrowFrame{T: "tool_grow", Group: g, Session: s, ID: t.toolID, Text: more}}
		}
		return []any{toolFrame{T: "tool", Group: g, Session: s, ID: t.toolID, Name: t.toolName, Summary: t.toolSummary, Out: t.toolOut}}
	case "err":
		return append(t.flushSegment(), msgFrame{T: "msg", Group: g, Session: s, ID: "e-" + fmtTs(ev.GetTs()), Role: "system", Text: ev.GetText(), Ts: ev.GetTs()})
	case "turn_end":
		f := t.flushSegment()
		if !t.live {
			return f
		}
		return append(f, turnFrame{T: "turn", Group: g, Session: s, State: "idle"})
	}
	return nil
}

// ---- usage ----

func ctxWindow(model string) int64 {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasSuffix(m, "[1m]"):
		return 1_000_000
	case strings.HasPrefix(m, "gpt-5") || strings.HasPrefix(m, "gpt-6"):
		return 272_000
	}
	return 200_000 // same table as tui/ctxfill.go ctxWindowFor
}

func num(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

// usageFromMetric builds a usage frame from a Metrics struct; ok=false when
// the daemon has no usage sample for the session yet.
func usageFromMetric(group, session, model string, metric map[string]any) (usageFrame, bool) {
	u, _ := metric["usage"].(map[string]any)
	if len(u) == 0 {
		return usageFrame{}, false
	}
	in := num(u["input_tokens"]) + num(u["cache_read_input_tokens"]) + num(u["cache_creation_input_tokens"])
	pct := float64(in) * 100 / float64(ctxWindow(model))
	return usageFrame{T: "usage", Group: group, Session: session, CtxPct: float64(int(pct*10)) / 10,
		TokensIn: in, TokensOut: num(u["output_tokens"])}, true
}

// ---- socket ----

type bucket struct {
	tokens float64
	last   time.Time
	// rate and burst default to ratePerSec and rateBurst when zero.
	rate, burst float64
}

func (b *bucket) allow(now time.Time) bool {
	if b.rate == 0 {
		b.rate, b.burst = ratePerSec, rateBurst
	}
	if b.last.IsZero() {
		b.tokens, b.last = b.burst, now
	}
	b.tokens += now.Sub(b.last).Seconds() * b.rate
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

type wsHandler struct {
	api daemonAPI
	// reloads, if set (-watch-static), pushes new web builds to clients.
	reloads *reloadHub
	// shell enables the sh_* frames (-shell): a terminal in the guest VMs.
	shell bool
	// activity, if set, follows every group's phase (stats.go).
	activity *activityHub
	// fleet is the last List and Resources answer, shared by all sockets.
	fleet fleetCache
	// recent caches each session's latest prompt and time (recent.go).
	recent recentCache
	// deleting are the groups with a delete or clear under way (sessverbs.go).
	deleting sync.Map
	// moding are the sessions with a session_mode under way (sessmode.go).
	moding sync.Map
	// conns are the open sockets, for what all of them must hear (sessclear.go).
	conns sync.Map
	// configuring are the groups with a config_set under way (config.go).
	configuring sync.Map
}

func newWSHandler(api daemonAPI) http.Handler { return newWSHandlerReload(api, nil) }

// newWSHandlerReload is newWSHandler that also pushes reloads from hub (nil: none).
func newWSHandlerReload(api daemonAPI, hub *reloadHub) http.Handler {
	return newWSHandlerOpts(api, hub, false, false)
}

// newWSHandlerOpts is newWSHandlerReload with the shared terminal on or off.
// live adds the activity and stats frames (stats.go).
func newWSHandlerOpts(api daemonAPI, hub *reloadHub, shell, live bool) http.Handler {
	h := &wsHandler{api: api, reloads: hub, shell: shell}
	if live {
		h.activity = newActivityHub(api)
	}
	// Origin==Host is enforced by wsGate before the upgrade; the
	// library's default handshake check is replaced by a no-op.
	return websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   h.serve,
	}
}

// conn is one WebSocket client. All writes go through send (mutex), since
// the subscription and watcher goroutines write concurrently.
type conn struct {
	h        *wsHandler
	ws       *websocket.Conn
	out      func(v any) error // one JSON text frame; swapped in tests
	ctx      context.Context
	wmu      sync.Mutex
	mu       sync.Mutex
	models   map[string]string
	subCan   context.CancelFunc
	errSince time.Time // logErr
	errCount int
	older    sync.Mutex         // held while older messages are fetched
	watchCan context.CancelFunc // ends the stats_watch
	// The subscribed session's stats: how to start sending them, how to end
	// it, and whether the client wants none now (holdStats).
	statsRun  func()
	statsCan  context.CancelFunc
	statsHeld bool
	watch     bool
	titles    int        // the state of the titles sent last (recentCache.gen)
	sh        *shellConn // the open shared terminal (shell.go), nil when none
}

func (c *conn) send(v any) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.ws != nil {
		_ = c.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
		// After the deadline, not before: this may just have undone the one that
		// the end of the login session set (serve).
		if err := c.ctx.Err(); err != nil {
			return err
		}
	}
	return c.out(v)
}

// errf tells the client what went wrong. The log gets the operation only: the
// rest may name a group, and logErr has the daemon's code.
func (c *conn) errf(msg string) {
	op, _, _ := strings.Cut(msg, ":")
	c.logErr(op, nil)
	_ = c.send(errFrame{T: "err", Msg: msg})
}

// logErr logs a failure without its text, at most errLogMax a minute for each
// socket, as a client may make one with every key.
func (c *conn) logErr(op string, err error) {
	c.mu.Lock()
	now := time.Now()
	if now.Sub(c.errSince) >= time.Minute {
		if n := c.errCount - errLogMax; n > 0 {
			log.Printf("ws: %d more errors", n)
		}
		c.errSince, c.errCount = now, 0
	}
	c.errCount++
	quiet := c.errCount > errLogMax
	c.mu.Unlock()
	switch {
	case quiet:
	case err != nil:
		log.Printf("ws: error: %s: %s", op, status.Code(err))
	default:
		log.Printf("ws: error: %s", op)
	}
}

const errLogMax = 20

func (h *wsHandler) serve(ws *websocket.Conn) {
	// Nothing before this line may call the daemon or send.
	session, leave, ok := passGate(ws)
	if !ok {
		return
	}
	defer leave()
	ws.MaxPayloadBytes = maxFrameBytes
	ctx, cancel := context.WithCancel(session)
	defer cancel()
	c := &conn{h: h, ws: ws, ctx: ctx, models: map[string]string{}}
	c.out = func(v any) error { return websocket.JSON.Send(ws, v) }
	h.conns.Store(c, true)
	defer h.conns.Delete(c)
	defer c.stopSub()
	defer c.closeShell()
	if h.reloads != nil {
		rc := h.reloads.sub()
		defer h.reloads.unsub(rc)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case rev := <-rc:
					_ = c.send(reloadFrame{T: "reload", Rev: rev})
				}
			}
		}()
	}
	// The login session ended: fail the read below, and a write that waits.
	stop := context.AfterFunc(ctx, func() { _ = ws.SetDeadline(time.Now()) })
	defer stop()
	var b bucket
	sb := bucket{rate: shellRatePerSec, burst: shellRateBurst}
	for {
		var raw []byte
		err := websocket.Message.Receive(ws, &raw)
		if ctx.Err() != nil {
			return // also when a frame was already buffered
		}
		if errors.Is(err, websocket.ErrFrameTooLarge) {
			// Never buffered: the library reads only the header and
			// discards the payload on the next Receive. Counts against
			// the rate limit like any other frame.
			if b.allow(time.Now()) {
				c.errf("frame too large (max 12 MiB)")
			}
			continue
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				log.Printf("ws: receive: %v", err)
			}
			return
		}
		lim := &b
		if isShellFrame(raw) {
			lim = &sb
		}
		if !lim.allow(time.Now()) {
			if f, ok := followFrame(raw); ok {
				// Only the last of these counts, and it waits for the daemon's sake.
				c.follow(f.Group, normSession(f.Session), f.Grow, time.Second)
				continue
			}
			c.rateLimited(raw)
			continue
		}
		c.handle(raw)
	}
}

// rateLimited refuses a frame. A message and an inbox answer hear it by req:
// without a result it would wait for one until it times out.
func (c *conn) rateLimited(raw []byte) {
	var f inFrame
	parsed := json.Unmarshal(raw, &f) == nil && f.Req != 0
	if parsed && (f.T == "send" || f.T == "steer" || f.T == "steer_queued") {
		c.sent(f, "rate limited, nothing was sent", false)
		return
	}
	if parsed && f.T == "inbox_act" {
		_ = c.send(inboxResult{T: "inbox_result", Req: f.Req, Msg: "rate limited, nothing was sent"})
		return
	}
	if json.Unmarshal(raw, &f) == nil && f.T == "history" && f.Batch {
		if f.Before > 0 {
			_ = c.send(historyFrame{T: "history", Group: f.Group, Session: normSession(f.Session), Before: f.Before, Events: []any{}, Msg: "history: rate limited"})
		}
		return
	}
	c.errf("rate limited")
}

// handle dispatches one client frame. Bad JSON gets an err frame; an
// unknown "t" is ignored (contract: forward compatible).
func (c *conn) handle(raw []byte) {
	var f inFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		c.errf("bad frame: " + err.Error())
		return
	}
	named := f.Session // session_mode repeats it, session_clear tells no name from "default"
	f.Session = normSession(f.Session)
	switch f.T {
	case "auth": // proved already (passGate), or -no-auth
		_ = c.send(readyFrame{T: "ready"})
	case "list":
		c.list()
		c.startWatch()
	case "sub":
		if f.Hold {
			c.follow(f.Group, f.Session, f.Grow, 0)
		} else {
			c.sub(f.Group, f.Session)
		}
	case "stats_watch":
		c.watchStats(f.Refs)
	case "stats_hold", "stats_live":
		c.holdStats(f.T == "stats_hold")
	case "history":
		c.history(f)
	case "send":
		c.sendMsg(f)
	case "steer":
		c.steer(f)
	case "steer_queued":
		c.steerQueued(f)
	case "sh_open", "sh_in", "sh_resize", "sh_close":
		c.shellFrame(f)
	case "inbox_act":
		c.inboxAct(f)
	case "session_create":
		c.sessionCreate(f.Group, f.Session)
	case "session_delete":
		go c.sessionDelete(f.Group, f.Session, f.Force)
	case "session_clear":
		go c.sessionClear(f.Group, named)
	case "session_mode":
		go c.sessionMode(f.Group, named, f.Mode)
	case "pin_group", "pin_session":
		c.pin(f)
	case "config_get", "config_models", "config_set":
		go c.configFrame(strings.TrimPrefix(f.T, "config_"), f)
	case "interrupt":
		ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
		defer cancel()
		r, err := c.h.api.Interrupt(ctx, &pb.GroupReq{Group: f.Group, Session: f.Session})
		c.result("interrupt", err, r.GetOk(), r.GetError())
	}
}

func (c *conn) result(op string, err error, ok bool, msg string) {
	switch {
	case err != nil:
		c.logErr(op, err)
		_ = c.send(errFrame{T: "err", Msg: op + ": " + err.Error()})
	case !ok:
		c.errf(op + ": " + msg)
	}
}

func (c *conn) groupsFrom(groups map[string]*pb.GroupInfo) groupsFrame {
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	var goals []*pb.GoalItem
	if r, err := c.h.api.GoalList(ctx, &pb.GoalListReq{}); err == nil && r.GetOk() {
		goals = r.GetGoals()
	} else if err != nil {
		log.Printf("ws: GoalList: %v", err)
	}
	c.mu.Lock()
	if c.h.activity != nil {
		names := make([]string, 0, len(groups))
		for n := range groups {
			names = append(names, n)
		}
		c.h.activity.ensure(names)
	}
	for n, gi := range groups {
		c.models[n] = gi.GetModel()
	}
	c.mu.Unlock()
	out := buildGroups(groups, goals)
	return groupsFrame{T: "groups", NoShell: !c.h.shell, Groups: out}
}

// sendGroups sends the groups with the titles the cache has (recent.go).
func (c *conn) sendGroups(f groupsFrame) error {
	gen := c.h.recent.annotate(f.Groups)
	c.mu.Lock()
	c.titles = gen
	c.mu.Unlock()
	return c.send(f)
}

// loadTitles brings the titles up to date, which may take seconds, and reports
// whether the client lacks some of them.
func (c *conn) loadTitles(f groupsFrame) bool {
	gen := c.h.recent.load(c.ctx, c.h.api, f.Groups)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.titles != gen && c.ctx.Err() == nil
}

// list sends the groups. Their titles load meanwhile: this runs on the socket's
// only reader, and a message must not wait for them.
func (c *conn) list() {
	if f, ok := c.listOnce(); ok {
		go func() {
			if c.loadTitles(f) {
				c.listOnce() // as they are now, not as they were before the load
			}
		}()
	}
}

func (c *conn) listOnce() (f groupsFrame, ok bool) {
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := c.h.api.List(ctx, &pb.ListReq{})
	if err != nil || !r.GetOk() {
		c.result("list", err, r.GetOk(), r.GetError())
		return f, false
	}
	f = c.groupsFrom(r.GetGroups())
	return f, c.sendGroups(f) == nil
}

// startWatch pushes a fresh groups frame whenever WatchState reports a
// change, at most once per groupsDebounce. Started by the first list.
func (c *conn) startWatch() {
	c.mu.Lock()
	if c.watch {
		c.mu.Unlock()
		return
	}
	c.watch = true
	c.mu.Unlock()
	c.startActivity()
	c.startInbox()
	go func() {
		st, err := c.h.api.WatchState(c.ctx, &pb.WatchReq{})
		if err != nil {
			log.Printf("ws: WatchState: %v", err)
			return
		}
		frames := make(chan *pb.StateFrame, 1)
		go func() {
			defer close(frames)
			for {
				fr, err := st.Recv()
				if err != nil {
					return
				}
				// Only the newest state counts. The daemon sends one per
				// change, so the last of a burst must not be dropped.
				select {
				case <-frames:
				default:
				}
				frames <- fr
			}
		}()
		for fr := range frames {
			f := c.groupsFrom(fr.GetGroups())
			if c.sendGroups(f) != nil || c.loadTitles(f) && c.sendGroups(f) != nil {
				return
			}
			select {
			case <-time.After(groupsDebounce):
			case <-c.ctx.Done():
				return
			}
		}
	}()
}

func (c *conn) stopSub() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subCan != nil {
		c.subCan()
		c.subCan = nil
	}
}

// sub replaces the socket's subscription with (group, session).
// A client from before "hold" asks for the history itself.
func (c *conn) sub(group, session string) {
	c.stopSub()
	ctx, cancel := context.WithCancel(c.ctx)
	c.mu.Lock()
	c.subCan = cancel
	c.mu.Unlock()
	st, err := c.h.api.SubscribeGroup(ctx, &pb.SubscribeReq{Group: group})
	if err != nil {
		cancel()
		c.errf("sub: " + err.Error())
		return
	}
	// The daemon sends headers only once the subscriber is registered
	// (grpc_server.go SubscribeGroup). Waiting for them means a send the
	// client issues after this sub cannot emit its prompt into the gap.
	if _, err := st.Header(); err != nil {
		cancel()
		c.errf("sub: " + err.Error())
		return
	}
	go c.pump(ctx, st, group, session)
	if c.h.activity != nil {
		c.startStats(ctx, group, session)
	}
}

func (c *conn) pump(ctx context.Context, st grpc.ServerStreamingClient[pb.Event], group, session string) {
	tr := &translator{group: group, session: session, live: true}
	q := &queueFeed{c: c, group: group, session: session}
	if q.refresh(ctx) != nil {
		return
	}
	for {
		ev, err := st.Recv()
		if err != nil {
			if ctx.Err() == nil {
				q.lost()
				c.errf("sub closed: " + err.Error())
			}
			return
		}
		if normSession(ev.GetSession()) != session {
			continue
		}
		if ev.GetEvent() == "queue" {
			if q.refresh(ctx) != nil {
				return
			}
			continue
		}
		frames := tr.apply(ev)
		q.mark(ev, frames)
		for _, f := range frames {
			if c.send(f) != nil {
				return
			}
		}
		if ev.GetEvent() == "turn_end" {
			c.usage(group, session)
		}
	}
}

func (c *conn) usage(group, session string) {
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := c.h.api.Metrics(ctx, &pb.MetricsReq{Group: group, Session: session})
	if err != nil || !r.GetOk() || r.GetMetric() == nil {
		return
	}
	c.mu.Lock()
	model, known := c.models[group]
	c.mu.Unlock()
	if !known {
		if l, err := c.h.api.List(ctx, &pb.ListReq{}); err == nil {
			model = l.GetGroups()[group].GetModel()
		}
	}
	if u, ok := usageFromMetric(group, session, model, r.GetMetric().AsMap()); ok {
		_ = c.send(u)
	}
}

func (c *conn) history(f inFrame) {
	if f.Batch {
		if f.Before > 0 { // the recent ones come with the sub
			go c.historyBefore(f)
		}
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := c.h.api.History(ctx, &pb.HistoryReq{Group: f.Group, Before: f.Before, Session: &f.Session}, historyRecv)
	if err != nil || !r.GetOk() {
		c.result("history", err, r.GetOk(), r.GetError())
		return
	}
	tr := &translator{group: f.Group, session: f.Session}
	for _, ev := range r.GetEvents() {
		if normSession(ev.GetSession()) != f.Session {
			continue
		}
		for _, fr := range tr.apply(ev) {
			if c.send(fr) != nil {
				return
			}
		}
	}
	for _, fr := range tr.flushSegment() { // the last reply: history has no turn ends
		if c.send(fr) != nil {
			return
		}
	}
}

// promptLine folds the daemon's image line back into the user msg it
// belongs to. The daemon appends "[image: .cs/uploads/img-..]" as the last
// line of a prompt with an image ("[video: ..]" for a video, upload.go); its
// transcript parser reports that line as a plain "done" line right after the
// prompt, which would otherwise become an assistant segment (and be
// overwritten by the reply sharing its id). The same goes for every further
// line of a prompt. Any other event closes the prompt. It returns the updated
// user msg frame.
func (t *translator) promptLine(ev *pb.Event) ([]any, bool) {
	if !t.promptOpen {
		return nil, false
	}
	if ev.GetEvent() == "prompt" {
		return nil, false
	}
	line := ev.GetText()
	// The daemon stamps a reply before its first content, so a line with the
	// prompt's own time is the rest of what the user wrote.
	if t.prompt != nil && ev.GetTs() > 0 && ev.GetTs() == t.prompt.Ts && (ev.GetEvent() == "done" || ev.GetEvent() == "stream") {
		if ev.GetEvent() == "stream" { // half of such a line, the whole one follows
			return nil, true
		}
		m := *t.prompt
		m.Text += "\n" + line
		m.ImageMime = promptImageMime(m.Text)
		t.prompt = &m
		return []any{m}, true
	}
	if ev.GetEvent() != "done" || t.prompt == nil || !sentVideoLine(line) && (promptImageMime(line) == "" || !strings.HasPrefix(line, "[image: ")) {
		t.promptOpen = false
		return nil, false
	}
	m := *t.prompt
	m.Text += "\n" + line
	m.ImageMime = promptImageMime(m.Text)
	t.prompt, t.promptOpen = &m, false
	return []any{m}, true
}

// promptImageMime is the image_mime of a user msg (contract): the daemon
// stages a sent image and folds it into the prompt as a last line
// "[image: <path>]" (daemon processAttachments), so the transcript carries
// the path but no mime. The mime follows the staged file's extension
// (.cs/uploads/img-<n>-<hex>.<ext>, named from the sent mime); "" when the
// prompt has no image.
func promptImageMime(msg string) string {
	i := strings.LastIndex(msg, "\n[image: ")
	if i < 0 {
		if !strings.HasPrefix(msg, "[image: ") {
			return ""
		}
		i = -1
	}
	line := strings.TrimSpace(msg[i+1:])
	if !strings.HasSuffix(line, "]") || strings.Contains(line, "\n") {
		return ""
	}
	p := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(line, "[image: "), "]"))
	if !strings.HasPrefix(p, ".cs/uploads/img-") || strings.Count(p, "/") != 2 || strings.ContainsAny(p, " \\") {
		return ""
	}
	switch {
	case strings.HasSuffix(p, ".png"):
		return "image/png"
	case strings.HasSuffix(p, ".jpg"), strings.HasSuffix(p, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(p, ".gif"):
		return "image/gif"
	case strings.HasSuffix(p, ".webp"):
		return "image/webp"
	}
	return ""
}
