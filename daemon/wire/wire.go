// Package wire holds the daemon's JSON wire types. The client-facing
// transport is gRPC (see protocol/koto.proto and the generated pb);
// these JSON types survive in two places: the per-group FIFO ctl plane
// (ctl.go serializes them as line-delimited JSON over ctl/ctl.out) and as
// the in-memory event/state shapes the daemon converts to and from the
// generated pb messages.
//
// This package is daemon-internal. It used to live in the shared
// koto-protocol module, but the cross-project contract is now the proto
// alone: the TUI and the Android app consume only koto.proto (or its
// committed generated code), never these types.
package wire

import "encoding/json"

// ---- Event ----------------------------------------------------------------

// Event is the streaming frame the daemon pushes to subscribers. All
// variant-specific fields use omitempty so each event carries only the
// keys relevant to its type. Ts is wire-emitted as float seconds
// (Python time.time() compatibility — clients that want int64 truncate
// at use sites).
type Event struct {
	Event      string  `json:"event"`
	Group      string  `json:"group"`
	Ts         float64 `json:"ts,omitempty"`
	Msg        string  `json:"msg,omitempty"`
	Text       string  `json:"text,omitempty"`
	Name       string  `json:"name,omitempty"`
	Input      string  `json:"input,omitempty"`
	Words      int     `json:"words,omitempty"`
	Body       string  `json:"body,omitempty"`
	Historical bool    `json:"historical,omitempty"`
	// ID identifies the schedule that produced a `sched_fired` event so the
	// TUI can correlate the firing back to its row in /sched list.
	ID string `json:"id,omitempty"`
	// Seq is the per-group monotonic sequence number the daemon assigns to
	// live streaming frames (see koto.proto Event.seq). Zero for events
	// re-parsed from the log by the History RPC.
	Seq uint64 `json:"seq,omitempty"`
	// Session within the group this frame belongs to ("" = the default
	// session; see koto.proto Event.session). Stamped by the log parser
	// from the [[session]] turn markers.
	Session string `json:"session,omitempty"`
	// Severity and Title carry the notification payload (event ==
	// "notification"): severity is "high" | "normal" (clamped by the ctl
	// verb; clients treat unknown as normal), title the short headline.
	// The message body rides Text.
	Severity string `json:"severity,omitempty"`
	Title    string `json:"title,omitempty"`
	// Deadline (event == "approval_request"): unix seconds at which the host
	// denies the request (daemon/approvals.go).
	Deadline float64 `json:"deadline,omitempty"`
	// Kind / Options (event == "approval_request"): kind "ask" is a goal's
	// decision request (daemon/goal_ask.go) — Text is the question, Options
	// the choices; "" is a tool approval.
	Kind    string   `json:"kind,omitempty"`
	Options []string `json:"options,omitempty"`
}

