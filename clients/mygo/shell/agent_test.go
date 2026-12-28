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
