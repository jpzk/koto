package main

// shellharness.go — `claude`, `codex` and `pi` in the shared terminal.
//
// In a group's tmux shell (/shell, `koto ctl shell`) those three names are
// shims: symlinks in shellBinDir, first on the shell's PATH, to fc-agent's own
// binary. Started under one of those names, fc-agent does not boot — main()
// hands over to shimMain before anything else, which
//
//  1. asks the group's proxy for the provider, model and effort activated
//     RIGHT NOW (activation.go → daemon/proxy_harness.go, read from the host's
//     config.json at request time), and takes the MCP grant names and the
//     proxy env from harnessStatePath — written by fc-agent (root, 0644, on
//     tmpfs) at init, on every turn and on every shell attach. The cache's
//     provider/model/effort are used only if the proxy cannot answer. Either
//     way the shim follows the host's config.json, not anything in the
//     workspace;
//  2. refuses a harness that does not serve the group's provider (`codex` in
//     a claudesdk group): the proxy routes every request by the group's
//     provider, so the harness could only fail, or worse, talk to the wrong
//     upstream with the wrong wire format. claude and codex serve exactly
//     their own provider; pi serves every proxied provider it has a leg for
//     (harness.go piShellLegs: claudesdk, openai, venice, plus its own
//     minimax), so the refusal points at pi as well — except on a claudesdk
//     group whose host credential is a Claude subscription: Anthropic serves
//     that to Claude Code only, so pi refuses there (errPiSubscription) and
//     an API key keeps it on. Turns are unaffected: their dispatch stays 1:1
//     (runTurn);
//  3. takes the wiring from wireHarness — the function the agent turns use —
//     writes the harness config files (codex config.toml, pi models.json /
//     mcp.json) and execs the real binary with the wiring's args, then the
//     user's.
//
// The guest only ever holds placeholders: base URLs point at the in-guest
// proxy bridge (127.0.0.1:18888), keys are "proxied"/"koto-proxied", and the
// host swaps them for the real credential (daemon/proxy*.go). Shell requests
// carry X-Koto-Origin: shell, which the proxy strips and records as
// origin=shell on the usage record.
//
// Interrupt targeting: the host's interrupt/steer/mode cut signals ONLY the
// pids fc-agent registered as turn workers (workerreg.go) and their process
// trees. A shim runs as the shell user under tmux, never through startWorker,
// so it is never registered and never in a worker's tree; it also drops
// KOTO_SESSION, so not even the frozen pre-registry argv/env matcher could
// pick it. Conversely a turn's interrupt cannot reach the shell, and nothing
// the shell harness does signals a turn.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

var (
	// shellBinDir holds the shims; prepended to the shell's PATH.
	shellBinDir = "/run/koto/shell-bin"
	// harnessStatePath is fc-agent's record of the wiring inputs.
	harnessStatePath = "/run/koto/harness.json"
	// The shell harnesses' own config dirs (worker-owned, regenerated on
	// every launch). Separate from the turns' so shell-only settings (the
	// origin header) never reach a turn.
	shellCodexHome  = filepath.Join(wsDir, ".codex-shell")
	shellPiAgentDir = filepath.Join(wsDir, ".pi", "shell-agent")
)

// harnessState is what fc-agent publishes for the shims.
type harnessState struct {
	Provider string   `json:"provider"`
	Model    string   `json:"model,omitempty"`
	Effort   string   `json:"effort,omitempty"`
	MCP      []string `json:"mcp,omitempty"`
	Env      []string `json:"env"`
	// Cred comes only from the live activation (activation.go), never from
	// fc-agent's cache file, which does not know the host's credential.
	Cred string `json:"-"`
}

// harnessEnvKeys is the init env a harness's wiring may read. Nothing else of
// the init env is published (it is world-readable, and only these are needed).
var harnessEnvKeys = []string{
	"ANTHROPIC_BASE_URL",
	"KOTO_OPENAI_BASE_URL",
	"KOTO_OPENAI_API_KEY",
	"KOTO_DEFAULT_CLAUDE_MODEL",
	"KOTO_DEFAULT_OPENAI_MODEL",
	"KOTO_DEFAULT_MINIMAX_MODEL",
	"KOTO_DEFAULT_VENICE_MODEL", // pi's venice leg (piShellLegs)
}