// GroupInfo is the value shape of the `groups` map in ListResp.
type GroupInfo struct {
	Port    int  `json:"port"`
	Running bool `json:"running"`
	// Provider is the per-group LLM backend, taken from config.json. Empty
	// or "claudesdk" mean the Claude-via-proxy path; "venice" routes to
	// api.venice.ai; "openai" runs Codex CLI against OpenAI/ChatGPT.
	// Exposed in list so clients (TUI) can render per-provider markers
	// without a second config round-trip per group.
	Provider string `json:"provider,omitempty"`
	// Model is the EFFECTIVE model the group runs (daemon's groupModelName):
	// the config.json `model` if set, else the provider default —
	// claude-sonnet-5 for claudesdk (defaultClaudeModel) or kimi-k2.5 for
	// venice (defaultVeniceModel). Never empty in practice; the TUI's
	// "(default)" fallback survives only for old daemons.
	Model string `json:"model,omitempty"`
	// Effort is the configured reasoning-effort knob (config.json's `effort`
	// field). Only consumed by claudesdk; the venice path ignores it. Empty
	// when unset.
	Effort string `json:"effort,omitempty"`
	// Stalled is set when the daemon delivered a message but never observed
	// the turn's [[turn_end]] within its wait window — i.e. the sidecar's
	// FIFO loop is wedged (dead/hung), not merely running a slow turn (the
	// per-turn watchdog in entrypoint.sh bounds those). Cleared the moment any
	// turn_end is observed for the group. Lets clients flag a wedged group
	// instead of showing it as healthily "running".
	Stalled bool `json:"stalled,omitempty"`
	// Queued is the number of messages waiting in the group's send queue —
	// enqueued but not yet started (the in-flight turn is NOT counted). Lets
	// clients show backlog/backpressure per group. Zero (the common case) is
	// omitted from the wire.
	Queued int `json:"queued,omitempty"`
	// Sessions lists the group's named sessions (sorted; the default
	// session is implicit and never listed). See koto.proto.
	Sessions []string `json:"sessions,omitempty"`
	// Jobs is the daemon's mirror of the group's background jobs (cs-job),
	// each attributed to the chat session that launched it. See koto.proto
	// JobInfo and daemon/jobs.go.
	Jobs []JobInfo `json:"jobs,omitempty"`
	// TokPerSec is this group's output-token throughput over the daemon's
	// trailing window (daemon/tokrate.go). 0 = idle.
	TokPerSec float64 `json:"tok_per_sec,omitempty"`
	// Network is the effective egress profile (none|wan|lan|full) and Root
	// the effective sudo grant, both read from config.json (groupNetwork /
	// groupRoot — legacy `internet` already mapped). Exposed so clients can
	// render a fleet overview without a per-group Config round-trip.
	Network string `json:"network,omitempty"`
	Root    bool   `json:"root,omitempty"`
	// Allow is the effective egress allowlist (canonical entries; empty = no
	// narrowing). A corrupt stored list shows as one "!invalid" marker and
	// is enforced as deny-all.
	Allow []string `json:"allow,omitempty"`
	// Pin and SessionPins are the pins of the group and of its sessions, by
	// the order in which they were pinned (daemon/pins.go). See koto.proto.
	Pin         int64            `json:"pin,omitempty"`
	SessionPins map[string]int64 `json:"session_pins,omitempty"`
	// SessionOrigins maps each live goal session whose goal was set from a
	// NAMED session to that origin session (goals.go goalSessionOrigins), so
	// clients can nest the goal rows under it; a goal session absent here
	// nests under the default session, where its handoff lands. See koto.proto.
	SessionOrigins map[string]string `json:"session_origins,omitempty"`
	// SessionModes: per-session permission mode, non-yolo sessions only (key
	// "" = default session). Host registry (session_modes.go).
	SessionModes map[string]string `json:"session_modes,omitempty"`
	// PendingApprovals: open tool-approval requests per session (key "" =
	// default session); absent = none (daemon/approvals.go).
	PendingApprovals map[string]int32 `json:"pending_approvals,omitempty"`
	// QueuedSessions counts the waiting prompts per session; key "" = default.
	QueuedSessions map[string]int32 `json:"queued_sessions,omitempty"`
}

// JobInfo is one background job (sidecar/cs-job) in a group's guest. Mirrors
// koto.proto JobInfo.
type JobInfo struct {
	ID      string `json:"id"`
	Session string `json:"session,omitempty"` // "" = default session
	Status  string `json:"status"`            // running | done | orphaned | unknown
	RC      string `json:"rc,omitempty"`
	Cmd     string `json:"cmd,omitempty"`
	Started int64  `json:"started,omitempty"`
	OutSize int64  `json:"out_size,omitempty"`
	Group   string `json:"group,omitempty"` // set in JobsResp entries
}

// ---- Request envelopes ----------------------------------------------------

// CmdEnvelope is the dispatch peek — every request is unmarshalled into this
// first to read Cmd, then re-unmarshalled into the typed request below.
type CmdEnvelope struct {
	Cmd string `json:"cmd"`
}

// SpawnReq is the ctl plane's spawn verb (main only). Group is the whole
// payload: the gRPC SpawnReq's provider/model/size have no counterpart here —
// ctl.go calls ensure() directly, so any such key would decode and then be
// silently dropped. A ctl spawn takes the group's config.json defaults; set
// the knobs afterwards with config_set. `main` is likewise absent: ctl.go
// forces main:false regardless of what is sent.
type SpawnReq struct {
	Group string `json:"group"`
}

