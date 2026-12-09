package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// shimSandbox points every shim path at a temp dir and installs fake real
// harness binaries there; it returns the PATH dir holding them.
func shimSandbox(t *testing.T) (binDir string) {
	t.Helper()
	usePiTemplates(t)
	root := t.TempDir()
	saved := []*string{&shellBinDir, &harnessStatePath, &shellCodexHome, &shellPiAgentDir, &shellClaudeConfigDir}
	old := make([]string, len(saved))
	for i, p := range saved {
		old[i] = *p
	}
	t.Cleanup(func() {
		for i, p := range saved {
			*p = old[i]
		}
	})
	// No host proxy unless a test starts one (activation_test.go): the shim
	// must never reach a real 127.0.0.1:18888 from a unit test.
	oldAddr, oldTimeout := activationAddr, activationTimeout
	t.Cleanup(func() { activationAddr, activationTimeout = oldAddr, oldTimeout })
	activationAddr, activationTimeout = deadAddr(t), time.Second
	shellBinDir = filepath.Join(root, "shell-bin")
	harnessStatePath = filepath.Join(root, "run", "harness.json")
	shellCodexHome = filepath.Join(root, "ws", ".codex-shell")
	shellPiAgentDir = filepath.Join(root, "ws", ".pi", "shell-agent")
	shellClaudeConfigDir = filepath.Join(root, "ws", ".claude-shell")
	binDir = filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{harnessClaude, harnessCodex, harnessPi} {
		if err := os.WriteFile(filepath.Join(binDir, h), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return binDir
}

func testState(provider string, mcp []string) harnessState {
	return buildHarnessState([]byte(`{"provider":"`+provider+`"}`), mcp, harnessTestEnv)
}

func TestShimName(t *testing.T) {
	for in, want := range map[string]string{"claude": "claude", "/run/koto/shell-bin/codex": "codex",
		"pi": "pi", "fc-agent": "", "/sbin/init": "", "claude-code": ""} {
		got, ok := shimName(in)
		if got != want || ok != (want != "") {
			t.Fatalf("shimName(%q) = %q,%v", in, got, ok)
		}
	}
}

func TestShellPATHFirstOnce(t *testing.T) {
	got := shellPATH("/usr/bin:" + shellBinDir + "::/bin")
	if got != shellBinDir+":/usr/bin:/bin" {
		t.Fatalf("shellPATH = %q", got)
	}
	if shellPATH(got) != got {
		t.Fatal("shellPATH not idempotent")
	}
}

// Every harness/provider combination that does not match is refused with a
// message naming the group's provider and the harness to use instead; claude
// and codex refusals also point at pi, which serves every proxied provider.
func TestShimProviderMismatchRefused(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	for _, p := range []string{"claudesdk", "openai", "minimax", "venice", "bogus"} {
		for _, h := range []string{harnessClaude, harnessCodex, harnessPi} {
			if shimServes(h, p) {
				continue
			}
			_, _, _, _, err := shimPlan(h, nil, env, testState(p, nil))
			if !errors.Is(err, errProviderMismatch) {
				t.Fatalf("%s in %s group: err %v, want mismatch", h, p, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, "refusing to start "+h) || !strings.Contains(msg, `"`+p+`"`) {
				t.Fatalf("refusal %q", msg)
			}
			if want, ok := providerHarness[p]; ok && !strings.Contains(msg, "Run `"+want+"` instead") {
				t.Fatalf("refusal %q does not name %s", msg, want)
			}
			if piServes(p) && !strings.Contains(msg, "`pi`") {
				t.Fatalf("refusal %q does not mention pi", msg)
			}
		}
	}
	if !shimServes(harnessPi, "venice") || shimServes(harnessPi, "bogus") {
		t.Fatal("pi must serve every proxied provider and only those")
	}
	// And runShim never execs on a refusal.
	writeHarnessState(testState("claudesdk", nil))
	err := runShim(harnessCodex, nil, env, io.Discard, func(string, []string, []string) error {
		t.Fatal("exec on mismatch")
		return nil
	})
	if !errors.Is(err, errProviderMismatch) {
		t.Fatalf("runShim: %v", err)
	}
}

// claude in the shell: proxy base URL, no API key in env (apiKeyHelper
// placeholder instead → no OAuth/trust prompt), telemetry off, origin header,
// shims first on PATH, and the turn markers (KOTO_SESSION) gone.
func TestShimPlanClaude(t *testing.T) {
	bin := shimSandbox(t)
	environ := []string{"PATH=/usr/bin:" + bin, "HOME=/workspace", "KOTO_SESSION=default",
		"KOTO_TRACEPARENT=00-x", "ANTHROPIC_API_KEY=sk-ant-REAL", "CLAUDE_CODE_OAUTH_TOKEN=tok",
		"ANTHROPIC_CUSTOM_HEADERS=traceparent: stale"}
	got, argv, env, w, err := shimPlan(harnessClaude, []string{"-p", "hi"}, environ,
		testState("claudesdk", []string{"docs"}))
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(bin, "claude") {
		t.Fatalf("bin %q", got)
	}
	if argv[0] != "claude" || argv[1] != "--settings" || !slices.Equal(argv[len(argv)-2:], []string{"-p", "hi"}) {
		t.Fatalf("argv %q", argv)
	}
	var s map[string]string
	if json.Unmarshal([]byte(argv[2]), &s) != nil || s["apiKeyHelper"] != "echo proxied" {
		t.Fatalf("settings %q", argv[2])
	}
	if !slices.Contains(argv, "--mcp-config") || !slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, `"docs"`) }) {
		t.Fatalf("granted MCP missing: %q", argv)
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "KOTO_SESSION", "KOTO_TRACEPARENT"} {
		if _, ok := lastEnv(env, k); ok {
			t.Fatalf("%s survived: %q", k, env)
		}
	}
	for k, v := range map[string]string{
		"ANTHROPIC_BASE_URL":                       "http://127.0.0.1:18888",
		"ANTHROPIC_CUSTOM_HEADERS":                 "X-Koto-Origin: shell",
		"DISABLE_TELEMETRY":                        "1",
		"DISABLE_AUTOUPDATER":                      "1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"HOME": "/workspace",
	} {
		if envValue(env, k) != v {
			t.Fatalf("%s=%q, want %q", k, envValue(env, k), v)
		}
	}
	if !strings.HasPrefix(envValue(env, "PATH"), shellBinDir+":") {
		t.Fatalf("PATH %q", envValue(env, "PATH"))
	}
	if w.Model != "claude-default" {
		t.Fatalf("model %q", w.Model)
	}
}

