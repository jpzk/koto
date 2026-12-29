package main

// goal_ask.go: decision requests. ANY session (the default one, a named
// chat session, a goal's work session) asks the operator over the ctl plane:
//
//	{"cmd":"ask","session":"<$KOTO_SESSION>","nonce":"<client id>",
//	 "id":"<goal id, goal turns only>","question":"…","options":["a","b"]}
//
// The claude CLI under -p --bare exposes no AskUserQuestion tool (fcguest
// mode.go: Bash/Edit/Read only), so the koto verb (sidecar cs-ask) is the one
// path, and it works the same for yolo and confirm sessions.
//
// The request joins the session's approval queue (approvals.go) as a kind=ask
// entry, so it is an inbox item like any other (approval queue / "!N" / TUI
// and web inbox / gRPC WatchInbox). No auto-deny deadline. The guest sends
// the line on a connection of its own and pauses the turn's worker clock
// until the answer comes back (fcguest ctl.go), so the ctl plane is never
// held and the turn budget does not run while the operator thinks. While a
// turn waits on it the host stall clock is paused too (approvalsPending).
//
// Lifetime: the item belongs to the OPERATOR's inbox, not to the turn:
//
//   - in-turn: the ctl response IS the answer; the guest appends it to
//     .cs/ctl.out (tagged with the client nonce, so concurrent asks in one
//     group never read each other's answer), which is how it reaches the turn.
//   - the turn ends first (it timed out, was interrupted, or simply finished):
//     the ask is DETACHED, not cancelled. The waiting ctl call returns
//     pending=true and the item stays in the inbox. When the operator answers
//     later, a chat session gets the answer as a new turn
//     ("[koto] decision answered: <q> -> <a>"); a goal gets it as a durable
//     steer ("decision") in its next iteration's prompt.
//   - asking the same question again in the same session while it is still
//     open re-attaches to the existing item (a new goal iteration, or a turn
//     resuming after a tool timeout) instead of queueing a duplicate.
//
// Only the operator answers (gRPC Approve — operator-only): allow + text =
// the decision (an option or free text), deny = "stop and wait" (the card's
// default, a safe no-op). Cancelled only by an explicit operator act on its
// owner: goal cancel / goal end (its goal is over) or stopping the group.
//
// Bounded: askMaxPerSession open asks per session, approvalMaxPerGroup open
// approvals per group, the question/option caps below, and goalApprovalHardCap
// as the absolute item lifetime.

import (
	"fmt"
	"strings"
	"time"
)

const (
	askQuestionMax = 500 // runes
	askOptionsMax  = 8
	askOptionMax   = 120 // runes
	askNonceMax    = 64  // bytes, [A-Za-z0-9_-]
	// askMaxPerSession bounds the open decision requests of one session.
	askMaxPerSession = 4
	kindAsk          = "ask"
	// askDeclined is what the worker reads when the operator picks the
	// default "stop and wait" row (deny with no text).
	askDeclined = "the operator declined to decide now — do not proceed with this decision; stop and wait (end the iteration) unless other work is unaffected"
	// askPendingChat / askPendingGoal are the pending=true text: the turn
	// that asked is over, the item stays in the inbox.
	askPendingChat = "the turn ended before the operator answered; the decision stays in the operator's inbox and the answer will arrive in this session as a new turn"
	askPendingGoal = "the goal turn ended before the operator answered; the decision stays in the operator's inbox and the answer will reach the next iteration as an operator steer"
)

// askAnswer is how resolveApproval hands an ask's decision to its owner.
type askAnswer struct {
	allow bool
	msg   string
	who   string
}

// askWaiter is one blocked ctl ask attached to an open request. Whoever
// removes it from pendingApproval.waiter (under approvalsMu) decides its
// fate: the answer owner sends on ch, detach/replace closes detach.
type askWaiter struct {
	ch     chan askAnswer
	detach chan struct{}
}

