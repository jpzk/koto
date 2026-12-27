package shell

import "testing"

func TestAgentKind(t *testing.T) {
	for model, want := range map[string]string{
		"claude-opus-5":   "claude",
		"Claude-Sonnet-4": "claude",
		"gpt-5":           "openai",
		"gpt-5-codex":     "openai",
		"codex-mini":      "openai",
		"o3":              "openai",
		"":                "",
		"llama-3":         "",
		"pi":              "",
	} {
		if got := agentKind(model); got != want {
			t.Errorf("agentKind(%q) = %q, want %q", model, got, want)
		}
	}
	if agentIcon("claude-x") != icAgentClaude || agentIcon("gpt-4") != icAgentOpenAI || agentIcon("") != icAgentDot {
		t.Fatal("agentIcon does not follow agentKind")
	}
}

// A stopped group's cards say so (the old tree's "(stopped)"), on desktop
// and on the phone list; running groups do not.
func TestStoppedGroupMarked(t *testing.T) {
	h := newHarness(t, 0)
	for _, w := range []int{1440, 390} {
		h.tt.SetSize(w, 844)
		h.tt.Frame()
		h.tt.Frame()
		n := 0
		for _, cd := range h.app.cards() {
			if g := h.app.group(cd.s.ref.Group); g != nil && !g.Running {
				n++
			}
		}
		if n == 0 {
			t.Fatal("mock has no card of a stopped group")
		}
		h.want("stopped")
	}
}