var (
	harnessMu     sync.Mutex
	harnessCfg    []byte   // last config.json the host sent (MsgReq / ShellAttachReq)
	harnessGrants []string // last MCP grants the host sent
)

// publishHarnessState records the host's latest config.json (empty = keep the
// previous one) and, when setGrants, its MCP grants (nil = none: revoked
// grants leave the shell too), then rewrites harnessStatePath.
func publishHarnessState(cfg []byte, grants []string, setGrants bool) {
	harnessMu.Lock()
	defer harnessMu.Unlock()
	if len(cfg) > 0 {
		harnessCfg = append([]byte(nil), cfg...)
	}
	if setGrants {
		harnessGrants = mcpGrantedNames(grants)
	}
	initEnvMu.Lock()
	env := map[string]string{}
	for k, v := range initEnv {
		env[k] = v
	}
	initEnvMu.Unlock()
	writeHarnessState(buildHarnessState(harnessCfg, harnessGrants, env))
}

// buildHarnessState: the state for a config.json, grants and init env.
func buildHarnessState(cfgJSON []byte, grants []string, env map[string]string) harnessState {
	var cfg groupConfig
	_ = json.Unmarshal(cfgJSON, &cfg)
	if cfg.Provider == "" {
		cfg.Provider = "claudesdk" // readGroupConfig's default
	}
	st := harnessState{Provider: cfg.Provider, Model: cfg.Model, Effort: cfg.Effort,
		MCP: mcpGrantedNames(grants), Env: []string{}}
	for _, k := range harnessEnvKeys {
		if v, ok := env[k]; ok {
			st.Env = append(st.Env, k+"="+v)
		}
	}
	return st
}

func writeHarnessState(st harnessState) {
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	dir := filepath.Dir(harnessStatePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logf("harness state: %v", err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".harness.json.tmp*")
	if err != nil {
		logf("harness state: %v", err)
		return
	}
	_, werr := tmp.Write(b)
	_ = tmp.Chmod(0o644)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), harnessStatePath)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		logf("harness state: %v", werr)
	}
}

// installShellShims creates shellBinDir with one symlink per harness to this
// binary (root-owned: the shell user can use them, not replace them).
func installShellShims() {
	self, err := os.Executable()
	if err != nil {
		logf("shell shims: %v", err)
		return
	}
	if err := os.MkdirAll(shellBinDir, 0o755); err != nil {
		logf("shell shims: %v", err)
		return
	}
	_ = os.Chmod(shellBinDir, 0o755)
	for _, h := range []string{harnessClaude, harnessCodex, harnessPi} {
		p := filepath.Join(shellBinDir, h)
		_ = os.Remove(p)
		if err := os.Symlink(self, p); err != nil {
			logf("shell shim %s: %v", h, err)
		}
	}
}

