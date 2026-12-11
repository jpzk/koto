package main

// Promote a queued prompt to a steer: bare /steer and ctrl+b (steer_cmd.go).
// These pin: bare /steer with a queue promotes the most RECENT queued prompt
// of the session on screen over the Steer RPC with queued=true (text as the
// exact match), without a queue it keeps the usage line; ctrl+b does the same
// and is a hinted no-op with nothing queued; the outcome renders like a steer
// and drops the promoted ⏳ row; the key is listed in help, the palette and
// under the queued rows.

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"koto-protocol/pb"
)

// collectResps executes cmd (descending into batches) and returns every
// daemonRespMsg it produced.
func collectResps(cmd tea.Cmd) []daemonRespMsg {
	if cmd == nil {
		return nil
	}
	var out []daemonRespMsg
	switch v := cmd().(type) {
	case daemonRespMsg:
		out = append(out, v)
	case tea.BatchMsg:
		for _, c := range v {
			out = append(out, collectResps(c)...)
		}
	}
	return out
}

func queuedModel(t *testing.T) Model {
	t.Helper()
	m := inputModel(t, "")
	m.groups["main"] = GroupInfo{Running: true, Queued: 3}
	m.setActiveSession("main", "triage")
	m.pending["main"] = []pendingPrompt{
		{session: "triage", text: "first queued"},
		{session: "other", text: "other session"},
		{session: "triage", text: "second queued"},
		{session: "other", text: "newest but elsewhere"},
	}
	return m
}

// Bare /steer with a queue: promote the most recent prompt of THIS session.
func TestSteerBarePromotesMostRecentQueued(t *testing.T) {
	f := useSteerClient(t, &pb.SteerResp{Ok: true, Interrupted: true, Text: "second queued"})
	m := queuedModel(t)
	cmd := m.dispatchInput("/steer")
	if cmd == nil {
		t.Fatal("bare /steer with a queue sent nothing")
	}
	msg := cmd().(daemonRespMsg)
	if msg.op != "steer_queued" || msg.err != nil {
		t.Fatalf("got op=%q err=%v, want steer_queued ok", msg.op, msg.err)
	}
	if len(f.got) != 1 {
		t.Fatalf("Steer calls = %d, want 1", len(f.got))
	}
	r := f.got[0]
	if !r.GetQueued() || r.GetGroup() != "main" || r.GetSession() != "triage" || r.GetMsg() != "second queued" {
		t.Fatalf("Steer req = {queued:%v group:%q session:%q msg:%q}, want {true main triage \"second queued\"}",
			r.GetQueued(), r.GetGroup(), r.GetSession(), r.GetMsg())
	}
	m.handleDaemonResp(msg)
	if txt := lastLineText(t, m, "sys"); !strings.Contains(txt, "running turn cut") || !strings.Contains(txt, "queued prompt") {
		t.Fatalf("outcome rendered %q", txt)
	}
	// The promoted row is gone; the rest stay, in order.
	var left []string
	for _, p := range m.pending["main"] {
		left = append(left, p.session+":"+p.text)
	}
	if got := strings.Join(left, ","); got != "triage:first queued,other:other session,other:newest but elsewhere" {
		t.Fatalf("pending after promote = %s", got)
	}
}

// Bare /steer without anything queued keeps the usage line, sends nothing.
func TestSteerBareWithoutQueueShowsUsage(t *testing.T) {
	f := useSteerClient(t, &pb.SteerResp{Ok: true})
	m := inputModel(t, "")
	m.pending["main"] = []pendingPrompt{{session: "elsewhere", text: "x"}} // other session only
	if cmd := m.dispatchInput("/steer"); cmd != nil {
		t.Fatal("bare /steer with no queue returned a command")
	}
	if txt := lastLineText(t, m, "err"); !strings.Contains(txt, "usage: /steer <text>") {
		t.Fatalf("rendered %q, want usage", txt)
	}
	if len(f.got) != 0 {
		t.Fatalf("reached the daemon: %+v", f.got)
	}
}

// Queued only per the daemon (ctl/scheduler prompt, no local ⏳ row): a bare
// promote with no match text.
func TestSteerBareDaemonQueuedOnly(t *testing.T) {
	f := useSteerClient(t, &pb.SteerResp{Ok: true, Text: "from ctl"})
	m := inputModel(t, "")
	m.groups["main"] = GroupInfo{Running: true, Queued: 1}
	msg := m.dispatchInput("/steer")().(daemonRespMsg)
	if len(f.got) != 1 || !f.got[0].GetQueued() || f.got[0].GetMsg() != "" {
		t.Fatalf("Steer req = %+v, want queued with empty msg", f.got)
	}
	m.handleDaemonResp(msg)
	if txt := lastLineText(t, m, "sys"); txt != "nothing to steer — queued prompt runs next" {
		t.Fatalf("idle promote rendered %q", txt)
	}
}