// codex / pi: runShim writes the generated config into the shell's own config
// dir (never the turns'), with placeholders and the origin header, then execs.
func TestRunShimCodexAndPiConfig(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	type call struct {
		bin  string
		argv []string
		env  []string
	}
	var c call
	fake := func(b string, a, e []string) error { c = call{b, a, e}; return nil }

	writeHarnessState(testState("openai", []string{"docs"}))
	if err := runShim(harnessCodex, []string{"exec", "hi"}, env, io.Discard, fake); err != nil {
		t.Fatal(err)
	}
	toml, err := os.ReadFile(filepath.Join(shellCodexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`base_url = "http://127.0.0.1:18888/v1"`, `"X-Koto-Origin" = "shell"`, `mcp_servers.docs`} {
		if !strings.Contains(string(toml), want) {
			t.Fatalf("config.toml lacks %q:\n%s", want, toml)
		}
	}
	if envValue(c.env, "CODEX_HOME") != shellCodexHome || envValue(c.env, "CODEX_HOME") == codexHome ||
		envValue(c.env, "KOTO_OPENAI_API_KEY") != "koto-proxied" || c.bin != filepath.Join(bin, "codex") ||
		!slices.Equal(c.argv, []string{"codex", "exec", "hi"}) {
		t.Fatalf("codex exec %+v", c)
	}
	if fi, _ := os.Stat(filepath.Join(shellCodexHome, "config.toml")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.toml mode %v", fi.Mode())
	}

	writeHarnessState(testState("minimax", []string{"docs"}))
	if err := runShim(harnessPi, nil, env, io.Discard, fake); err != nil {
		t.Fatal(err)
	}
	mj, err := os.ReadFile(filepath.Join(shellPiAgentDir, "models.json"))
	if err != nil || !strings.Contains(string(mj), `"X-Koto-Origin": "shell"`) {
		t.Fatalf("models.json %s %v", mj, err)
	}
	if _, err := os.Stat(filepath.Join(shellPiAgentDir, "mcp.json")); err != nil {
		t.Fatalf("mcp.json with grants: %v", err)
	}
	if envValue(c.env, "PI_CODING_AGENT_DIR") != shellPiAgentDir || argAfter(c.argv, "--provider") == "" ||
		!slices.Contains(c.argv, "builtin:mcp") {
		t.Fatalf("pi exec %+v", c)
	}
	// Grants revoked: MCP leaves the shell too.
	writeHarnessState(testState("minimax", nil))
	if err := runShim(harnessPi, nil, env, io.Discard, fake); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(shellPiAgentDir, "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("stale mcp.json: %v", err)
	}
	if slices.Contains(c.argv, "builtin:mcp") {
		t.Fatalf("pi still loads MCP: %q", c.argv)
	}
}

// Only the allowlisted init env is published (the state file is
// world-readable); MCP appears only with grants.
func TestHarnessStateAllowlist(t *testing.T) {
	shimSandbox(t)
	env := map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:18888",
		"GH_TOKEN": "ghp_REAL", "KOTO_SOMETHING_SECRET": "x"}
	st := buildHarnessState(nil, nil, env)
	if st.Provider != "claudesdk" || st.MCP != nil || !slices.Equal(st.Env, []string{"ANTHROPIC_BASE_URL=http://127.0.0.1:18888"}) {
		t.Fatalf("state %+v", st)
	}
	writeHarnessState(st)
	fi, err := os.Stat(harnessStatePath)
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("state file %v %v", fi, err)
	}
	b, _ := os.ReadFile(harnessStatePath)
	if strings.Contains(string(b), "ghp_") || strings.Contains(string(b), "SECRET") {
		t.Fatalf("leaked: %s", b)
	}
	got, err := readHarnessState()
	if err != nil || got.Provider != "claudesdk" {
		t.Fatalf("read back %+v %v", got, err)
	}
}