type SendReq struct {
	Group string `json:"group"`
	Msg   string `json:"msg"`
	// Session to deliver the turn into ("" = default; see koto.proto
	// SendReq.session).
	Session string `json:"session,omitempty"`
	// Reply (ctl plane, main only) arms a one-shot report window on the
	// target group: it may answer back ONCE via the `report` verb, delivered
	// to main as a turn when the group says the task is complete — this
	// turn or several turns later (see daemon/report.go). Without an armed
	// window a group's report is refused, so the "non-main groups cannot
	// push to main" invariant holds: callbacks are solicited, not a channel.
	Reply bool `json:"reply,omitempty"`
	// FromSession is the delegating session inside MAIN ("" = default) that
	// the report should wake. Advisory attribution (main's sessions share
	// one uid, like job_done's session field): malformed or reserved values
	// degrade to the default session, never error.
	FromSession string `json:"from_session,omitempty"`
	// Queued (steer only) promotes a prompt already queued in the session
	// instead of steering with new text (steer_queued.go); Msg, when set,
	// must equal the queued text.
	Queued bool `json:"queued,omitempty"`
}

// GroupReq covers stop / destroy / restart / clear — all take `group`.
// Session is read by clear only: "" = whole group, "-"/"default" = the
// default session, a name = that session (see koto.proto GroupReq), and so
// is KeepListed: that session stays on the group's list.
type GroupReq struct {
	Group      string `json:"group"`
	Session    string `json:"session,omitempty"`
	KeepListed bool   `json:"keep_listed,omitempty"`
}

// ConfigReq uses RawMessage per field so the dispatcher can distinguish
// three states: absent (nil), clear (`""`, `null`, `[]`), and set
// (non-empty literal).
type ConfigReq struct {
	Group    string          `json:"group"`
	Model    json.RawMessage `json:"model,omitempty"`
	Effort   json.RawMessage `json:"effort,omitempty"`
	Ports    json.RawMessage `json:"ports,omitempty"`
	Provider json.RawMessage `json:"provider,omitempty"`
	// Network is the group's egress profile: "none" (default — the guest has
	// no NIC; the proxy reaches only the LLM upstream), "wan" (real L3
	// gateway, public internet only — LAN blocked), "lan" (LAN only), or
	// "full" (both). See fcnet.go. Applies on /restart.
	Network json.RawMessage `json:"network,omitempty"`
	// Internet is the DEPRECATED pre-rename profile key (none|full). Still
	// accepted from old clients; the daemon maps full→network=wan and
	// migrates the stored key (applyConfig).
	Internet json.RawMessage `json:"internet,omitempty"`
	// Size is the machine preset: "small" (default) | "medium" | "large" | "xlarge" —
	// sets vCPU, RAM, and workspace disk together. Applies on /restart.
	Size json.RawMessage `json:"size,omitempty"`
	// Root is passwordless-sudo-in-guest: "yes" | "no" (default). The microVM's
	// KVM boundary contains root-in-guest, so it doesn't widen the host blast
	// radius. Applies on /restart (fc-agent installs the sudoers grant at boot).
	Root json.RawMessage `json:"root,omitempty"`
	// Autostart is "yes" | "no" (default): boot this group's microVM as soon as
	// the daemon starts, instead of lazily on its first message. Read only at
	// daemon startup, so setting it takes effect on the next daemon restart.
	Autostart json.RawMessage `json:"autostart,omitempty"`
	// KVM is nested virtualization: "yes" | "no" (default). "yes" exposes the
	// host CPU's VMX/SVM to the guest so it can run its own KVM guests; "no"
	// masks it in the guest's CPUID. Applies on /restart.
	KVM json.RawMessage `json:"kvm,omitempty"`
	// Allow is the egress allowlist that narrows Network: effective = profile
	// ∩ allow; empty = no narrowing. A comma-separated string or a list of
	// strings (see daemon/netallow for the v1 forms); "" / null / [] clear.
	// Invalid entries are refused with an error. Applies live (the gateway
	// filter is host-side).
	Allow json.RawMessage `json:"allow,omitempty"`
	// Image is a catalog name (koto image ls) or koto-default; "" clears to
	// koto-default. Raw registry refs are refused; the daemon pins the
	// name's digest at set time. Applies on /restart (see config_image.go).
	Image json.RawMessage `json:"image,omitempty"`
	// Mode is the per-SESSION permission mode (yolo | plan | confirm) for
	// Session. Host session registry only (session_modes.go), never
	// config.json; a posture key — the ctl plane refuses it.
	Mode json.RawMessage `json:"mode,omitempty"`
	// Mcp is NOT a settable key: MCP access is managed by the admin-only mcp
	// verb (mcp_admin.go). It is decoded only so config_set can refuse it as
	// posture and configCmd can refuse it on every path.
	Mcp     json.RawMessage `json:"mcp,omitempty"`
	Session string          `json:"session,omitempty"`
}

