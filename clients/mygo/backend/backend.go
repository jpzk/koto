// Package backend is the seam between the MyGo client's UI and koto.
//
// It follows the shared contract (goal/mygo-plan/contract.md, v0): the UI
// talks to a Backend; the mock implements it in phase 1, a WebSocket
// implementation joins the koto-web bridge later. Event mirrors the
// bridge's server->client frames field for field, so the ws backend can
// decode frames straight into it.
package backend

import (
	"context"
	"errors"
)

// ErrBadCode: the bridge refused the pairing code. It does not say why, so a
// guesser cannot tell a wrong code from a dead one.
var ErrBadCode = errors.New("code refused (wrong, used or expired)")

// Event kinds, the "t" of a bridge frame. Unknown kinds must be ignored.
const (
	EvGroups = "groups"
	EvMsg    = "msg"
	EvDelta  = "delta"
	EvTool   = "tool"
	// EvToolGrow: more output of a running tool (ID, Text), see GrowOut.
	EvToolGrow = "tool_grow"
	EvUsage    = "usage"
	EvTurn     = "turn"
	EvErr      = "err"
	// EvActivity is a group's phase (Phase, Detail, Since; Phase "" =
	// idle), for every group. EvStats is the subscribed session's Stats.
	EvActivity = "activity"
	EvStats    = "stats"
	// EvInbox is the operator inbox (Items), a full snapshot on each change.
	EvInbox = "inbox"
	// EvFleet is what WatchStats asked for: TokS and Cards, one per tick.
	EvFleet = "fleet"
	// EvQueue is the subscribed session's waiting prompts (Queue, More), all
	// of them on each change. A daemon that cannot tell sends none.
	EvQueue = "queue"
	// EvCleared: another client cleared (Group, Session): its messages are gone.
	EvCleared = "cleared"
	// EvHistory is the recent transcript in one piece (Events), or why there
	// is none (Msg).
	EvHistory = "history"
)

// Roles of a Msg.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleSystem    = "system"
	RoleTool      = "tool"
)

// Turn states of an EvTurn event.
const (
	TurnRunning = "running"
	TurnIdle    = "idle"
)

// Goal is an autopilot run attached to a session.
type Goal struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Iteration int    `json:"iteration"`
	Max       int    `json:"max"`
}

// Job is a cs-job background job attached to a session.
type Job struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Cmd    string `json:"cmd"`
}

// Session is a chat session of a group.
type Session struct {
	Name   string `json:"name"`
	Unread int    `json:"unread"`
	Goals  []Goal `json:"goals"`
	Jobs   []Job  `json:"jobs"`
	// Title is the session's latest prompt and Last the time of its
	// latest message (unix seconds), when the bridge knows them.
	Title string  `json:"title,omitempty"`
	Last  float64 `json:"last,omitempty"`
	// Mode is the permission mode, "plan" or "confirm"; "" is yolo (tools
	// run unasked). Pending counts the open tool approvals.
	Mode    string `json:"mode,omitempty"`
	Pending int    `json:"pending,omitempty"`
	// Gone: the daemon does not list this session (its goal finished, it was
	// removed); it is here only for the goals and jobs that name it.
	Gone bool `json:"gone,omitempty"`
	// Queued counts the prompts that wait.
	Queued int `json:"queued,omitempty"`
	// Pin is the session's place in the order of pinning, over all sessions
	// and groups; 0 = not pinned.
	Pin int64 `json:"pin,omitempty"`
}

// Group is a koto group (one guest VM) with its sessions.
type Group struct {
	Name     string    `json:"name"`
	Running  bool      `json:"running"`
	Model    string    `json:"model"`
	Effort   string    `json:"effort,omitempty"` // reasoning effort; "" = not set
	Sessions []Session `json:"sessions"`
	// NewMode is the permission mode a session created here starts in, ""
	// is yolo.
	NewMode string `json:"new_mode,omitempty"`
	// Modes are the permission modes a session here can be given: "plan",
	// "confirm", "yolo". None: an older bridge, which cannot change one.
	Modes []string `json:"modes,omitempty"`
	Pin   int64    `json:"pin,omitempty"` // as Session.Pin
	// CanPin: the daemon keeps pins. An older one, or an older bridge, does
	// not say so, and then nothing here can be pinned.
	CanPin bool `json:"can_pin,omitempty"`
}

// maxToolOut is how much output of a tool the bridge keeps, and so the client.
const maxToolOut = 64 << 10