// ctrl+b promotes exactly like bare /steer.
func TestSteerQueuedHotkeyPromotes(t *testing.T) {
	f := useSteerClient(t, &pb.SteerResp{Ok: true, Interrupted: true, Text: "second queued"})
	m := queuedModel(t)
	m.input.SetValue("a draft")
	nm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlB})
	m = nm.(Model)
	msgs := collectResps(cmd)
	if len(msgs) != 1 || msgs[0].op != "steer_queued" {
		t.Fatalf("ctrl+b produced %+v, want one steer_queued", msgs)
	}
	if len(f.got) != 1 || !f.got[0].GetQueued() || f.got[0].GetSession() != "triage" || f.got[0].GetMsg() != "second queued" {
		t.Fatalf("Steer req = %+v", f.got)
	}
	if m.input.Value() != "a draft" {
		t.Fatalf("ctrl+b touched the draft: %q", m.input.Value())
	}
}

// ctrl+b with nothing queued: a hint, no RPC.
func TestSteerQueuedHotkeyNoQueueHints(t *testing.T) {
	f := useSteerClient(t, &pb.SteerResp{Ok: true})
	m := inputModel(t, "")
	nm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlB})
	m = nm.(Model)
	if msgs := collectResps(cmd); len(msgs) != 0 {
		t.Fatalf("ctrl+b with no queue sent %+v", msgs)
	}
	if len(f.got) != 0 {
		t.Fatalf("reached the daemon: %+v", f.got)
	}
	if txt := lastLineText(t, m, "sys"); txt != steerQueuedNothing {
		t.Fatalf("hint = %q", txt)
	}
}

// Refusals (goal session, lost race) render as errors, never dropped.
func TestSteerQueuedRefusalShown(t *testing.T) {
	m := inputModel(t, "")
	m.handleDaemonResp(daemonRespMsg{op: "steer_queued", group: "main", session: "goal-x",
		err: errors.New("daemon: goal sessions are steered with goal_steer, not steer")})
	txt := lastLineText(t, m, "err")
	for _, want := range []string{"steer queued refused", "goal_steer", "/goals steer"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("refusal %q missing %q", txt, want)
		}
	}
	m.handleDaemonResp(daemonRespMsg{op: "steer_queued", group: "main",
		err: errors.New("daemon: no queued prompt to promote in this session (it may already have started)")})
	if txt := lastLineText(t, m, "err"); !strings.Contains(txt, "no queued prompt") {
		t.Fatalf("lost-race refusal = %q", txt)
	}
}

// ctrl+b is free in koto-tui (no other handler, palette item or help entry
// claims it) and is listed in help, the palette and under the ⏳ rows.
func TestSteerQueuedKeyListed(t *testing.T) {
	if keySteerQueued != "ctrl+b" {
		t.Fatalf("key = %q", keySteerQueued)
	}
	// bubbles binds ctrl+b to cursor-left in the message bar; our handler
	// runs before input routing, so it must be ours (the left arrow remains).
	bound := func(km any) map[string]bool {
		out := map[string]bool{}
		v := reflect.ValueOf(km)
		for i := 0; i < v.NumField(); i++ {
			if b, ok := v.Field(i).Interface().(key.Binding); ok {
				for _, k := range b.Keys() {
					out[k] = true
				}
			}
		}
		return out
	}
	if ti := bound(textinput.DefaultKeyMap); !ti["left"] {
		t.Fatal("textinput lost its left-arrow binding")
	}
	inHelp, inHelpBare := false, false
	for _, sec := range helpSections() {
		for _, e := range sec.entries {
			if e.key == "ctrl+b" {
				inHelp = true
			}
			if e.key == "/steer" && strings.Contains(e.desc, "ctrl+b") {
				inHelpBare = true
			}
		}
	}
	if !inHelp || !inHelpBare {
		t.Fatalf("help: ctrl+b=%v bare /steer=%v", inHelp, inHelpBare)
	}
	m := inputModel(t, "")
	n := 0
	for _, it := range m.paletteItems() {
		if it.hint == "ctrl+b" {
			n++
			if !strings.Contains(it.title, "queued") {
				t.Errorf("ctrl+b palette item %q", it.title)
			}
		}
	}
	if n != 1 {
		t.Fatalf("palette ctrl+b items = %d, want 1", n)
	}
	// Indicator: the hint line renders under this session's ⏳ rows.
	m = queuedModel(t)
	m.refreshLog()
	if v := m.vp.View(); !strings.Contains(v, "ctrl+b steer now") {
		t.Fatalf("queued rows lack the ctrl+b hint:\n%s", v)
	}
}