// ---- Response envelopes ---------------------------------------------------

// BaseResp is embedded in every typed response. Error is omitempty so
// successful responses serialize as `{"ok":true,...}` without a trailing
// `,"error":""`. Failures use it directly: `{"ok":false,"error":"..."}`.
type BaseResp struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// ErrResp is the canonical failure factory.
func ErrResp(msg string) BaseResp { return BaseResp{OK: false, Error: msg} }

type SpawnResp struct {
	BaseResp
	Port int `json:"port,omitempty"`
}

type ListResp struct {
	BaseResp
	Groups map[string]GroupInfo `json:"groups"`
}

type ConfigResp struct {
	BaseResp
	Config map[string]any `json:"config"`
}

// ResourcesResp is the ctl-plane view of the daemon's host-side resource
// accounting (see daemon/resources.go). Shape mirrors the gRPC ResourcesResp
// so the two planes stay legible together.
//
// Byte counts are raw so the agent can do its own arithmetic; the derived
// percentages are included because the useful judgements ("how full is this
// group", "how close is the host") are ratios, and making an agent recompute
// them from four fields every turn is a reliable way to get them wrong.
type ResourcesResp struct {
	BaseResp
	Groups []GroupResources `json:"groups"`
	Host   HostResources    `json:"host"`
}

type GroupResources struct {
	Group   string `json:"group"`
	Running bool   `json:"running,omitempty"`
	// AllocBytes is the workspace image's REAL host consumption; the images
	// are sparse, so this is far below DeclaredBytes.
	AllocBytes    int64 `json:"alloc_bytes"`
	DeclaredBytes int64 `json:"declared_bytes"`
	// AllocPct is AllocBytes as a percentage of DeclaredBytes — the group's
	// distance from its own ceiling.
	AllocPct float64 `json:"alloc_pct"`
	// GrowthBytesPerHour is measured over GrowthSpanSeconds of samples.
	// Allocation effectively never falls on its own (no discard in the
	// guest's virtio-blk), so a sustained positive rate is a countdown.
	GrowthBytesPerHour int64   `json:"growth_bytes_per_hour"`
	GrowthSpanSeconds  int64   `json:"growth_span_seconds"`
	RSSBytes           int64   `json:"rss_bytes,omitempty"`
	CPUPct             float64 `json:"cpu_pct,omitempty"`
	Vcpus              int32   `json:"vcpus,omitempty"`
	MemMiB             int32   `json:"mem_mib,omitempty"`
	// Guest-reported memory (guest /proc/meminfo, mirrored per sweep).
	// RSSBytes is a high-water mark of guest-touched pages — no balloon
	// device — so it reads ~100% of the preset on any VM that has done real
	// I/O; these are the truthful pressure figures. 0/absent = unknown.
	GuestDiskTotalBytes int64 `json:"guest_disk_total_bytes,omitempty"`
	GuestDiskAvailBytes int64 `json:"guest_disk_avail_bytes,omitempty"`
	GuestDiskUsedBytes  int64 `json:"guest_disk_used_bytes,omitempty"`
	// GuestDiskUsedPct is the guest filesystem's own fullness — the figure
	// that answers "is this group about to wedge". AllocPct answers a
	// different question (host cost against what was provisioned).
	GuestDiskUsedPct float64 `json:"guest_disk_used_pct,omitempty"`
	// GuestRoot* are the guest's / (the group's sys.img), where installed
	// packages go. Fullness is used/(used+avail), as for the disk.
	GuestRootTotalBytes int64   `json:"guest_root_total_bytes,omitempty"`
	GuestRootAvailBytes int64   `json:"guest_root_avail_bytes,omitempty"`
	GuestRootUsedBytes  int64   `json:"guest_root_used_bytes,omitempty"`
	GuestMemTotalBytes  int64   `json:"guest_mem_total_bytes,omitempty"`
	GuestMemAvailBytes  int64   `json:"guest_mem_avail_bytes,omitempty"`
	GuestMemUsedPct     float64 `json:"guest_mem_used_pct,omitempty"`
	// MemCommittedMiB is the VM's share of the fleet memory cap while it
	// runs (mem_mib + VMM margin — what admission charges); 0 when stopped.
	MemCommittedMiB int32 `json:"mem_committed_mib,omitempty"`
}

