package main

// Create and delete one named session of a group: "session_create" and
// "session_delete", answered with one "session_ack" each. "session_clear" is
// in sessclear.go. The daemon's verbs are SessionCreate and Clear.
//
// DANGER: Clear with an empty session wipes the WHOLE group, every
// conversation and the full transcript. callClear is the only caller of Clear
// in the bridge and refuses an empty name; its callers never pass one that
// checkIdle did not find in the group's own list. There is no message for a
// group-wide clear or destroy.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"koto-protocol/pb"
)

// sessionAPI is what the two verbs need beyond daemonAPI.
type sessionAPI interface {
	SessionCreate(ctx context.Context, in *pb.GroupReq, opts ...grpc.CallOption) (*pb.BaseResp, error)
	Clear(ctx context.Context, in *pb.GroupReq, opts ...grpc.CallOption) (*pb.BaseResp, error)
}

// clearTimeout bounds a delete or a clear: the daemon may boot the VM first and waits
// up to 10 s for a turn to end (daemon clearFence).
const clearTimeout = 3 * time.Minute

// sessionAck answers a session_create, session_delete, session_clear or
// session_mode. Session is the
// name as asked for. Notice is a remark on a success.
type sessionAck struct {
	T       string `json:"t"`  // "session_ack"
	Op      string `json:"op"` // "create", "delete", "clear" or "mode"
	Group   string `json:"group"`
	Session string `json:"session"`
	OK      bool   `json:"ok"`
	Mode    string `json:"mode,omitempty"` // create: the mode it starts in, "" = yolo; mode: the one it has now
	Notice  string `json:"notice,omitempty"`
	Error   string `json:"error,omitempty"`
	// Cleared with an error: the conversation is gone, and so is the session
	// from the daemon's list.
	Cleared bool `json:"cleared,omitempty"`
	// Busy, with an error: only live work is in the way, and "force" deletes
	// the session all the same.
	Busy bool `json:"busy,omitempty"`
}

// nameRE is the daemon's shape of group and session names.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

const goalPrefix = "goal-" // reserved for the goal loop (daemon/sessions.go)

// checkSessionName refuses the names no verb here may carry: the default
// session under any of its names, the goal loop's, and malformed ones.
func checkSessionName(group, session string) error {
	switch {
	case !nameRE.MatchString(group):
		return errors.New("invalid group name")
	case session == "" || session == "-" || session == "default":
		return errors.New("the default session is part of the group")
	case strings.HasPrefix(session, goalPrefix):
		return errors.New("goal-* sessions belong to the goal loop")
	case !nameRE.MatchString(session):
		return errors.New("a session name is 1 to 32 of A-Z a-z 0-9 _ -, and starts with a letter or digit")
	}
	return nil
}

// newSessionMode is the mode a session created here starts in, the TUI's
// rule (tui/session_create.go): plan where the harness has it, else yolo.
func newSessionMode(provider string) string {
	switch provider {
	case "openai", "minimax", "venice":
		return ""
	}
	return "plan"
}

const planNotice = "plan mode is not supported here yet, the session runs tools unasked (yolo)"

// groupInfo asks the daemon for one group, never a cached copy.
func (c *conn) groupInfo(ctx context.Context, group string) (*pb.GroupInfo, error) {
	r, err := c.h.api.List(ctx, &pb.ListReq{})
	if err = callErr("list", r, err); err != nil {
		return nil, err
	}
	gi := r.GetGroups()[group]
	if gi == nil {
		return nil, fmt.Errorf("no group %s", group)
	}
	return gi, nil
}

// callErr is a daemon call's failure in the operator's words: a missing
// grant names the verb, an answer that is not ok carries its reason.
func callErr(verb string, r interface {
	GetOk() bool
	GetError() string
}, err error) error {
	switch {
	case status.Code(err) == codes.PermissionDenied:
		return fmt.Errorf("the web client's credential may not call %s: %s", verb, status.Convert(err).Message())
	case status.Code(err) == codes.DeadlineExceeded:
		return errors.New("the daemon did not answer in time; it may still finish")
	case err != nil:
		return errors.New(status.Convert(err).Message())
	case !r.GetOk():
		if r.GetError() == "" {
			return fmt.Errorf("%s failed", verb)
		}
		return errors.New(r.GetError())
	}
	return nil
}

// sessionCreate registers a new session. It runs on the socket's reader, so
// a send that follows it on the same socket cannot reach the daemon first.
func (c *conn) sessionCreate(group, session string) {
	mode, notice, err := c.createSession(group, session)
	ack := sessionAck{T: "session_ack", Op: "create", Group: group, Session: session, OK: err == nil, Mode: mode, Notice: notice}
	if err != nil {
		ack.Error = err.Error()
	}
	_ = c.send(ack)
	if err == nil {
		c.list()
	}
}