// A shim never execs itself: the shim dir and anything resolving to this
// binary are skipped when looking for the real harness.
func TestRealHarnessBinarySkipsShims(t *testing.T) {
	shimSandbox(t)
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	loop := t.TempDir()
	if err := os.Symlink(self, filepath.Join(loop, "pi")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shellBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(self, filepath.Join(shellBinDir, "pi"))
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "pi"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := realHarnessBinary("pi", shellBinDir+":"+loop+":"+real)
	if err != nil || got != filepath.Join(real, "pi") {
		t.Fatalf("got %q %v", got, err)
	}
}

// No harness state (not the koto shell / fc-agent not initialised): a clear
// error, no exec.
func TestRunShimWithoutState(t *testing.T) {
	bin := shimSandbox(t)
	err := runShim(harnessClaude, nil, []string{"PATH=" + bin}, io.Discard, func(string, []string, []string) error {
		t.Fatal("exec without state")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "no harness wiring") {
		t.Fatalf("err %v", err)
	}
}

// The `pi` shim is a fresh exec of fc-agent: main() hands over to shimMain
// before any PID-1 init (bootImage / imageRoot never run). Its template lookup
// must still find the tools tree's minimax template, with no override set by
// init (live: "open /usr/local/share/koto/pi/models.minimax.json: no such
// file" in an image-mode group, where the template is under /opt/koto).
func TestShimPiTemplateDirWithoutPID1Init(t *testing.T) {
	bin := shimSandbox(t)
	tmpl, err := os.ReadFile(filepath.Join("pi", "models.minimax.json"))
	if err != nil {
		t.Fatal(err)
	}
	// What a shim process sees: no test override, no init-time assignment.
	piTemplateDir = ""
	root := t.TempDir()
	tools, legacy := filepath.Join(root, "opt-koto"), filepath.Join(root, "usr-local")
	prevRoots := piTemplateRoots
	t.Cleanup(func() { piTemplateRoots = prevRoots })
	piTemplateRoots = []string{tools, legacy}
	if prevRoots[0] != toolsDir {
		t.Fatalf("default roots %q must start at toolsDir %q", prevRoots, toolsDir)
	}
	put := func(base string) {
		d := filepath.Join(base, "share", "koto", "pi")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "models.minimax.json"), tmpl, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"PATH=" + bin}
	run := func() error {
		writeHarnessState(testState("minimax", nil))
		return runShim(harnessPi, []string{"-p", "hi"}, env, io.Discard,
			func(string, []string, []string) error { return nil })
	}
	// Image mode: only the tools tree has it.
	put(tools)
	if err := run(); err != nil {
		t.Fatalf("image-mode shim: %v", err)
	}
	if got := piTemplatePath("minimax"); got != filepath.Join(tools, "share/koto/pi/models.minimax.json") {
		t.Fatalf("template path %q", got)
	}
	mj, err := os.ReadFile(filepath.Join(shellPiAgentDir, "models.json"))
	if err != nil || !strings.Contains(string(mj), "minimax") || !strings.Contains(string(mj), `"X-Koto-Origin": "shell"`) {
		t.Fatalf("models.json %s %v", mj, err)
	}
	// Legacy rootfs: no tools tree, the template is under /usr/local.
	if err := os.RemoveAll(tools); err != nil {
		t.Fatal(err)
	}
	put(legacy)
	if err := run(); err != nil {
		t.Fatalf("legacy-rootfs shim: %v", err)
	}
	// A tools tree is chosen whole: present but lacking the file is an error,
	// never a fallback to the (image-writable) /usr/local copy.
	if err := os.MkdirAll(filepath.Join(tools, "share", "koto"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), filepath.Join(tools, "share/koto/pi")) {
		t.Fatalf("missing tools-tree template: %v", err)
	}
}

// Interactive claude in the shell: the shim points CLAUDE_CONFIG_DIR at the
// shell's own config dir and pre-accepts workspace trust there (the turns
// skip the dialog with -p), keeping whatever Claude Code stored, never
// trusting a directory outside the workspace.
func TestShimClaudeTrustPreAccepted(t *testing.T) {
	bin := shimSandbox(t)
	writeHarnessState(testState("claudesdk", nil))
	// Claude Code's own state from an earlier launch must survive.
	if err := os.MkdirAll(shellClaudeConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	prior := `{"numStartups":3,"projects":{"/workspace":{"allowedTools":["Bash"]}}}`
	if err := os.WriteFile(filepath.Join(shellClaudeConfigDir, ".claude.json"), []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}
	var env []string
	fake := func(_ string, _ []string, e []string) error { env = e; return nil }
	if err := runShim(harnessClaude, nil, []string{"PATH=" + bin}, io.Discard, fake); err != nil {
		t.Fatal(err)
	}
	if envValue(env, "CLAUDE_CONFIG_DIR") != shellClaudeConfigDir {
		t.Fatalf("CLAUDE_CONFIG_DIR=%q", envValue(env, "CLAUDE_CONFIG_DIR"))
	}
	p := filepath.Join(shellClaudeConfigDir, ".claude.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		NumStartups            int  `json:"numStartups"`
		HasCompletedOnboarding bool `json:"hasCompletedOnboarding"`
		Projects               map[string]struct {
			HasTrustDialogAccepted bool     `json:"hasTrustDialogAccepted"`
			AllowedTools           []string `json:"allowedTools"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	ws := cfg.Projects[wsDir]
	if !ws.HasTrustDialogAccepted || !cfg.HasCompletedOnboarding {
		t.Fatalf("trust not pre-accepted: %s", b)
	}
	if cfg.NumStartups != 3 || !slices.Equal(ws.AllowedTools, []string{"Bash"}) {
		t.Fatalf("claude's own state lost: %s", b)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf(".claude.json mode %v", fi.Mode())
	}
	// Launch dirs: inside the workspace trusted, outside never.
	if got := claudeTrustDirs("/workspace", "/workspace/koto/sub"); !slices.Equal(got, []string{"/workspace", "/workspace/koto/sub"}) {
		t.Fatalf("inside: %q", got)
	}
	for _, cwd := range []string{"/tmp", "/workspacex", "/", "", "rel"} {
		if got := claudeTrustDirs("/workspace", cwd); !slices.Equal(got, []string{"/workspace"}) {
			t.Fatalf("cwd %q: %q", cwd, got)
		}
	}
	// A corrupt file is replaced, not fatal.
	if out, err := claudeTrustConfig([]byte("{nope"), []string{"/workspace"}); err != nil || !strings.Contains(string(out), `"hasTrustDialogAccepted": true`) {
		t.Fatalf("corrupt: %s %v", out, err)
	}
}