// askResp is the ask verb's ctl answer (ctlpb.go maps it).
type askResp struct {
	baseResp
	AskID    string `json:"ask_id,omitempty"`
	Answered bool   `json:"answered"`
	Answer   string `json:"answer,omitempty"`
	Pending  bool   `json:"pending,omitempty"`
	Nonce    string `json:"nonce,omitempty"`
}

// askWaitHook, when non-nil, is called once the ask is queued (tests).
var askWaitHook func(g, session, id string)

// askDeliverFn delivers a detached chat ask's answer as a new turn. Test
// seam; nil = enqueueSend (not initialized to it directly: that would form a
// static initialization cycle through the send path).
var askDeliverFn func(g, session, msg string) error

func askDeliver(g, session, msg string) error {
	if fn := askDeliverFn; fn != nil {
		return fn(g, session, msg)
	}
	_, err := enqueueSendFrom(g, session, msg, "inbox", false)
	return err
}

// askDeliverRetry is the wait between delivery attempts when the session's
// queue refuses the answer turn.
var askDeliverRetry = 30 * time.Second

// goalAskNormalize validates and cleans a request; "" error = ok.
func goalAskNormalize(question string, options []string) (string, []string, string) {
	q := strings.TrimSpace(truncateRunes(flattenInline(sanitize(question)), askQuestionMax))
	if q == "" {
		return "", nil, "ask: empty question"
	}
	if len(options) > askOptionsMax {
		return "", nil, "ask: at most 8 options"
	}
	var opts []string
	seen := map[string]bool{}
	for _, o := range options {
		o = strings.TrimSpace(truncateRunes(flattenInline(sanitize(o)), askOptionMax))
		if o == "" || seen[o] {
			continue
		}
		seen[o] = true
		opts = append(opts, o)
	}
	return q, opts, ""
}