type HostResources struct {
	FSTotalBytes int64 `json:"fs_total_bytes"`
	FSFreeBytes  int64 `json:"fs_free_bytes"`
	// FSUsedPct is the host filesystem's fill level — the number that
	// actually predicts a fleet-wide outage, and the one a guest's own `df`
	// cannot see.
	FSUsedPct       float64 `json:"fs_used_pct"`
	AllocTotalBytes int64   `json:"alloc_total_bytes"`
	// ProvisionedBytes is the sum of every group's size preset. Exceeding
	// FSTotalBytes is normal (sparse overcommit by design).
	ProvisionedBytes int64 `json:"provisioned_bytes"`
	Groups           int32 `json:"groups"`
	RunningGroups    int32 `json:"running_groups"`
	// Fleet memory ceiling (MiB): the resolved cap (0 = unlimited), what the
	// running VMs are committed to under it, and the host's MemTotal.
	MemCapMiB       int32 `json:"mem_cap_mib,omitempty"`
	MemCommittedMiB int32 `json:"mem_committed_mib,omitempty"`
	MemHostTotalMiB int32 `json:"mem_host_total_mib,omitempty"`
}

// ---- schedules ------------------------------------------------------------

// ScheduleItem is the persisted shape of one cron-style schedule. Cron is
// kept as the raw 5-field expression (or alias like `@daily`); the parsed
// bitmask is rebuilt on daemon startup, not serialized. CreatedAt /
// LastFiredAt / NextDueAt are unix seconds (matches Event.Ts).
type ScheduleItem struct {
	ID          string  `json:"id"`
	Group       string  `json:"group"`
	Cron        string  `json:"cron"`
	Msg         string  `json:"msg"`
	Enabled     bool    `json:"enabled"`
	CreatedAt   float64 `json:"created_at"`
	LastFiredAt float64 `json:"last_fired_at,omitempty"`
	NextDueAt   float64 `json:"next_due_at,omitempty"`
}

type SchedAddReq struct {
	Group string `json:"group"`
	Cron  string `json:"cron"`
	Msg   string `json:"msg"`
}

type SchedAddResp struct {
	BaseResp
	Item ScheduleItem `json:"item"`
}

type SchedListReq struct {
	Group string `json:"group,omitempty"`
}

type SchedListResp struct {
	BaseResp
	Schedules []ScheduleItem `json:"schedules"`
}

type SchedIDReq struct {
	ID string `json:"id"`
}

type SchedToggleReq struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

// ---- goals ------------------------------------------------------------------