// GrowOut is a tool's output out with more behind it, cut as the bridge cuts
// it (truncTail there): its end, from the start of a character.
func GrowOut(out, more string) string {
	s := out + more
	if len(s) <= maxToolOut {
		return s
	}
	cut := len(s) - maxToolOut
	for cut < len(s) && s[cut]&0xC0 == 0x80 {
		cut++
	}
	return s[cut:]
}

// Msg is one transcript entry, the "msg" frame without its "t".
type Msg struct {
	Group     string  `json:"group"`
	Session   string  `json:"session"`
	ID        string  `json:"id"`
	Role      string  `json:"role"`
	Text      string  `json:"text"`
	TS        float64 `json:"ts"`
	ImageMime string  `json:"image_mime,omitempty"`
}

// Event is one bridge->client frame. T selects which fields are set:
//
//	groups: Groups
//	msg:    Group Session ID Role Text TS ImageMime
//	delta:  Group Session ID Text            (append Text to msg ID)
//	tool:   Group Session ID Name Summary Out
//	tool_grow: Group Session ID Text         (append Text to tool ID's Out)
//	usage:  Group Session CtxPct TokensIn TokensOut
//	turn:   Group Session State              (running|idle)
//	err:    Msg
type Event struct {
	T         string      `json:"t"`
	Groups    []Group     `json:"groups,omitempty"`
	NoShell   bool        `json:"no_shell,omitempty"` // EvGroups: no shared terminal there
	Group     string      `json:"group,omitempty"`
	Session   string      `json:"session,omitempty"`
	ID        string      `json:"id,omitempty"`
	Role      string      `json:"role,omitempty"`
	Text      string      `json:"text,omitempty"`
	TS        float64     `json:"ts,omitempty"`
	ImageMime string      `json:"image_mime,omitempty"`
	Name      string      `json:"name,omitempty"`
	Summary   string      `json:"summary,omitempty"`
	Out       string      `json:"out,omitempty"`
	CtxPct    float64     `json:"ctx_pct,omitempty"`
	TokensIn  int         `json:"tokens_in,omitempty"`
	TokensOut int         `json:"tokens_out,omitempty"`
	State     string      `json:"state,omitempty"`
	Msg       string      `json:"msg,omitempty"`
	Phase     string      `json:"phase,omitempty"`
	Detail    string      `json:"detail,omitempty"`
	Since     float64     `json:"since,omitempty"`
	Stats     *Stats      `json:"stats,omitempty"`
	Items     []InboxItem `json:"items,omitempty"` // EvInbox: the whole inbox
	// EvFleet: every group's output tokens/s, the sessions asked for, and the
	// host, nil when it is unknown
	TokS  float64        `json:"tok_s,omitempty"`
	Cards []SessionStats `json:"sessions,omitempty"`
	Host  *HostStats     `json:"host,omitempty"`
	// EvQueue, in the order they run; More wait past those. On a user msg,
	// QID is the waiting prompt it was.
	Queue []Queued `json:"queue,omitempty"`
	More  int      `json:"more,omitempty"`
	QID   string   `json:"qid,omitempty"`
	// EvHistory: msg and tool events, oldest first, each id once. Before is
	// what History was asked for (0: the recent ones, which are the state);
	// Older gets the ones before these, 0: there are none.
	Before float64 `json:"before,omitempty"`
	Older  float64 `json:"older,omitempty"`
	Events []Event `json:"events,omitempty"`
}

// AsMsg returns the Msg of a "msg" event.
func (e Event) AsMsg() Msg {
	return Msg{Group: e.Group, Session: e.Session, ID: e.ID, Role: e.Role, Text: e.Text, TS: e.TS, ImageMime: e.ImageMime}
}

// Backend is everything the UI needs from koto. Implementations must be
// safe for concurrent use; the UI calls them off its main thread.
type Backend interface {
	// Groups returns the groups with their sessions, goals and jobs.
	Groups(ctx context.Context) ([]Group, error)
	// Subscribe streams a session's events until ctx is done, when the
	// channel is closed. The recent transcript comes as one "history"
	// event, ahead of the live events and again after a reconnect.
	Subscribe(ctx context.Context, group, session string) (<-chan Event, error)
	// History asks for messages older than before (a unix ts in seconds;
	// 0 means newest). They come as an EvHistory of the subscription, or are
	// returned, oldest first.
	History(ctx context.Context, group, session string, before float64) ([]Msg, error)
	// Send posts a user message; its echo and the reply arrive as events.
	// While a turn runs it waits in the queue. An error means that it was
	// refused, or that nobody confirmed it.
	Send(ctx context.Context, group, session, text string, img *Image) error
	// Steer injects text into the running turn.
	// Where that has no room the text waits in the queue. Errors as Send.
	Steer(ctx context.Context, group, session, text string) error
	// Interrupt stops the running turn.
	Interrupt(ctx context.Context, group, session string) error
}