func (c *conn) createSession(group, session string) (mode, notice string, err error) {
	if err := checkSessionName(group, session); err != nil {
		return "", "", err
	}
	sa, ok := c.h.api.(sessionAPI)
	if !ok {
		return "", "", errors.New("not supported by this daemon")
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	gi, err := c.groupInfo(ctx, group)
	if err != nil {
		return "", "", err
	}
	// The daemon's create is idempotent: without this an existing session
	// would look like a new one.
	if slices.Contains(gi.GetSessions(), session) {
		return "", "", fmt.Errorf("%s already has a session %s", group, session)
	}
	mode = newSessionMode(gi.GetProvider())
	r, err := sa.SessionCreate(ctx, &pb.GroupReq{Group: group, Session: session, Mode: mode})
	if err == nil && !r.GetOk() && mode != "" && strings.Contains(r.GetError(), "not supported for this harness") {
		// The provider changed under us, as in the TUI: create it unmoded.
		mode = ""
		r, err = sa.SessionCreate(ctx, &pb.GroupReq{Group: group, Session: session})
	}
	if err := callErr("session_create", r, err); err != nil {
		return "", "", err
	}
	if mode == "" {
		notice = planNotice
	}
	return mode, notice, nil
}

// sessionDelete forgets one session for good. The daemon may boot the VM
// for it, so it runs beside the socket's reader.
func (c *conn) sessionDelete(group, session string, force bool) {
	err := c.clearSessionOf(group, session, force)
	ack := sessionAck{T: "session_ack", Op: "delete", Group: group, Session: session, OK: err == nil}
	if err != nil {
		ack.Error = err.Error()
		ack.Busy = errors.As(err, new(errInUse))
	} else {
		c.h.recent.forget(group, session)
	}
	_ = c.send(ack)
	if err == nil {
		c.list()
	}
}

// clearSessionOf deletes a session. With live work it needs force: the daemon
// then ends the session's turn and drops its queue first (clearFence), and its
// jobs and goals go on without it, as after the TUI's ctrl+x.
func (c *conn) clearSessionOf(group, session string, force bool) error {
	if err := checkSessionName(group, session); err != nil {
		return err
	}
	if group == "main" { // the TUI's rule (tui/destroy_confirm.go)
		return errors.New("sessions of main cannot be deleted")
	}
	sa, ok := c.h.api.(sessionAPI)
	if !ok {
		return errors.New("not supported by this daemon")
	}
	ctx, cancel := context.WithTimeout(c.ctx, clearTimeout)
	defer cancel()
	if _, busy := c.h.deleting.LoadOrStore(group, true); busy {
		return errors.New("another session of " + group + " is being deleted or cleared")
	}
	defer c.h.deleting.Delete(group)
	if _, err := c.checkIdle(ctx, group, session, false); err != nil && !(force && errors.As(err, new(errInUse))) {
		return err
	}
	return callClear(ctx, sa, group, session, false)
}

// callClear asks the daemon to clear one session, the default one by the name
// "default". keep asks it to leave the session on the group's list.
func callClear(ctx context.Context, sa sessionAPI, group, session string, keep bool) error {
	if session == "" {
		return errors.New("no session named; nothing was cleared")
	}
	r, err := sa.Clear(ctx, &pb.GroupReq{Group: group, Session: session, KeepListed: keep})
	return callErr("clear", r, err)
}

// checkIdle refuses a session the group does not list and one with live work,
// naming it. The daemon would cancel the turn, drop the queue and leave jobs
// and goals without their session, so none may be left. A session that stays
// keeps its jobs. Anything it cannot find out is a refusal. session is "" for
// the default one, which only a session that stays may be.
func (c *conn) checkIdle(ctx context.Context, group, session string, stays bool) (*pb.GroupInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	gi, err := c.groupInfo(ctx, group)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(gi.GetSessions(), session) && !(stays && session == "") {
		return nil, fmt.Errorf("%s has no session %s", group, session)
	}
	gl, err := c.h.api.GoalList(ctx, &pb.GoalListReq{Group: group})
	if err := callErr("goal_list", gl, err); err != nil {
		return nil, err
	}
	var live []string
	if n := gi.GetPendingApprovals()[session]; n > 0 {
		live = append(live, "a decision is open")
	}
	switch c.h.turnOf(group, session) {
	case turnRuns:
		live = append(live, "its turn is running")
	case turnUnknown:
		live = append(live, "a turn is running in "+group+" and it is not clear in which session")
	}
	// What waits per session leaves out compactions: what no other session
	// accounts for may be this one's.
	n := gi.GetQueued()
	for s, w := range gi.GetQueuedSessions() {
		if normSession(s) != session {
			n -= w
		}
	}
	if n > 0 {
		live = append(live, fmt.Sprintf("%d queued in %s", n, group))
	}
	for _, g := range gl.GetGoals() {
		if g.GetGroup() == group && normSession(g.GetOriginSession()) == session && !goalOver(g.GetStatus()) {
			live = append(live, fmt.Sprintf("goal %s is %s", g.GetName(), strings.ReplaceAll(g.GetStatus(), "_", " ")))
		}
	}
	for _, j := range gi.GetJobs() {
		if !stays && gi.GetRunning() && normSession(j.GetSession()) == session && j.GetStatus() == "running" {
			live = append(live, "job "+j.GetId()+" is running")
		}
	}
	if len(live) > 0 {
		return nil, errInUse(strings.Join(live, ", "))
	}
	return gi, nil
}

// errInUse is a refusal for live work, which it names.
type errInUse string

func (e errInUse) Error() string { return "still in use: " + string(e) }

// goalOver: the daemon's terminal goal states (daemon goalTerminal). A
// status not known here counts as live.
func goalOver(status string) bool {
	switch status {
	case "met", "cancelled", "exhausted":
		return true
	}
	return false
}