// GoalItem is the persisted shape of one goal (goals.json; see daemon/goals.go).
// At most one goal exists per group. Iteration counts execution iterations
// only — the plan turn and judge turns are not charged against
// MaxIterations. Timestamps are unix seconds (matches ScheduleItem).
type GoalItem struct {
	ID    string `json:"id"`
	Group string `json:"group"`
	// Name is the run's short human-readable handle AND its session name in
	// the group ("goal-<name>"), so it is what the tree row, /session, the
	// jump picker and the ctl plane all show. Slugged from Text when the
	// caller supplies none. Empty on records written before names existed —
	// those fall back to the ID (goals.go goalSessionSlug).
	Name     string `json:"name,omitempty"`
	Text     string `json:"text"`
	Criteria string `json:"criteria"`
	// Plan records whether the goal was set plan-first (one planning turn,
	// then awaiting_approval until a human approves).
	Plan bool `json:"plan"`
	// CreatedBy is the GROUP that set this goal, and it exists so the guest
	// ctl plane can tell a self-set goal from one main delegated to it (audit
	// M49). Empty means the operator set it over gRPC. Loop-internal: the
	// pb conversions don't carry it — it is an authorization fact, not
	// something a client renders.
	CreatedBy     string `json:"created_by,omitempty"`
	Status        string `json:"status"` // planning | awaiting_approval | running | paused | met | cancelled
	Iteration     int    `json:"iteration"`
	MaxIterations int    `json:"max_iterations"`
	// LastFeedback is the judge's per-criterion failure report from the most
	// recently rejected done-claim; embedded into later iteration prompts.
	LastFeedback string `json:"last_feedback,omitempty"`
	// PlanRejection is the operator's reason from the last GoalDecide deny
	// (daemon/inbox.go); the re-run plan turn quotes it. Cleared on approve.
	PlanRejection string `json:"plan_rejection,omitempty"`
	// LastHandoff is how the run's previous turn ENDED — the closing report
	// of the last plan/worker turn, captured from the session transcript by
	// the daemon and embedded into the next iteration's prompt, so every
	// context-fresh iteration picks up where the last one left off even when
	// the worker skipped its progress.md append. Loop-internal: persisted for
	// crash/pause resume, deliberately not surfaced over the pb conversions
	// (the transcript already shows it).
	LastHandoff string `json:"last_handoff,omitempty"`
	// Judged records that at least one judge turn has started. The TUI's
	// judge leaf is listed only from then on (goals.go goalLiveSessions) —
	// before the first review the session has no transcript to follow.
	Judged bool `json:"judged,omitempty"`
	// DoneNote is the worker's evidence summary from the accepted goal_done.
	DoneNote     string `json:"done_note,omitempty"`
	PausedReason string `json:"paused_reason,omitempty"` // cap | stalled | judge | operator | stopped
	// PausedFrom is the status the pause interrupted (running | planning) —
	// loop-internal like LastHandoff, not surfaced over pb. goalResume
	// restores it: a goal paused out of its PLAN phase must resume back into
	// planning (re-running the plan turn), because resuming to `running`
	// unconditionally would skip both the plan and the human approval gate.
	PausedFrom string `json:"paused_from,omitempty"`
	// OriginSession is the named chat session the goal was set from ("" =
	// the default session). Normalized at goal_set (goals.go
	// resolveGoalOrigin): reserved goal-* names and names that are not a
	// registered session of the group fold to "". The goal-finished /
	// terminated handoff turn is delivered there (default if it no longer
	// exists), and the TUI nests the goal's rows under it.
	OriginSession string `json:"origin_session,omitempty"`
	// Mode is the run's permission mode as set at goal_set: "yolo" or
	// "confirm" (goals.go goalSetWith; inherit-restrictive). The LIVE mode of
	// the work session is the host registry's (the operator may switch it);
	// goal_status reports that one.
	Mode string `json:"mode,omitempty"`
	// WaitingConfirm / Pending / PendingTool / PendingSince are computed at
	// read time (goal_status, GoalList), never persisted: the work session has
	// Pending tool approvals open, the oldest for PendingTool since
	// PendingSince (unix seconds). The run's turn budget is paused meanwhile.
	WaitingConfirm bool    `json:"waiting_confirm,omitempty"`
	Pending        int     `json:"pending,omitempty"`
	PendingTool    string  `json:"pending_tool,omitempty"`
	PendingSince   float64 `json:"pending_since,omitempty"`
	// WaitingDecision: the oldest pending item is a decision request (ctl
	// ask / AskUserQuestion) rather than a tool approval. Read-time too.
	WaitingDecision bool `json:"waiting_decision,omitempty"`
	// Steers counts the operator steers recorded for this goal (steer log).
	// Read-time (goalWithPending), from SteerLog.
	Steers int `json:"steers,omitempty"`
	// SteerLog is the HOST record of operator steering for this run: messages
	// given on its approvals, decision answers and /steer. Written by the
	// daemon only, from operator-authenticated paths (gRPC Approve), never from
	// the ctl plane or anything the guest wrote; goalWorkerMsg composes the
	// "OPERATOR STEER (authoritative)" block from it alone. The guest copy
	// (/workspace/goal/<name>/steer.md) is a mirror and is never read back.
	// Loop-internal: not on pb.
	SteerLog []GoalSteer `json:"steer_log,omitempty"`
	// Version of the goal spec (Text / Criteria / MaxIterations): 0 or 1 =
	// as set; +1 per operator amend (GoalAmend RPC, operator-only). AmendLog
	// records who changed which fields when, oldest first. Host-authoritative
	// like SteerLog: the guest's amend.md is a mirror, never read back.
	Version     int         `json:"version,omitempty"`
	AmendLog    []GoalAmend `json:"amend_log,omitempty"`
	CreatedAt   float64     `json:"created_at"`
	UpdatedAt   float64     `json:"updated_at,omitempty"`
	CompletedAt float64     `json:"completed_at,omitempty"`
}