// Shell is a live shared terminal: the tmux session in a group's VM that
// the TUI's /shell and the group's agent ($KOTO_SHELL_SESSION) attach to.
type Shell interface {
	// Out delivers the pty's output in order, then one ShellOut with End
	// set, then closes.
	Out() <-chan ShellOut
	// Write sends bytes to the pty: keystrokes, pastes, terminal replies.
	Write(p []byte) error
	// Resize tells the pty its size in cells.
	Resize(cols, rows int) error
	// Close detaches. The tmux session lives on in the VM.
	Close() error
}

// ShellOut is one piece of a Shell's output, or its end (End, with Err
// saying why when it did not end cleanly).
type ShellOut struct {
	Data []byte
	End  bool
	Err  string
}

// ShellBackend is a Backend that can attach a shared terminal. tmux names
// the session: "koto-shell" for a group's default chat session,
// "koto-shell-<name>" for a named one (TmuxSession).
type ShellBackend interface {
	Shell(ctx context.Context, group, tmux string, cols, rows int) (Shell, error)
}

// TmuxSession is the tmux session of a chat session's shared terminal, the
// TUI's and the agent's convention.
func TmuxSession(chatSession string) string {
	if chatSession == "" || chatSession == "default" || chatSession == "-" {
		return "koto-shell"
	}
	return "koto-shell-" + chatSession
}

// Stats are a session's live indicators, koto-tui's top-right and bottom
// chips. Fractions are 0..1; -1 means unknown, and the UI leaves it out.
type Stats struct {
	TokS     float64 `json:"tok_s"`       // the group's output tokens/s
	TokSAll  float64 `json:"tok_s_all"`   // the fleet's
	Ctx      float64 `json:"ctx"`         // context window fill
	Cache    float64 `json:"cache"`       // cache hit of the last call
	RL5h     float64 `json:"rl_5h"`       // 5h rate-limit window used
	RL5hEnds int64   `json:"rl_5h_reset"` // unix seconds it resets
	RL7d     float64 `json:"rl_7d"`       // 7d window used
	CPU      float64 `json:"cpu"`         // the group VM's cpu, all vcpus
	Mem      float64 `json:"mem"`         // its memory
	Space    float64 `json:"space"`       // its /workspace filesystem
	// nil from a bridge that does not send them: unknown.
	VM   *VMStats    `json:"vm,omitempty"`
	Info *GroupStats `json:"info,omitempty"`
}

// InboxItem is one inbox entry. Kind: "approval" (a tool call waiting in a
// confirm session), "ask" (a decision with Options), "plan" (a goal plan
// to approve; ID is the goal's id) or "note" (a notification).
type InboxItem struct {
	Kind     string   `json:"kind"`
	ID       string   `json:"id"`
	Group    string   `json:"group"`
	Session  string   `json:"session"`
	Title    string   `json:"title"`
	Body     string   `json:"body,omitempty"`
	Options  []string `json:"options,omitempty"`
	Severity string   `json:"severity,omitempty"`
	TS       float64  `json:"ts"`
	Deadline float64  `json:"deadline,omitempty"`
	// Source is who raised a note: "guest" (the group's own agent), "daemon"
	// (koto) or "" (not known). Mode and MaxIter are a plan's permission mode
	// and iteration cap; "" and 0 if the daemon did not say.
	Source  string `json:"source,omitempty"`
	Mode    string `json:"mode,omitempty"`
	MaxIter int    `json:"max_iter,omitempty"`
	// Input is an approval's whole tool input, the JSON the agent wrote;
	// Body is only its short summary.
	Input string `json:"input,omitempty"`
}

// InboxAct answers an inbox item: Allow (approval, plan), Option (ask,
// 1-based), Text (a note to the agent, or the re-plan reason); for notes
// it dismisses ID, or every one of IDs.
type InboxAct struct {
	Kind, ID, Group, Session string
	IDs                      []string
	Allow                    bool
	Option                   int
	Text                     string
}

// AnsweredError is InboxAct's error when an earlier answer stands: the TUI,
// another browser or the deadline was first, and nothing changed. Decision
// is that answer: "allow", "deny", "timeout", for a plan also "replan" and
// "cancel".
type AnsweredError struct{ Decision string }

func (e AnsweredError) Error() string { return "already answered (" + e.Decision + ")" }

// InboxBackend is a Backend with the operator inbox. InboxAct returns once
// the daemon took the answer; an error says why it did not. An answer is
// sent at most once: a dropped connection is an error, never a resend.
type InboxBackend interface {
	InboxAct(ctx context.Context, act InboxAct) error
}
