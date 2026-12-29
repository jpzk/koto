package main

// ctl.go — per-group control plane.
//
// Every group's workspace contains `.cs/ctl` (a FIFO) and `.cs/ctl.out`
// (a regular file). The daemon owns both. The sidecar writes one JSON
// command per line to ctl; the daemon executes it under a restricted
// verb set tagged with the source group's identity, and appends the
// response JSON line to ctl.out.
//
// Authorization is split on the owning group:
//
//   owner == "main"  → spawn / send / stop / list / resources + sched_*
//                      (cross-group)
//   owner != "main"  → sched_* only, self-target forced       (self-scheduling)
//
// Why restricted: a tier-3 sidecar gaining the full daemon socket would
// be a trust-tier escalation. The ctl plane exposes only the verbs the
// agent actually needs. For non-main, the "delayed self-send" capability
// is strictly weaker than the unrestricted `send` it already has to its
// own `.cs/in` FIFO.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// truncateRunes clips s to at most max bytes without splitting a rune.
func truncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// ctlJobField clamps a guest-authored job id or return code to the shape it
// actually has: bare alphanumerics plus the handful of separators cs-job and
// wait statuses use. Anything else becomes "?" rather than an error — a job
// result with an unreadable id is still worth delivering, and refusing it
// would let one malformed field lose the whole batch.
func ctlJobField(s string, max int) string {
	if s == "" || len(s) > max {
		return "?"
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return "?"
		}
	}
	return s
}

const (
	ctlMainGroup = "main"
	ctlMaxSpawn  = 100     // cap of total registered groups; rejects further spawns from ctl
	ctlMaxJobOut = 8 << 10 // job_done output tail kept per job (cs-job itself sends ~1500 B)

	// Byte caps for the `notify` verb's decoded fields. Truncated, not
	// rejected — a clipped notification beats an errored one.
	notifyTitleMax = 200
	notifyMsgMax   = 2000

	// notify rate limit: a per-group token bucket. Bursts up to
	// notifyRateBurst pass; sustained flow is one per notifyRateRefill.
	// Bounds banner spam and transcript growth from a looping (or
	// prompt-injected) agent — the operator-attention channel is worthless
	// if it can be made to blink forever.
	notifyRateBurst  = 5
	notifyRateRefill = 15 * time.Second
)

// notifyAllow implements the notify verb's per-group token bucket.
var (
	notifyRateMu sync.Mutex
	notifyRate   = map[string]*notifyBucket{}
)

// notifyRateForget drops g's notification bucket. Part of destroy's name-keyed
// teardown (audit 2026-09-11 L98) — see logAlertForgetGroup for why both maps
// need one.
func notifyRateForget(g string) {
	notifyRateMu.Lock()
	delete(notifyRate, g)
	notifyRateMu.Unlock()
}

type notifyBucket struct {
	tokens float64
	last   time.Time
}