// askNonceOK: the client nonce is echoed into ctl.out verbatim, so it is
// restricted to a short token charset.
func askNonceOK(n string) bool {
	if len(n) > askNonceMax {
		return false
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// askErr is an error answer that still carries the nonce.
func askErr(nonce, msg string) askResp {
	return askResp{baseResp: baseResp{Error: msg}, Nonce: nonce}
}

// resolveAskTarget works out which session the ask belongs to and whether it
// is a goal's. A goal id, or a goal work session named as the caller, takes
// the goal path: allowed only while that goal's work turn is in flight (the
// goal_done window). Any other session is a chat session of the group.
func resolveAskTarget(owner, goalID, session string) (sess, gid string, err error) {
	s, serr := normalizeSession(strings.TrimSpace(session))
	if serr != nil {
		s = "" // malformed attribution → default session, like notify/job_done
	}
	if goalID == "" && !isReservedSession(s) {
		return s, "", nil
	}
	if isJudgeSession(s) {
		return "", "", fmt.Errorf("a goal judge cannot ask the operator")
	}
	goalLock.Lock()
	defer goalLock.Unlock()
	id := goalID
	if id == "" {
		// The work session names its goal: pick the open window it owns.
		for gid, grp := range goalDoneOpen {
			if grp != owner {
				continue
			}
			if it := findGoalByIDLocked(gid); it != nil && goalWorkSessionFor(goalSessionSlug(*it)) == s {
				id = gid
				break
			}
		}
	}
	gid, err = resolveGoalWindowLocked(goalDoneOpen, owner, id, "goal turn")
	if err != nil {
		return "", "", fmt.Errorf("%v (a goal ask works only from that goal's work turn)", err)
	}
	it := findGoalByIDLocked(gid)
	if it == nil {
		return "", "", fmt.Errorf("goal %s not found", gid)
	}
	return goalWorkSessionFor(goalSessionSlug(*it)), gid, nil
}

// goalAsk serves the ask verb for group owner (name kept from the goal-only
// days; it serves every session). It blocks until the operator answers or
// the turn that asked ends (pending=true, the item stays open).
func goalAsk(owner, goalID, question string, options []string, session, nonce string) any {
	if !askNonceOK(nonce) {
		return errResp("ctl: ask: invalid nonce")
	}
	q, opts, bad := goalAskNormalize(question, options)
	if bad != "" {
		return askErr(nonce, "ctl: "+bad)
	}
	sess, gid, err := resolveAskTarget(owner, goalID, session)
	if err != nil {
		return askErr(nonce, "ctl: ask: "+err.Error())
	}
	w := &askWaiter{ch: make(chan askAnswer, 1), detach: make(chan struct{})}

	approvalsMu.Lock()
	var p *pendingApproval
	n, inSess := 0, 0
	for kk, pp := range approvals {
		if kk.g != owner {
			continue
		}
		n++
		if kk.s == sess && pp.kind == kindAsk {
			inSess++
			if pp.summary == q && p == nil {
				p = pp // same question still open: re-attach
			}
		}
	}
	reattach := p != nil
	if !reattach {
		if inSess >= askMaxPerSession {
			approvalsMu.Unlock()
			return askErr(nonce, fmt.Sprintf("ctl: ask: %d decision requests already open in this session; wait for an answer", askMaxPerSession))
		}
		if n >= approvalMaxPerGroup {
			approvalsMu.Unlock()
			return askErr(nonce, "ctl: ask: too many pending approvals")
		}
		id := "ask-" + otelNewID()
		p = &pendingApproval{
			key: approvalKey{owner, sess, 0, id}, tool: kindAsk, kind: kindAsk, options: opts,
			summary: truncateBytes(q, approvalSummaryMax*4), created: time.Now(),
			answer: make(chan askAnswer, 1), goalID: gid,
		}
		approvals[p.key] = p
	}
	if old := p.waiter; old != nil {
		close(old.detach) // superseded: the newer call gets the answer
	}
	p.waiter = w
	k := p.key
	approvalsMu.Unlock()

	if reattach {
		emitLogfG("approval", owner, "info", "[%s] session=%s decision %s re-attached", owner, sessionMarkerName(sess), k.id)
	} else {
		inboxChanged()
		emit(owner, Event{Event: "approval_request", Session: sess, ID: k.id, Name: kindAsk,
			Text: p.summary, Kind: kindAsk, Options: opts})
		emitLogfG("approval", owner, "info", "[%s] session=%s decision %s requested (%d options, no deadline)",
			owner, sessionMarkerName(sess), k.id, len(opts))
		go askOwn(p)
	}
	if askWaitHook != nil {
		askWaitHook(owner, sess, k.id)
	}

	select {
	case a := <-w.ch:
		return askAnswerResp(k.id, nonce, a)
	case <-w.detach:
		pend := askPendingChat
		if gid != "" {
			pend = askPendingGoal
		}
		return askResp{baseResp: baseResp{OK: true}, AskID: k.id, Pending: true, Answer: pend, Nonce: nonce}
	}
}

func askAnswerResp(id, nonce string, a askAnswer) askResp {
	if !a.allow {
		if askSystemCancel(a.who) {
			return askResp{baseResp: baseResp{Error: "ask: cancelled (" + a.who + ") before an answer"}, AskID: id, Nonce: nonce}
		}
		ans := askDeclined
		if a.msg != "" {
			ans = askDeclined + ". operator note: " + a.msg
		}
		return askResp{baseResp: baseResp{OK: true}, AskID: id, Answered: false, Answer: ans, Nonce: nonce}
	}
	return askResp{baseResp: baseResp{OK: true}, AskID: id, Answered: true, Answer: a.msg, Nonce: nonce}
}

// askSystemCancel: the ask was resolved by the system (its goal or group
// went away, or the hard cap), not by an operator decision.
func askSystemCancel(who string) bool {
	switch who {
	case "goal-cancel", "goal-end", "vm-stop", "hard-cap":
		return true
	}
	return false
}

// askOwn owns one open ask for its whole life: it waits for the answer (or
// the hard cap) and hands it to the attached waiter, or (detached) delivers
// it to the session itself.
func askOwn(p *pendingApproval) {
	var a askAnswer
	select {
	case a = <-p.answer:
	case <-time.After(goalApprovalHardCap):
		resolveApproval(p.key, false, decTimeout, "", "hard-cap", true)
		a = <-p.answer
	}
	approvalsMu.Lock()
	w := p.waiter
	p.waiter = nil
	approvalsMu.Unlock()
	if w != nil {
		w.ch <- a
		return
	}
	askDeliverDetached(p, a)
}

// askDeliverDetached gets a detached ask's decision to its session. Goal:
// approveOperator already recorded an answer with text as a "decision"
// steer; a bare decline is recorded here so the next iteration knows.
// Chat session: a new turn.
func askDeliverDetached(p *pendingApproval, a askAnswer) {
	if askSystemCancel(a.who) {
		return
	}
	k := p.key
	if p.goalID != "" {
		if !a.allow && a.msg == "" {
			goalAddSteer(k.g, k.s, "decision", a.who, "Q: "+p.summary+" → A: declined (stop and wait)")
		}
		return
	}
	var msg string
	if a.allow {
		msg = "[koto] decision answered: " + p.summary + " -> " + a.msg
	} else {
		msg = "[koto] decision answered: " + p.summary + " -> declined (" + askDeclined + ")"
		if a.msg != "" {
			msg += " operator note: " + a.msg
		}
	}
	msg += "\n(the operator answered your earlier cs-ask " + k.id + " after its turn had ended)"
	go func() {
		for i := 0; i < 10; i++ {
			err := askDeliver(k.g, k.s, msg)
			if err == nil {
				emitLogfG("approval", k.g, "info", "[%s] session=%s decision %s delivered as a new turn", k.g, sessionMarkerName(k.s), k.id)
				return
			}
			emitLogfG("approval", k.g, "warn", "[%s] session=%s decision %s: delivery failed (%v), retrying", k.g, sessionMarkerName(k.s), k.id, err)
			time.Sleep(askDeliverRetry)
		}
	}()
}

// detachAsks detaches every waiting ask of (g, session): the turn they were
// raised from is over. The items stay open in the inbox.
func detachAsks(g, session string) {
	approvalsMu.Lock()
	n := 0
	for k, p := range approvals {
		if k.g == g && k.s == session && p.kind == kindAsk && p.waiter != nil {
			close(p.waiter.detach)
			p.waiter = nil
			n++
		}
	}
	approvalsMu.Unlock()
	if n > 0 {
		inboxChanged()
		emitLogfG("approval", g, "info", "[%s] session=%s %d decision request(s) detached at turn end (still open)", g, sessionMarkerName(session), n)
	}
}

// cancelAsks resolves every open ask of (g, session) ("*" = all sessions) as
// cancelled by who: their owner (goal, group) is gone.
func cancelAsks(g, session, who string) {
	approvalsMu.Lock()
	var ks []approvalKey
	for k, p := range approvals {
		if k.g == g && (session == "*" || k.s == session) && p.kind == kindAsk {
			ks = append(ks, k)
		}
	}
	approvalsMu.Unlock()
	for _, k := range ks {
		resolveApproval(k, false, decDeny, "", who, true)
	}
}

// cancelGoalAsks: the goal owning work session is cancelled.
func cancelGoalAsks(g, session string) { cancelAsks(g, session, "goal-cancel") }

// pendingAskIn reports whether (g, session) has a decision request open.
func pendingAskIn(g, session string) bool {
	approvalsMu.Lock()
	defer approvalsMu.Unlock()
	for k, p := range approvals {
		if k.g == g && k.s == session && p.kind == kindAsk {
			return true
		}
	}
	return false
}