// shellPATH puts shellBinDir first on path (once).
func shellPATH(path string) string {
	parts := []string{shellBinDir}
	for _, p := range strings.Split(path, ":") {
		if p != "" && p != shellBinDir {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ":")
}

// shimName reports whether argv0 names a shell harness shim.
func shimName(argv0 string) (string, bool) {
	n := filepath.Base(argv0)
	switch n {
	case harnessClaude, harnessCodex, harnessPi:
		return n, true
	}
	return "", false
}

// shimMain runs a shim and never returns.
func shimMain(name string) {
	err := runShim(name, os.Args[1:], os.Environ(), os.Stderr, syscall.Exec)
	fmt.Fprintf(os.Stderr, "koto: %v\n", err)
	os.Exit(2)
}

// errProviderMismatch: the harness does not serve the group's provider.
var errProviderMismatch = errors.New("provider mismatch")

// shimServes reports whether harness `name` can run for provider p in the
// shell: claude and codex only for their own provider (1:1), pi for every
// proxied provider it has a leg for (piShellLegs, piProviders).
func shimServes(name, p string) bool {
	if name == harnessPi {
		return piServes(p)
	}
	return providerHarness[p] == name
}

// errPiSubscription: pi in a claudesdk group whose host credential is a
// Claude subscription. Anthropic serves a subscription (OAuth) token only to
// Claude Code — it refuses any other client's request with a header-less 429
// (daemon/claude_login.go claudeCodeSystem) — and koto does not dress pi up
// as Claude Code. So pi refuses here, before a single request, instead of
// failing every one. An API-key credential has no such gate: pi stays on.
var errPiSubscription = errors.New("pi cannot use a Claude subscription; it needs an Anthropic API key, or use `claude`")

// piSubscriptionBlocked: provider claudesdk with a subscription credential,
// as the host proxy reported it (activation cred; "" = unknown, not blocked).
func piSubscriptionBlocked(provider, cred string) bool {
	return provider == "claudesdk" && cred == credSubscription
}

// shimRefusal is the message for running harness `name` in a group whose
// CURRENT provider it does not serve. It names the harness that does.
func shimRefusal(name, provider, cred string) error {
	if name == harnessPi {
		return fmt.Errorf("refusing to start pi: this group's provider is %q and pi has no wiring for its "+
			"koto proxy leg (%w)", provider, errProviderMismatch)
	}
	var serves string
	for p, h := range providerHarness {
		if h == name {
			serves = p
		}
	}
	instead := "Run `pi` instead (pi works with every proxied provider)"
	if want, ok := providerHarness[provider]; ok && want != harnessPi {
		instead = "Run `" + want + "` instead, or `pi` (pi works with every proxied provider)"
		if piSubscriptionBlocked(provider, cred) {
			instead = "Run `" + want + "` instead"
		}
	} else if !piServes(provider) {
		instead = "No shell harness serves it"
	}
	return fmt.Errorf("refusing to start %s: this group's provider is %q, so the koto proxy routes "+
		"every LLM request to that provider and %s (provider %q) cannot work here (%w). "+
		"%s, or switch the group's provider to %q (koto ctl config_set or TUI /config; the next launch picks it up)",
		name, provider, name, serves, errProviderMismatch, instead, serves)
}

// shimPlan resolves what a shim would exec: the real binary, argv, env and the
// config files to write first. Pure (no exec, no writes) for tests.
func shimPlan(name string, args, environ []string, st harnessState) (bin string, argv, env []string, w *wiring, err error) {
	if !shimServes(name, st.Provider) {
		return "", nil, nil, nil, shimRefusal(name, st.Provider, st.Cred)
	}
	if name == harnessPi && piSubscriptionBlocked(st.Provider, st.Cred) {
		return "", nil, nil, nil, errPiSubscription
	}
	w, err = wireHarness(wireInput{Provider: st.Provider, Model: st.Model, Effort: st.Effort,
		MCP: st.MCP, Env: st.Env, Shell: true, Harness: name})
	if err != nil {
		return "", nil, nil, nil, err
	}
	bin, err = realHarnessBinary(name, envValue(environ, "PATH"))
	if err != nil {
		return "", nil, nil, nil, err
	}
	env = shimBaseEnv(environ)
	env = w.applyEnv(env)
	argv = append(append([]string{name}, w.Args...), args...)
	return bin, argv, env, w, nil
}

// shimBaseEnv is the shell's environment minus what marks a TURN: a shell
// harness is not any session's turn worker (KOTO_SESSION is what the
// pre-registry interrupt matcher keyed on) and carries no turn's trace context.
// PATH keeps the shims first, so the harness's own subprocesses resolve
// `claude` / `codex` / `pi` exactly like the shell does.
func shimBaseEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "KOTO_SESSION", "KOTO_TRACEPARENT":
			continue
		case "PATH":
			kv = "PATH=" + shellPATH(v)
		}
		out = append(out, kv)
	}
	return out
}