// take is the token-bucket step shared by notifyAllow and logAlertAllow:
// refill by elapsed time up to burst, then spend one token if available.
// Caller holds the map's mutex.
func (b *notifyBucket) take(burst float64, refill time.Duration) bool {
	now := time.Now()
	b.tokens = min(burst, b.tokens+now.Sub(b.last).Seconds()/refill.Seconds())
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// ctlPollRate bounds how often ONE group may run a verb that does host
// filesystem work per call (audit 2026-09-11 L113). `tail` is the case: it is
// main-only and the group name is validated, but nothing limited how OFTEN it
// could be asked — and main is a guest running an agent on attacker-influenceable
// input. Each call stats and reads up to 256 KiB, parses it and builds a
// response, synchronously on the ctl goroutine. A poll loop is free CPU and IO
// on the host, and it also starves this group's own ctl plane.
//
// Two per second sustained with a burst of thirty: far above any sane polling
// interval for a log tail (main's prompt suggests one call per check), far
// below a loop.
const (
	ctlPollBurst  = 30
	ctlPollRefill = 500 * time.Millisecond
)

var (
	ctlPollMu   sync.Mutex
	ctlPollRate = map[string]*notifyBucket{}
)

func ctlPollAllow(g string) bool {
	ctlPollMu.Lock()
	defer ctlPollMu.Unlock()
	b := ctlPollRate[g]
	if b == nil {
		b = &notifyBucket{tokens: ctlPollBurst, last: time.Now()}
		ctlPollRate[g] = b
	}
	return b.take(ctlPollBurst, ctlPollRefill)
}

// ctlPollForget drops g's poll bucket — destroy's name-keyed teardown, same
// reasoning as notifyRateForget (audit 2026-09-11 L98).
func ctlPollForget(g string) {
	ctlPollMu.Lock()
	delete(ctlPollRate, g)
	ctlPollMu.Unlock()
}

func notifyAllow(g string) bool {
	notifyRateMu.Lock()
	defer notifyRateMu.Unlock()
	b := notifyRate[g]
	if b == nil {
		b = &notifyBucket{tokens: notifyRateBurst, last: time.Now()}
		notifyRate[g] = b
	}
	return b.take(notifyRateBurst, notifyRateRefill)
}

// ctlGroupRE is the allowlist for group names ctl callers can spawn or
// target. Starts with [a-z0-9], then up to 31
// of [a-z0-9_-]. This blocks path traversal (`../foo`), shell-special
// chars, slashes, and uppercase — all of which would either escape the
// groups/ directory under filepath.Join, produce malformed container
// names, or pollute groups.json with junk keys.
var ctlGroupRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// The ctl plane is served over vsock: the guest's .cs/ctl FIFO is forwarded to
// the daemon (fcCtlConn in fc.go), which calls ctlDispatch and writes the reply
// back on the same connection. There are no host-side ctl FIFOs.

// ctlTailResp is the `tail` verb's answer (named so ctlpb.go can map it).
type ctlTailResp struct {
	baseResp
	Text string `json:"text"`
}

// ctlBudgetResp is main's read-only budget view (budgetView).
type ctlBudgetResp struct {
	baseResp
	Budget map[string]any `json:"budget"`
}

// configPostureKey names the first posture key a ctl-plane config_set tries
// to set, or "" when the request touches only model/effort/provider.
func configPostureKey(req configReq) string {
	for _, k := range []struct {
		name string
		raw  json.RawMessage
	}{
		{"network", req.Network}, {"internet", req.Internet}, {"root", req.Root},
		{"ports", req.Ports}, {"size", req.Size}, {"autostart", req.Autostart},
		{"kvm", req.KVM}, {"allow", req.Allow}, {"mode", req.Mode},
		{"mcp", req.Mcp},
	} {
		if len(k.raw) > 0 {
			return k.name
		}
	}
	return ""
}

// ownsSched returns true iff a schedule with id exists AND belongs to
// owner. Used to gate del/toggle/run on the non-main ctl path. Returns
// true when id is missing so the underlying call's "no schedule with
// id" error bubbles back to the caller unchanged.
func ownsSched(owner, id string) bool {
	for _, s := range listSched("") {
		if s.ID == id {
			return s.Group == owner
		}
	}
	return true
}

// ctlDispatchInner is the restricted analogue of dispatch() for the ctl
// plane. The verb allowlist depends on `owner`: main gets the full
// orchestration set, non-main gets sched-only with self-target forced.
func ctlDispatchInner(owner string, line []byte) any {
	var env cmdEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return errResp("json: " + err.Error())
	}

	isMain := owner == ctlMainGroup

	switch env.Cmd {
	case "spawn":
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: spawn")
		}
		var req spawnReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if req.Group == ctlMainGroup {
			return errResp("ctl: cannot spawn 'main'")
		}
		if !ctlGroupRE.MatchString(req.Group) {
			return errResp("ctl: invalid group name (must match [a-z0-9][a-z0-9_-]{0,31})")
		}
		// Cap: count existing registered groups. Bounds container/port/disk
		// fork-bomb potential from a compromised main. New spawns past the
		// cap are rejected; re-spawning an existing (already-counted) group
		// is allowed because it doesn't grow the set.
		existing := readGroups()
		if _, already := existing[req.Group]; !already && len(existing) >= ctlMaxSpawn {
			return errResp(fmt.Sprintf("ctl: spawn cap reached (%d groups)", ctlMaxSpawn))
		}
		// Always main:false — the ctl plane cannot mint a second main
		// (see wire.SpawnReq: the key isn't even decoded).
		port, err := spawnEnsure(req.Group, false)
		if err != nil {
			return errResp(err.Error())
		}
		return spawnResp{BaseResp: baseResp{OK: true}, Port: port}

	case "send":
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: send")
		}
		var req sendReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if req.Group == ctlMainGroup {
			return errResp("ctl: cannot send to self")
		}
		if !groupNameRE.MatchString(req.Group) { // see goal_set: existing-group reference
			return errResp("ctl: invalid group name")
		}
		if err := ctlRequireRegistered(owner, req.Group); err != nil {
			return errResp(err.Error())
		}
		// Enqueue onto the target's send queue and ack immediately. The queue
		// worker runs the turn; the ctl connection handling the command never
		// blocks behind a peer's turn (up to turnWaitTimeout, 25m), so it stays
		// free to process every other ctl command and sends to other peers — no
		// cross-group head-of-line stall. Same-peer sends stay FIFO-ordered
		// (one worker per group). This matches the documented contract in
		// prompts/global.md ("Sends are async … returns immediately; the
		// response lands in the peer's log"). An overflow error (queue full)
		// is returned synchronously on ctl.out in submission order.
		sess, err := normalizeSession(req.Session)
		if err != nil {
			return errResp("ctl: " + err.Error())
		}
		if isReservedSession(sess) {
			return errResp("ctl: session " + sess + " is reserved for the goal loop")
		}
		// Main is an agent, not an operator: a confirm session's approvals
		// would have nobody answering them. Refused before anything queues
		// (and before a report window is armed).
		if err := checkUnattended(req.Group, sess, "ctl"); err != nil {
			return errResp("ctl: " + err.Error())
		}
		if req.Reply {
			// Solicited callback (report.go): tell the peer a reply is
			// expected and arm the target's one-shot report window, atomic
			// with the enqueue — a failed enqueue arms nothing and leaves any
			// earlier delegation's window intact. from_session says which of
			// main's conversations gets the report — advisory attribution
			// like job_done's session field, so malformed (or reserved: a
			// goal session must not receive injected turns) degrades to the
			// default session, never errors.
			from, ferr := normalizeSession(req.FromSession)
			if ferr != nil || isReservedSession(from) {
				from = ""
			}
			if err := armReportAndEnqueue(req.Group, sess, req.Msg+reportRequestNote, from); err != nil {
				return errResp(err.Error())
			}
		} else if _, err := enqueueSendFrom(req.Group, sess, req.Msg, owner, false); err != nil {
			return errResp(err.Error())
		}
		registerSession(req.Group, sess)
		return baseResp{OK: true}

	case "steer":
		// Interrupt-and-redirect one conversation (steer.go). ACL is the
		// interrupt/goal_interrupt rule: a non-main group steers only ITSELF
		// (any of its own sessions — the group field is overwritten, never
		// trusted); main may steer any registered group, itself included.
		// Unlike send there is no reply window: a steer redirects work that
		// is already delegated, it does not open a new delegation.
		//
		// Only the COORDINATOR steers (coord_steer.go): from_session — the
		// caller's own session — must not be a goal worker or judge. A goal
		// worker session as TARGET is goal_steer's job; a judge never.
		var req sendReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain || req.Group == "" {
			req.Group = owner
		}
		if !groupNameRE.MatchString(req.Group) {
			return errResp("ctl: invalid group name")
		}
		if req.Reply {
			return errResp("ctl: steer takes no reply window — use send with reply")
		}
		from, err := ctlSteerOrigin(owner, req.FromSession)
		if err != nil {
			return errResp("ctl: steer: " + err.Error())
		}
		if t, terr := normalizeSession(req.Session); terr == nil && isJudgeSession(t) {
			return errResp("ctl: steer: " + errSteerJudge.Error())
		}
		if err := ctlRequireRegistered(owner, req.Group); err != nil {
			return errResp(err.Error())
		}
		by := owner + "/" + sessionMarkerName(from)
		if req.Queued {
			// Promote a prompt already queued in the target session
			// (steer_queued.go): same ACL as above, msg = optional match.
			res, _, err := steerQueuedRequestBy(req.Group, req.Session, req.Msg, by, "")
			if err != nil {
				return errResp("ctl: " + err.Error())
			}
			return steerCtlResp{baseResp: baseResp{OK: true}, Interrupted: res.Interrupted}
		}
		res, err := steerRequestBy(req.Group, req.Session, req.Msg, by)
		if err != nil {
			return errResp("ctl: " + err.Error())
		}
		return steerCtlResp{baseResp: baseResp{OK: true}, Interrupted: res.Interrupted}

	case "goal_steer":
		// COORDINATOR steer of a goal (coord_steer.go, goal_steer.go): a
		// durable entry in the run's steering log, rendered into every later
		// iteration prompt under "COORDINATOR STEER (from <group>/<session>)"
		// — never the operator's label, never a change to criteria,
		// max_iterations, mode or the judge. A running work turn also gets
		// it live, same label (goal_live.go). Self-targeted for peers; main
		// may name a registered peer, as for steer. The operator's goal_steer
		// (gRPC GoalSteer, admin-only) is a different path and outranks it.
		var req struct {
			Group       string `json:"group"`
			Name        string `json:"name"`
			Text        string `json:"text"`
			FromSession string `json:"from_session"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain || req.Group == "" {
			req.Group = owner
		}
		if !groupNameRE.MatchString(req.Group) {
			return errResp("ctl: invalid group name")
		}
		from, err := ctlSteerOrigin(owner, req.FromSession)
		if err != nil {
			return errResp("ctl: goal_steer: " + err.Error())
		}
		if len(req.Text) > goalSteerTextMax {
			return errResp(fmt.Sprintf("ctl: goal_steer: text is %d bytes; the limit is %d", len(req.Text), goalSteerTextMax))
		}
		if err := ctlRequireRegistered(owner, req.Group); err != nil {
			return errResp(err.Error())
		}
		who := owner + "/" + sessionMarkerName(from)
		it, err := goalSteerCoordinator(req.Group, req.Name, req.Text, who)
		if err != nil {
			return errResp("ctl: goal_steer: " + err.Error())
		}
		return goalResp{BaseResp: baseResp{OK: true}, Item: it}

	case "compact":
		// Every group may compact ITSELF (self-targeting, like sched_*);
		// main may also name a peer. compact.go.
		return ctlCompact(owner, line)

	case "stop":
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: stop")
		}
		var req groupReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if req.Group == ctlMainGroup {
			return errResp("ctl: cannot stop 'main'")
		}
		if !groupNameRE.MatchString(req.Group) { // see goal_set: existing-group reference
			return errResp("ctl: invalid group name")
		}
		stopGroup(req.Group)
		return baseResp{OK: true}

	case "list":
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: list")
		}
		return listResp{BaseResp: baseResp{OK: true}, Groups: listGroups()}

	case "resources":
		// Main-only, like list: it is a cross-group read (every peer's disk,
		// memory and CPU), so a non-main group asking would be exactly the
		// peer-visibility leak this plane exists to prevent.
		//
		// READ-ONLY and host-derived. It grants no new authority: main can
		// already stop/spawn/config_set its peers, so the only thing added is
		// the ability to notice WHEN it should. Everything comes from the
		// daemon's cached host-side samples, so this cannot touch a guest,
		// boot a VM, or block on a wedged one.
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: resources")
		}
		return resourcesCtlResp()

	// budget: a READ-ONLY view for main (windows, spend, caps, prices — no
	// credential, no group data). Changing caps or prices is the operator's
	// alone (admin-only gRPC verb, `koto budget`): caps bound what agents
	// spend, so an agent that could lift them would void the bound — the same
	// reasoning that keeps posture keys out of config_set. Peers get nothing.
	case "budget":
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: budget")
		}
		var req struct {
			Op string `json:"op"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if req.Op != "" && req.Op != "show" {
			return errResp("ctl: budget changes are operator-only — ask the operator (koto budget set|unset|price)")
		}
		return ctlBudgetResp{baseResp{OK: true}, budgetView(false)}

	// config_set replaces main's podman-era file-mount powers (rw /peers)
	// under the firecracker runtime, where the only channel is this ctl
	// plane. Main-only; same authority it already had via mounts, now
	// mediated + validated by the daemon.
	case "config_set":
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: config_set")
		}
		var req configReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if req.Group == "" {
			req.Group = owner
		}
		if !groupNameRE.MatchString(req.Group) { // see goal_set: existing-group reference
			return errResp("ctl: invalid group name")
		}
		// POSTURE keys are the operator's, never an agent's (audit H1). The
		// trust model's central promise — network=none by default, the proxy
		// the only egress — was voidable by the tier-3 principal it exists to
		// contain: main could write network=full into its own config and the
		// proxy honoured it on the next request, or into a peer's and reboot
		// it with a NIC. Root, published ports, VM size, autostart and kvm are the
		// same class. What remains is what main legitimately tunes on a peer:
		// model, effort, provider.
		if k := configPostureKey(req); k != "" {
			return errResp("ctl: " + k + " is an operator-only setting — ask the operator (TUI /config, or koto ctl config)")
		}
		return configCmd(req)

	case "tail":
		// Peer-log observability: the podman-era pattern was
		// `tail -F /peers/<g>/.cs/log`; microVM main has no /peers, so it
		// polls this instead (one-shot, bounded — the ctl plane is a
		// line-oriented request/response channel, not a stream).
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: tail")
		}
		if !ctlPollAllow(owner) {
			return errResp("ctl: tail is being polled too fast — slow down (this is rate limited per group)")
		}
		var req struct {
			Group string `json:"group"`
			N     int    `json:"n"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !groupNameRE.MatchString(req.Group) { // see goal_set: existing-group reference
			return errResp("ctl: invalid group name")
		}
		if req.N <= 0 {
			req.N = 50
		}
		if req.N > 200 {
			req.N = 200
		}
		b, err := readTail(filepath.Join(vol(req.Group), ".cs", "log"), 256*1024)
		if err != nil {
			return errResp("ctl: " + err.Error())
		}
		return ctlTailResp{baseResp{OK: true}, ctlTailFence(req.Group, string(b), req.N)}

	case "job_done":
		// Self-targeted (like sched_*): any group may signal completion of its
		// OWN background job. The payload carries the result (rc + a base64 tail
		// of output) because under firecracker the daemon can't read the job dir
		// — it lives inside the guest's workspace.img. recordJobDone buffers it
		// and (re)arms a debounce so a burst of fan-out completions coalesces
		// into one self-send.
		var req struct {
			ID      string `json:"id"`
			RC      string `json:"rc"`
			Out     string `json:"out"` // base64 of the output tail
			Total   int64  `json:"total"`
			Session string `json:"session"` // chat session that launched the job
		}
		_ = json.Unmarshal(line, &req)
		out, _ := base64.StdEncoding.DecodeString(req.Out)
		// cs-job sends the last ~1500 bytes; anything past a few KB is a
		// guest trying to park memory in the daemon (audit M4). Truncate,
		// keeping the tail — the end of a job's output is the informative part.
		if len(out) > ctlMaxJobOut {
			out = out[len(out)-ctlMaxJobOut:]
		}
		sess, serr := normalizeSession(req.Session)
		if serr != nil {
			sess = "" // malformed attribution → default session, never an error
		}
		// The id and rc are guest-authored too, and unlike the output body
		// they were neither sanitized nor fenced: flushNotify formats them as
		// "[job %s rc=%s]" into text the MODEL reads, and notifyDeliver mirrors
		// the same string into the host log. A newline in either forges further
		// lines there — daemon-looking context in the model's turn, or forged
		// records for anything reading the log (audit M56). Both have narrow
		// real shapes: cs-job mints ids from mktemp, and an rc is a wait status.
		req.ID = ctlJobField(req.ID, 64)
		req.RC = ctlJobField(req.RC, 8)
		emitLogfG("ctl", owner, "info", "[%s] job_done %s rc=%s session=%s", owner, req.ID, req.RC, sessionMarkerName(sess))
		recordJobDone(owner, jobResult{ID: req.ID, RC: req.RC, Out: string(out), Total: req.Total, Session: sess})
		// Completion is the moment the tree wants fresh state — don't wait
		// out the watch loop's TTL.
		kickJobsRefresh(owner, true)
		return baseResp{OK: true}

	case "notify":
		// Self-targeted, open to ALL groups (like job_done): any agent may
		// raise an operator notification AS ITSELF — the originating group is
		// the socket-derived owner, never the payload. The verb renders a
		// [[notify]] marker for the group's host-side log; the shared log
		// parser turns it into the `notification` event for both the live
		// stream and History replay (single path, no direct emit). The
		// marker is NOT appended here — the guest's log stream writes the
		// same file, so it is queued for the tailer to deliver at a safe
		// point (line boundary, outside blocks; see tryFlushNotify).
		var req struct {
			Severity string `json:"severity"`
			Title    string `json:"title"`   // base64 (arbitrary bytes)
			Msg      string `json:"msg"`     // base64
			Session  string `json:"session"` // chat session raising it
		}
		_ = json.Unmarshal(line, &req)
		title, _ := base64.StdEncoding.DecodeString(req.Title)
		msg, _ := base64.StdEncoding.DecodeString(req.Msg)
		sev := req.Severity
		if sev != "high" {
			sev = "normal" // clamp, never error
		}
		sess, serr := normalizeSession(req.Session)
		if serr != nil {
			sess = "" // malformed attribution → default session, never an error
		}
		// ...and the reserved namespace is not the guest's to name (audit
		// M149). normalizeSession validates the CHARSET, and "goal-anything"
		// passes it — so a group could attribute a notification to a live
		// goal's worker or judge conversation, the two the design calls
		// follow-only. The ordinary send path refuses those names and
		// job_done folds them to the default (M42); notify had neither check.
		// Which also made it a way to HIDE a notification rather than only to
		// misattribute one: a goal session's leaf exists only while the run
		// does, and the operator cannot open it afterwards. Fold rather than
		// drop — the notification is still theirs to see.
		if isReservedSession(sess) {
			emitLogfG("ctl", owner, "warn",
				"[%s] notify named the reserved session %q — raising it on the default session instead", owner, sess)
			sess = ""
		}
		// Flatten + truncate before encoding so the on-disk marker line
		// stays bounded; the parser re-applies the same clamps on the way
		// out (its copy also covers forged markers).
		t := truncateRunes(flattenInline(string(title)), notifyTitleMax)
		b := truncateRunes(flattenInline(string(msg)), notifyMsgMax)
		if t == "" && b == "" {
			return errResp("ctl: notify: empty title and message")
		}
		if !notifyAllow(owner) {
			return errResp("ctl: notify: rate limited")
		}
		// notifyDeliver queues the marker, arms the tailer, and mirrors the
		// notification (content, not just sizes) into the daemon log so the
		// operator can check a missed banner afterwards.
		if !notifyDeliverAbout(owner, "", inboxSourceGuest, sev, sess, t, b) {
			return errResp("ctl: notify: backlog full")
		}
		return baseResp{OK: true}

	case "report":
		// Self-attributed like notify/job_done: the group answers a
		// delegation main sent with reply:true. SOLICITED-ONLY — without an
		// armed window the report is refused (deliverReport), preserving the
		// deliberate invariant that non-main groups cannot push turns into
		// main: reply:true is main opting in to exactly one callback for
		// exactly this delegation. No extra rate limit needed — the window
		// consumption IS the bound (one main turn per main-initiated ask).
		if owner == ctlMainGroup {
			return errResp("ctl: main has no delegator to report to")
		}
		// The window check comes BEFORE the decode, sanitize and truncate
		// (audit M115). Those are the expensive part — up to a 1 MiB frame
		// base64-decoded, scrubbed rune by rune and trimmed — and an
		// UNSOLICITED report was doing all of it and then being refused, so a
		// guest could spend the daemon's CPU in a loop on a verb it is not
		// authorized to use at all. reportArmed is a map lookup.
		if !reportArmed(owner) {
			return errResp("no reply pending: main must delegate with reply:true first (one report per delegation)")
		}
		var req struct {
			Msg string `json:"msg"` // base64 (arbitrary bytes)
		}
		_ = json.Unmarshal(line, &req)
		msg, _ := base64.StdEncoding.DecodeString(req.Msg)
		// sanitize() HERE, not only at the client-facing event boundary: the
		// body also travels raw into main's log file and main's guest turn.
		// Bare \r could visually overwrite the "> " quote fence wherever the
		// bytes bypass the event sanitizer, a NUL can truncate strings in the
		// guest-side delivery pipeline (clipping the framing trailer off the
		// turn), and bidi overrides can reorder what main's operator reads.
		// Same tier-3→tier-2 scrub every other sidecar byte gets.
		full := strings.TrimSpace(sanitize(string(msg)))
		if full == "" {
			return errResp("ctl: report: empty message")
		}
		m := truncateRunes(full, reportMsgMax)
		truncated := 0
		if len(m) < len(full) {
			truncated = len(full)
		}
		if err := deliverReport(owner, m, truncated); err != nil {
			return errResp("ctl: report: " + err.Error())
		}
		return baseResp{OK: true}

	case "goal_done":
		// Self-targeted, open to ALL groups (like job_done): the goal WORKER
		// reports its own completion claim. Accepted only while that goal's
		// work turn is in flight (window-gated in goals.go), so a claim
		// forged from an ordinary chat turn is refused. `id` names the goal
		// (the prompt template embeds it); an id-less claim resolves only
		// while exactly one goal turn is open in the group — with concurrent
		// goals an ambiguous claim is refused rather than guessed.
		var req struct {
			ID   string `json:"id"`   // goal id, from the prompt template
			Note string `json:"note"` // base64 evidence summary
		}
		_ = json.Unmarshal(line, &req)
		note, _ := base64.StdEncoding.DecodeString(req.Note)
		n := truncateRunes(string(note), goalNoteMax)
		if err := recordGoalDone(owner, req.ID, n); err != nil {
			return errResp("ctl: goal_done: " + err.Error())
		}
		emitLogfG("goal", owner, "info", "[%s] goal_done claim (%d-byte note)", owner, len(n))
		return baseResp{OK: true}

	case "ask":
		// Self-targeted, open to ALL groups and ALL sessions: an agent asks
		// the operator a decision question (goal_ask.go). A goal ask (id, or
		// a goal work session) is window-gated like goal_done. It BLOCKS
		// until the operator answers or the asking turn ends (pending; the
		// item stays in the inbox); the guest sends it on its own connection.
		var req struct {
			ID       string   `json:"id"`
			Question string   `json:"question"`
			Options  []string `json:"options"`
			Session  string   `json:"session"` // asking chat session ($KOTO_SESSION)
			Nonce    string   `json:"nonce"`   // client token echoed in the answer
		}
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp("ctl: ask: " + err.Error())
		}
		return goalAsk(owner, req.ID, req.Question, req.Options, req.Session, req.Nonce)

	case "goal_verdict":
		// Self-targeted, open to ALL groups: the acceptance JUDGE reports its
		// verdict. Window-gated to the goal-judge turn, same as goal_done
		// (including the id routing).
		var req struct {
			ID      string `json:"id"`
			Met     bool   `json:"met"`
			Reasons string `json:"reasons"` // base64 per-criterion failures
		}
		_ = json.Unmarshal(line, &req)
		reasons, _ := base64.StdEncoding.DecodeString(req.Reasons)
		r := truncateRunes(string(reasons), goalNoteMax)
		if err := recordGoalVerdict(owner, req.ID, req.Met, r); err != nil {
			return errResp("ctl: goal_verdict: " + err.Error())
		}
		emitLogfG("goal", owner, "info", "[%s] goal_verdict met=%t (%d-byte reasons)", owner, req.Met, len(r))
		return baseResp{OK: true}

	// Goal orchestration comes in two flavors, and the split is the whole
	// authorization story:
	//
	//   SELF-targeted (any group, target forced to the caller): a group puts
	//   ITSELF on autopilot. This escalates nothing — the group already runs
	//   arbitrary code in its own VM, and a self-set goal is just a loop over
	//   its own turns inside its own blast radius. It runs without a human,
	//   which is the point: the coordinator session is meant to start work
	//   autonomously.
	//
	//   PEER-targeted (main only): main sets a goal on another group. That is
	//   one agent directing another, so the plan-first human gate stays —
	//   there is deliberately no way for main to approve a plan it set on a
	//   peer (goal_approve below refuses anything but self).
	//
	// Which SESSION inside the group called this is self-declared and
	// therefore advisory (see the goals.go header): sessions share a uid, a
	// workspace and this FIFO. "The coordinator starts goals" is a convention;
	// the microVM is the boundary. The recursion brake is structural instead —
	// one non-terminal goal per group, enforced in goalSet — so a goal's own
	// worker cannot start another goal while it runs.
	case "goal_set":
		var req goalSetReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain {
			req.Group = owner // self-targeted; peers are main's business
		}
		if req.Group == "" {
			req.Group = owner
		}
		if req.Group == ctlMainGroup {
			return errResp("ctl: cannot set a goal on main")
		}
		// groupNameRE, not ctlGroupRE: the lowercase-only regex is the shape
		// rule for NEW peer names at spawn; this is a reference to an
		// EXISTING group, which may be uppercase (ALPHA, BRAVO — pre-dating
		// ctl validation). It bit hardest after goal_set opened to every
		// group: the target is the caller's own socket-derived name, and an
		// uppercase group's coordinator was told its own name was invalid
		// (observed 2026-08-14, ALPHA).
		if !groupNameRE.MatchString(req.Group) {
			return errResp("ctl: invalid group name")
		}
		if err := ctlRequireRegistered(owner, req.Group); err != nil {
			return errResp(err.Error())
		}
		plan := req.Plan == nil || *req.Plan
		// A main caller always targets a PEER here (its own group is refused
		// above), and the whole point of plan-first on that path is the human
		// gate: goal_approve is self-only, so main cannot approve a plan it
		// set on a peer — a HUMAN must. An explicit "plan": false skipped
		// straight to goalStatusRunning and started an autonomous,
		// self-judged, multi-iteration loop on another group with nobody in
		// the loop, which is the one thing the design refuses. Ignore it.
		// A non-main caller is setting a goal on itself, where approving its
		// own plan is allowed, so plan=false there is the same authority by a
		// shorter route and stays honoured.
		if isMain && !plan {
			plan = true
			emitLogfG("goal", req.Group, "info", "[%s] main set a peer goal with plan=false; forcing plan-first (approval is a human's)", req.Group)
		}
		// The origin session is the caller's OWN session ($KOTO_SESSION), so it
		// only means something when the goal is set on the caller's own group:
		// main naming one of ITS sessions on a peer goal would point the
		// handoff at an unrelated (or same-named) session of the peer. Peer
		// goals therefore hand off to the peer's default session, as before.
		// An omitted "session" (raw JSON from an older prompt) is inferred
		// from the turn that is writing it: when exactly one session of the
		// group has a turn in flight and it is a named chat session, that is
		// the writer. Anything else (no turn, several, the default or a goal
		// session) keeps the default origin. Routing only: the mode check
		// below already counts every busy session.
		origin := req.Session
		if origin == "" && req.Group == owner {
			origin = soleBusyChatSession(owner)
		}
		if req.Group != owner {
			origin = ""
		}
		// Mode: the caller may ask for confirm; it can never get yolo while
		// it is itself confirm/plan (callerSessionModes, inherit-restrictive).
		it, err := goalSetWith(goalSetOpts{creator: owner, group: req.Group, origin: origin,
			text: req.Text, criteria: req.Criteria, name: req.Name, maxIter: req.MaxIterations, plan: plan,
			mode: req.Mode, callerModes: callerSessionModes(owner, req.Session)})
		if err != nil {
			return errResp(err.Error())
		}
		return goalResp{BaseResp: baseResp{OK: true}, Item: it}

	// goal_approve is SELF-ONLY, for both roles: a group may approve the plan
	// of the goal it set on itself (that is how a coordinator starts
	// plan-first work autonomously), and main may not approve a plan it set on
	// a peer — the rule the original design was built around.
	case "goal_approve":
		var req goalGroupReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if req.Group != "" && req.Group != owner {
			return errResp("ctl: goal_approve is self-only (a plan set on a peer needs a human)")
		}
		// Self-TARGETED was never the question. A goal main delegated to this
		// group is self-targeted from here, so the check above let the
		// delegate approve its own delegated plan — closing the human gate
		// that plan-first exists to open, and making the forced plan-first on
		// main→peer goals (M20) decorative (audit M49). Approve only what this
		// group SET. An operator-set goal ("" creator) and a main-delegated one
		// both need a human, who has GoalApprove over gRPC.
		//
		// A record written before CreatedBy existed has no creator, so it
		// needs the operator too: the safe reading of "unknown provenance",
		// and self-limiting, since goals turn over.
		if err := ctlGoalSelfSet(owner, req.Name); err != nil {
			return errResp(err.Error())
		}
		it, err := goalApprove(owner, req.Name)
		if err != nil {
			return errResp(err.Error())
		}
		return goalResp{BaseResp: baseResp{OK: true}, Item: it}

	case "goal_status":
		var req goalListReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain {
			req.Group = owner // a peer sees its own goal, not the fleet's
		}
		return goalListResp{BaseResp: baseResp{OK: true}, Goals: goalList(req.Group)}

	case "goal_pause", "goal_interrupt", "goal_resume", "goal_cancel":
		var req goalGroupReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain {
			req.Group = owner // steer your own goal; main steers anyone's
		}
		if req.Group == "" {
			req.Group = owner
		}
		if !groupNameRE.MatchString(req.Group) { // see goal_set: existing-group reference
			return errResp("ctl: invalid group name")
		}
		var it goalItem
		var err error
		switch env.Cmd {
		case "goal_pause":
			it, err = goalPause(req.Group, req.Name)
		case "goal_interrupt":
			it, err = goalInterrupt(req.Group, req.Name)
		case "goal_resume":
			it, err = goalResume(req.Group, req.Name)
		case "goal_cancel":
			it, err = goalCancel(req.Group, req.Name)
		}
		if err != nil {
			return errResp(err.Error())
		}
		return goalResp{BaseResp: baseResp{OK: true}, Item: it}

	case "sched_add":
		var req schedAddReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain {
			// Force self-target. Same shape as the "force main:false"
			// overwrite on spawn — never trust the field from a non-main
			// sidecar.
			req.Group = owner
		} else if req.Group == "" {
			req.Group = ctlMainGroup
		}
		// groupNameRE, not ctlGroupRE: same existing-group rule as goal_set.
		// For a non-main caller the target is its OWN socket-derived name,
		// which may be uppercase (ALPHA) — the 4a9804c fix covered the goal
		// verbs and missed this one; ALPHA's agent reported sched_add
		// bouncing with "invalid group name" on 2026-08-14 and fell back to
		// a polling job for its wake-ups.
		if !groupNameRE.MatchString(req.Group) {
			return errResp("ctl: invalid group name")
		}
		if err := ctlRequireRegistered(owner, req.Group); err != nil {
			return errResp(err.Error())
		}
		it, err := addSched(req.Group, req.Cron, req.Msg)
		if err != nil {
			return errResp(err.Error())
		}
		return schedAddResp{BaseResp: baseResp{OK: true}, Item: it}

	case "sched_list":
		var req schedListReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		filter := req.Group
		if !isMain {
			// Non-main can only see its own schedules.
			filter = owner
		}
		return schedListResp{BaseResp: baseResp{OK: true}, Schedules: listSched(filter)}

	case "sched_del":
		var req schedIDReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain && !ownsSched(owner, req.ID) {
			return errResp("ctl: not your schedule")
		}
		if err := delSched(req.ID); err != nil {
			return errResp(err.Error())
		}
		return baseResp{OK: true}

	case "sched_toggle":
		var req schedToggleReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain && !ownsSched(owner, req.ID) {
			return errResp("ctl: not your schedule")
		}
		if _, err := toggleSched(req.ID, req.Enabled); err != nil {
			return errResp(err.Error())
		}
		return baseResp{OK: true}

	case "sched_run":
		var req schedIDReq
		if err := json.Unmarshal(line, &req); err != nil {
			return errResp(err.Error())
		}
		if !isMain && !ownsSched(owner, req.ID) {
			return errResp("ctl: not your schedule")
		}
		if err := runSchedNow(req.ID); err != nil {
			return errResp(err.Error())
		}
		return baseResp{OK: true}

	case "mcp_view":
		// Read-only registry projection for the coordinator (mcp_view.go).
		if !isMain {
			return errResp("ctl: verb not allowed for non-main groups: mcp_view")
		}
		return ctlMcpView(line)

	case "mcp":
		// The MCP registry is operator-only (acl.go adminOnlyVerbs): no group,
		// main included, may whitelist itself or a peer or grant tools.
		return errResp("ctl: mcp is an operator-only setting — ask the operator (koto ctl mcp)")

	default:
		return errResp("ctl: verb not allowed: " + env.Cmd)
	}
}

// ctlRequireRegistered refuses a ctl verb that targets a group which does not
// exist (sec-172). send, sched_add and goal_set used to accept any name that
// matched groupNameRE, so main could make the daemon create host-side
// directories, queues, schedules and goal records for invented groups — the
// gRPC verbs already refuse that (registeredGroup, audit M29); the ctl plane
// now does too. The caller's own group is socket-derived and always real, and
// main is not a peer entry, so both pass.
func ctlRequireRegistered(owner, g string) error {
	if g == owner || g == ctlMainGroup || registeredGroup(g) {
		return nil
	}
	return fmt.Errorf("ctl: no such group %s — spawn it first", g)
}