type GoalSetReq struct {
	Group         string `json:"group"`
	Text          string `json:"text"`
	Criteria      string `json:"criteria"`
	MaxIterations int    `json:"max_iterations,omitempty"`
	// Plan is tri-state on the ctl plane (absent = default true), matching
	// the proto's optional bool.
	Plan *bool `json:"plan,omitempty"`
	// Name is the run's short handle; empty => slugged from Text.
	Name string `json:"name,omitempty"`
	// Session is the origin session (see GoalItem.OriginSession); optional.
	Session string `json:"session,omitempty"`
	// Mode is the run's permission mode: "" / "yolo" (default) or "confirm".
	// A goal set from a confirm/plan session is confirm regardless.
	Mode string `json:"mode,omitempty"`
}

// GoalGroupReq covers approve / pause / interrupt / resume / cancel. Name
// addresses one of the group's goals (run name or id); empty resolves to the
// sole candidate and errors when several goals are active (goals run
// concurrently, so guessing would steer the wrong run).
type GoalGroupReq struct {
	Group string `json:"group"`
	Name  string `json:"name,omitempty"`
}

type GoalListReq struct {
	Group string `json:"group,omitempty"`
}

type GoalResp struct {
	BaseResp
	Item GoalItem `json:"item"`
}

type GoalListResp struct {
	BaseResp
	Goals []GoalItem `json:"goals"`
}

// GoalAmend is one versioned edit of a goal's spec (GoalItem.AmendLog).
type GoalAmend struct {
	Version   int     `json:"version"`
	Ts        float64 `json:"ts"`
	Iteration int     `json:"iteration"`
	Who       string  `json:"who,omitempty"`
	// Fields changed: "text" / "criteria" / "max_iterations".
	Fields []string `json:"fields"`
	// Prev* hold the replaced values (for the record; never re-read).
	PrevText     string `json:"prev_text,omitempty"`
	PrevCriteria string `json:"prev_criteria,omitempty"`
	PrevMax      int    `json:"prev_max,omitempty"`
}

// GoalSteer is one entry of GoalItem.SteerLog.
type GoalSteer struct {
	Ts        float64 `json:"ts"`
	Iteration int     `json:"iteration"`
	// Source: "allow <tool>" | "deny <tool>" | "decision" | "steer".
	Source string `json:"source"`
	Who    string `json:"who,omitempty"`
	Text   string `json:"text"`
	// Origin: "" = the operator (every pre-existing record, and every
	// operator-authenticated path); "coordinator" = a ctl goal_steer from one
	// of the group's non-goal sessions, Who = "<group>/<session>". The prompt
	// renders the two in separate blocks with distinct labels (goal_steer.go).
	Origin string `json:"origin,omitempty"`
	// ID names a steer that was also offered to the running turn live
	// (goal_live.go); Live is set once the guest confirmed it wrote the
	// note into the worker's stdin (TurnFrame.note_delivered).
	ID   string `json:"id,omitempty"`
	Live bool   `json:"live,omitempty"`
}