// realHarnessBinary finds name on path, skipping the shim dir and anything
// that resolves to this binary (a shim must never exec itself).
func realHarnessBinary(name, path string) (string, error) {
	self, _ := os.Executable()
	selfReal, _ := filepath.EvalSymlinks(self)
	dirs := strings.Split(path, ":")
	// The rootfs/tools locations come last, so a stripped-down PATH still works.
	dirs = append(dirs, filepath.Join(toolsDir, "bin"), "/usr/local/bin", "/usr/bin", "/bin")
	seen := map[string]bool{}
	for _, d := range dirs {
		if d == "" || d == shellBinDir || seen[d] {
			continue
		}
		seen[d] = true
		p := filepath.Join(d, name)
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
			continue
		}
		if r, err := filepath.EvalSymlinks(p); err == nil && selfReal != "" && r == selfReal {
			continue
		}
		return p, nil
	}
	return "", fmt.Errorf("%s: the real binary is not installed in this image", name)
}

// readHarnessState loads harnessStatePath.
func readHarnessState() (harnessState, error) {
	var st harnessState
	b, err := os.ReadFile(harnessStatePath)
	if err != nil {
		return st, fmt.Errorf("no harness wiring from fc-agent yet (%v) — is this the koto shared terminal?", err)
	}
	if err := json.Unmarshal(b, &st); err != nil || st.Provider == "" {
		return st, fmt.Errorf("%s is unreadable: %v", harnessStatePath, err)
	}
	return st, nil
}

// harnessConfigDir is where a harness's wiring files go.
func harnessConfigDir(name string) string {
	switch name {
	case harnessCodex:
		return shellCodexHome
	case harnessPi:
		return shellPiAgentDir
	}
	return ""
}

// writeShimFiles writes the wiring's config files (0600) into dir, each via a
// temp file + rename so a concurrent launch never reads half a file.
func writeShimFiles(dir string, files []wireFile) error {
	if len(files) == 0 {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, f := range files {
		keep[f.Name] = true
		tmp, err := os.CreateTemp(dir, "."+f.Name+".tmp*")
		if err != nil {
			return err
		}
		_, werr := tmp.Write(f.Data)
		if cerr := tmp.Close(); werr == nil {
			werr = cerr
		}
		if werr == nil {
			werr = os.Rename(tmp.Name(), filepath.Join(dir, f.Name))
		}
		if werr != nil {
			_ = os.Remove(tmp.Name())
			return werr
		}
	}
	// Grants revoked since the last launch: the generated mcp.json goes too.
	if !keep["mcp.json"] && dir == shellPiAgentDir {
		_ = os.Remove(filepath.Join(dir, "mcp.json"))
	}
	return nil
}

// runShim is shimMain with its effects injected (tests pass a fake exec).
func runShim(name string, args, environ []string, stderr io.Writer,
	exec func(string, []string, []string) error) error {
	// The CURRENT activation (activation.go), not only fc-agent's cache: a
	// config change while the shell sat idle reaches the guest no other way.
	st, src, err := resolveHarnessState(stderr)
	if err != nil {
		return err
	}
	bin, argv, env, w, err := shimPlan(name, args, environ, st)
	if err != nil {
		return err
	}
	if err := writeShimFiles(harnessConfigDir(name), w.Files); err != nil {
		return fmt.Errorf("%s: writing its config: %v", name, err)
	}
	if name == harnessClaude {
		cwd, _ := os.Getwd()
		if err := trustClaudeShell(shellClaudeConfigDir, cwd); err != nil {
			return fmt.Errorf("claude: writing its config: %v", err)
		}
	}
	if os.Getenv("KOTO_SHIM_VERBOSE") != "" {
		// Debug aid: what runs (placeholders only — nothing secret here).
		fmt.Fprintf(stderr, "koto: %s (provider %s, model %q, activation from %s) via %s\n",
			bin, w.Provider, w.Model, src, w.BaseURL)
	}
	return exec(bin, argv, env)
}
