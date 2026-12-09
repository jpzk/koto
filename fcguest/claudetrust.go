package main

// claudetrust.go — interactive `claude` in the shared terminal opens straight
// at its prompt.
//
// Turns never see Claude Code's workspace-trust dialog: they run `claude -p`
// (mode.go claudeBaseArgs), and print mode skips it. An interactive `claude`
// started from the shell does not, and in the group's workspace — which is
// also $HOME — the dialog ("Accessing workspace: /workspace … Yes lasts for
// this session only") came back on every launch (live run sh-live A1b).
//
// Claude Code keeps trust in its global config, $CLAUDE_CONFIG_DIR/.claude.json
// (else ~/.claude.json): projects[<dir>].hasTrustDialogAccepted. A record for
// the launch dir, or for a parent of it inside the same git root, counts.
// The shell harness has its own config dir (shellClaudeConfigDir, set as
// CLAUDE_CONFIG_DIR by the wiring — like codex's CODEX_HOME), and the shim
// merges the trust record for the workspace (and the launch dir, when it is
// inside the workspace) into it before every exec, plus
// hasCompletedOnboarding so a fresh dir does not open on the first-run
// screens either. Everything else in that file is Claude Code's and kept.
//
// What the dialog protects is project config (.claude/settings.json hooks,
// .mcp.json) the user has not looked at. In the shared terminal that config
// lives in the group's own workspace, written by the same worker uid the
// shell runs as — which can equally write ~/.bashrc. Trusting it adds no
// capability; it only removes a prompt. Directories outside the workspace are
// never pre-trusted.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// shellClaudeConfigDir is interactive claude's CLAUDE_CONFIG_DIR in the shell
// (worker-owned; the turns keep ~/.claude.json).
var shellClaudeConfigDir = filepath.Join(wsDir, ".claude-shell")

// claudeTrustDirs: the workspace, plus cwd when it lies inside it.
func claudeTrustDirs(ws, cwd string) []string {
	ws = filepath.Clean(ws)
	out := []string{ws}
	if cwd == "" || !filepath.IsAbs(cwd) {
		return out
	}
	cwd = filepath.Clean(cwd)
	if cwd != ws && strings.HasPrefix(cwd, ws+string(filepath.Separator)) {
		out = append(out, cwd)
	}
	return out
}

// claudeTrustConfig merges the trust records for dirs (and the onboarding
// flag) into an existing .claude.json; an unreadable one is replaced.
func claudeTrustConfig(existing []byte, dirs []string) ([]byte, error) {
	cfg := map[string]any{}
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &cfg); err != nil || cfg == nil {
			cfg = map[string]any{}
		}
	}
	cfg["hasCompletedOnboarding"] = true
	projects, _ := cfg["projects"].(map[string]any)
	if projects == nil {
		projects = map[string]any{}
	}
	for _, d := range dirs {
		p, _ := projects[d].(map[string]any)
		if p == nil {
			p = map[string]any{}
		}
		p["hasTrustDialogAccepted"] = true
		projects[d] = p
	}
	cfg["projects"] = projects
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// trustClaudeShell writes the merged .claude.json into dir (0600, temp file
// + rename, like writeShimFiles).
func trustClaudeShell(dir, cwd string) error {
	p := filepath.Join(dir, ".claude.json")
	old, _ := os.ReadFile(p)
	b, err := claudeTrustConfig(old, claudeTrustDirs(wsDir, cwd))
	if err != nil {
		return err
	}
	return writeShimFiles(dir, []wireFile{{Name: ".claude.json", Data: b}})
}
