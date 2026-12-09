package main

// harness.go — the ONE place a harness's provider wiring is decided.
//
// A group's provider selects a harness (claudesdk → claude, openai → codex,
// minimax → pi) and that harness has to be pointed at the in-guest proxy
// bridge with a placeholder credential, the group's model and effort, and the
// MCP connections the host granted. Agent turns (turn.go, codex.go, pi.go,
// compact.go) and the interactive harnesses of the shared terminal
// (shellharness.go) both take that wiring from wireHarness, so the two can
// never drift: same provider, same base URL, same placeholder, same model,
// same MCP servers. What differs is only how each launch RENDERS it —
// a turn passes flags (`claude -p … --model`, codex `-c` overrides, a private
// pi agent dir); the shell writes the same values into the harness's own
// config ($CODEX_HOME/config.toml, $PI_CODING_AGENT_DIR/models.json) and adds
// the shell-only bits (origin header, no-OAuth apiKeyHelper, telemetry off).
//
// The low-level renderers (claudeMcpArgs, codexArgs, codexConfigArgs, piArgs,
// piMcpConfig) are unchanged: testdata/nomcp_argv.golden pins their output
// byte for byte, and harness_golden_test.go pins that turn and shell launches
// get their values from here.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Harness names: the binary a provider runs, and the shim names in the shell.
const (
	harnessClaude = "claude"
	harnessCodex  = "codex"
	harnessPi     = "pi"
)

// providerHarness maps a koto provider to the harness that serves it. A
// provider missing here (venice: a stateless sidecar, not an interactive CLI)
// has no shell harness; turns keep their own dispatch for it (runTurn).
var providerHarness = map[string]string{
	"claudesdk": harnessClaude,
	"openai":    harnessCodex,
	"minimax":   harnessPi,
}

// claudePlaceholderKey is the credential claude presents to the proxy. The
// host drops it and injects the real one (daemon/proxy.go); the real key never
// enters the guest. entrypointEnviron sets it as ANTHROPIC_API_KEY for turns.
const claudePlaceholderKey = "proxied"

// originHeader tags a proxied LLM request with where it came from. Only the
// shell harnesses send it ("shell"); the host proxy strips it before anything
// goes upstream and records it as "origin" on the usage record
// (daemon/proxy_origin.go). It is attribution, not authorization: anything in
// the guest can send it, exactly as anything in the guest can reach the proxy.
const (
	originHeader = "X-Koto-Origin"
	originShell  = "shell"
)

// wireInput is everything that decides a harness's wiring.
type wireInput struct {
	Provider string   // the group's provider (config.json)
	Model    string   // the group's model ("" = provider default)
	Effort   string   // the group's effort ("" = harness default)
	MCP      []string // MCP connection names the host granted (MsgReq mcp_servers)
	Env      []string // the init env: base URLs, placeholders, default models
	Shell    bool     // interactive launch from the shared terminal
	// Harness forces the harness ("" = providerHarness[Provider]). Only the
	// shell sets it, and only to harnessPi: `pi` serves every proxied
	// provider in the shared terminal (piShellLegs), turns keep their 1:1
	// dispatch (runTurn).
	Harness string
}

// wireFile is a config file the harness reads, relative to its config dir
// (codex: CODEX_HOME, pi: PI_CODING_AGENT_DIR).
type wireFile struct {
	Name string
	Data []byte
}

// wiring is a harness launch's provider/model/MCP configuration.
type wiring struct {
	Provider string
	Harness  string
	Model    string   // resolved model ("" only for claude: no --model, claude's default)
	Effort   string   // the group's effort, as given
	BaseURL  string   // the proxy endpoint the harness calls
	KeyEnv   string   // env var carrying the placeholder credential ("" for pi: models.json)
	Key      string   // the placeholder credential (never a real one)
	MCP      []string // validated grant names (mcpGrantedNames); nil = no MCP
	PiName   string   // pi only: pi's provider name
	Args     []string // claude: model/effort/MCP flags (turn and shell); shell: the full launch prefix
	Env      []string // KEY=VALUE the launch sets (setEnv: replaced in place, else appended)
	Unset    []string // env keys the launch removes
	Files    []wireFile
	// ConfigKV is codex's provider/model layer as TOML key=value lines — the
	// exact strings a turn passes as `-c` and the shell writes to config.toml.
	ConfigKV []string
	// MCPKV is codex's MCP layer in the same form (nil without grants).
	MCPKV []string
}

// errNoShellHarness: the provider has no interactive harness.
var errNoShellHarness = errors.New("no interactive harness")

// wireHarness returns the wiring for in.Provider's harness.
func wireHarness(in wireInput) (*wiring, error) {
	h, ok := in.Harness, in.Harness != ""
	if !ok {
		h, ok = providerHarness[in.Provider]
	}
	if !ok || (h != providerHarness[in.Provider] && !(in.Shell && h == harnessPi && piServes(in.Provider))) {
		if in.Harness != "" {
			return nil, fmt.Errorf("provider %q has no %s wiring: %w", in.Provider, in.Harness, errNoShellHarness)
		}
		return nil, fmt.Errorf("provider %q: %w", in.Provider, errNoShellHarness)
	}
	w := &wiring{Provider: in.Provider, Harness: h, Effort: in.Effort, MCP: mcpGrantedNames(in.MCP)}
	var err error
	switch h {
	case harnessClaude:
		err = w.claude(in)
	case harnessCodex:
		err = w.codex(in)
	case harnessPi:
		err = w.pi(in)
	}
	if err != nil {
		return nil, err
	}
	return w, nil
}

func (w *wiring) claude(in wireInput) error {
	w.Model = in.Model
	if w.Model == "" {
		w.Model = envValue(in.Env, "KOTO_DEFAULT_CLAUDE_MODEL")
	}
	w.BaseURL = envValue(in.Env, "ANTHROPIC_BASE_URL")
	w.KeyEnv, w.Key = "ANTHROPIC_API_KEY", claudePlaceholderKey
	var args []string
	if w.Model != "" {
		args = append(args, "--model", w.Model)
	}
	if w.Effort != "" {
		args = append(args, "--effort", w.Effort)
	}
	// MCP connections granted by the host registry (names only; the gateway
	// behind 127.0.0.1:18889 enforces the per-group tool set on every call).
	args = append(args, claudeMcpArgs(w.MCP)...)
	if !in.Shell {
		// A turn: base URL + key as env (both already in the turn env, so
		// setEnv leaves it byte-identical), flags appended by runClaude.
		w.Args = args
		if w.BaseURL != "" {
			w.Env = append(w.Env, "ANTHROPIC_BASE_URL="+w.BaseURL)
		}
		w.Env = append(w.Env, w.KeyEnv+"="+w.Key)
		return nil
	}
	if w.BaseURL == "" {
		return errors.New("ANTHROPIC_BASE_URL not set — the guest was not initialised by the host")
	}
	// Interactive claude: no ANTHROPIC_API_KEY (claude would ask whether to
	// trust a custom key) — the same placeholder comes from apiKeyHelper, a
	// settings source that skips both that question and the OAuth login.
	settings, _ := json.Marshal(map[string]any{"apiKeyHelper": "echo " + w.Key})
	w.Args = append([]string{"--settings", string(settings)}, args...)
	w.Unset = []string{w.KeyEnv, "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "KOTO_TRACEPARENT"}
	w.Env = []string{
		"ANTHROPIC_BASE_URL=" + w.BaseURL,
		// The proxy endpoint allowlist refuses everything but the model API
		// (403 llmRefuse), so these only stop claude from trying.
		"DISABLE_TELEMETRY=1",
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_ERROR_REPORTING=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		// Replaces (not merges) whatever the shell inherited: a traceparent
		// left there by a turn that started the tmux server is stale.
		"ANTHROPIC_CUSTOM_HEADERS=" + originHeader + ": " + originShell,
		// The shell's own config dir (like codex's CODEX_HOME): its
		// .claude.json pre-accepts workspace trust (claudetrust.go), so an
		// interactive `claude` opens straight at the prompt.
		"CLAUDE_CONFIG_DIR=" + shellClaudeConfigDir,
	}
	return nil
}

func (w *wiring) codex(in wireInput) error {
	w.BaseURL = envValue(in.Env, "KOTO_OPENAI_BASE_URL")
	w.KeyEnv, w.Key = "KOTO_OPENAI_API_KEY", envValue(in.Env, "KOTO_OPENAI_API_KEY")
	if w.BaseURL == "" || w.Key == "" {
		return errors.New("KOTO_OPENAI_BASE_URL / KOTO_OPENAI_API_KEY not set — host too old for provider openai?")
	}
	w.Model = codexModel(groupConfig{Model: in.Model}, in.Env)
	w.ConfigKV = codexConfigKVs(w.BaseURL, w.Model, w.Effort)
	w.MCPKV = codexMcpKVs(w.MCP)
	if !in.Shell {
		w.Env = []string{"CODEX_HOME=" + codexHome}
		return nil
	}
	// The shell's CODEX_HOME is its own: the shell-only origin header must
	// never reach a turn, and a turn without MCP grants does read
	// $CODEX_HOME/config.toml (the -c layer only overrides it).
	w.Env = []string{"CODEX_HOME=" + shellCodexHome, w.KeyEnv + "=" + w.Key}
	var b strings.Builder
	b.WriteString("# Generated by koto (fc-agent) on every `codex` launch from the shared\n" +
		"# terminal — edits are overwritten. Same provider/model/MCP layer as the\n" +
		"# group's turns; the credential is a placeholder the host proxy replaces.\n")
	for _, kv := range append(append(append([]string(nil), w.ConfigKV...), w.MCPKV...),
		"model_providers."+codexProviderID+".http_headers={ "+tomlString(originHeader)+" = "+tomlString(originShell)+" }") {
		k, v, _ := strings.Cut(kv, "=")
		b.WriteString(k + " = " + v + "\n")
	}
	w.Files = []wireFile{{Name: "config.toml", Data: []byte(b.String())}}
	return nil
}

// piShellLeg is how `pi` in the shared terminal reaches one provider's proxy
// leg when that provider's own harness is not pi. Every value comes from the
// guest init env (daemon/fc.go fcGuestInitEnv: base URLs and placeholders
// only); nothing here names a real endpoint or holds a real credential.
type piShellLeg struct {
	piName     string // pi provider id
	builtin    bool   // pi ships this provider: override baseUrl/apiKey/headers only, keep its model catalog
	api        string // pi api type, custom providers only
	baseEnv    string // init-env key with the proxy base URL
	baseSuffix string // appended to it
	keyEnv     string // init-env key with the placeholder ("" = claudePlaceholderKey)
	modelEnv   string // init-env key with the host default model
	compat     map[string]any
}

// piShellLegs: the proxied providers `pi` serves in the shell besides its
// own (minimax, the rootfs template turns use). Each matches the daemon's
// endpoint allowlist for that leg (daemon/proxy.go llmRoutesFor):
//
//   - claudesdk: pi's built-in anthropic provider (anthropic-messages) posts
//     <base>/v1/messages, sending the placeholder as x-api-key.
//   - openai: pi's built-in openai provider (openai-responses) posts
//     <base>/v1/responses with the placeholder as its bearer, as codex does.
//   - venice: no built-in, so a custom openai-completions provider posting
//     <base>/v1/chat/completions, the route llmRoutesVenice admits for pi.
//     Compat is conservative (no store, no developer role, max_tokens): the
//     defaults are only right for api.openai.com.
//
// The proxy drops every placeholder and injects the host credential.
var piShellLegs = map[string]piShellLeg{
	"claudesdk": {piName: "anthropic", builtin: true, baseEnv: "ANTHROPIC_BASE_URL",
		modelEnv: "KOTO_DEFAULT_CLAUDE_MODEL"},
	"openai": {piName: "openai", builtin: true, baseEnv: "KOTO_OPENAI_BASE_URL",
		keyEnv: "KOTO_OPENAI_API_KEY", modelEnv: "KOTO_DEFAULT_OPENAI_MODEL"},
	"venice": {piName: "venice", api: "openai-completions", baseEnv: "ANTHROPIC_BASE_URL", baseSuffix: "/v1",
		modelEnv: "KOTO_DEFAULT_VENICE_MODEL",
		compat:   map[string]any{"supportsStore": false, "supportsDeveloperRole": false, "maxTokensField": "max_tokens"}},
}

// piServes reports whether `pi` in the shell can serve provider p.
func piServes(p string) bool {
	_, leg := piShellLegs[p]
	_, own := piProviders[p]
	return leg || own
}

// piLeg renders pi's models.json for a provider in piShellLegs (shell only).
func (w *wiring) piLeg(in wireInput, leg piShellLeg) ([]byte, error) {
	w.PiName = leg.piName
	w.Model = in.Model
	if w.Model == "" {
		w.Model = envValue(in.Env, leg.modelEnv)
	}
	if in.Provider == "openai" {
		w.Model = codexModel(groupConfig{Model: in.Model}, in.Env) // same model codex would run
	}
	base := envValue(in.Env, leg.baseEnv)
	if base == "" {
		return nil, fmt.Errorf("pi: %s not set — the guest was not initialised by the host", leg.baseEnv)
	}
	w.BaseURL = strings.TrimRight(base, "/") + leg.baseSuffix
	w.Key = claudePlaceholderKey
	if leg.keyEnv != "" {
		if w.Key = envValue(in.Env, leg.keyEnv); w.Key == "" {
			return nil, fmt.Errorf("pi: %s not set — host too old for provider %s?", leg.keyEnv, in.Provider)
		}
	}
	if strings.ContainsAny(w.Key, "$!") {
		// pi resolves a leading ! as a command and $ as env interpolation.
		return nil, fmt.Errorf("pi: placeholder credential for %s is not a literal", in.Provider)
	}
	p := map[string]any{"baseUrl": w.BaseURL, "apiKey": w.Key,
		"headers": map[string]any{originHeader: originShell}}
	if !leg.builtin {
		p["api"] = leg.api
		if leg.compat != nil {
			p["compat"] = leg.compat
		}
		if w.Model == "" {
			return nil, fmt.Errorf("pi: no model for provider %s (set one with config_set model)", in.Provider)
		}
		p["models"] = []map[string]any{{"id": w.Model}}
	}
	b, err := json.MarshalIndent(map[string]any{"providers": map[string]any{leg.piName: p}}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (w *wiring) pi(in wireInput) error {
	if leg, ok := piShellLegs[in.Provider]; ok && in.Shell {
		mj, err := w.piLeg(in, leg)
		if err != nil {
			return err
		}
		w.Files = []wireFile{{Name: "models.json", Data: mj}}
		w.piShellLaunch()
		return nil
	}
	pp, ok := piProviders[in.Provider]
	if !ok {
		return fmt.Errorf("pi: provider %q has no pi mapping", in.Provider)
	}
	w.PiName = pp.piName
	w.Model = in.Model
	if w.Model == "" {
		w.Model = envValue(in.Env, pp.defaultModelEnv)
	}
	tmpl, err := os.ReadFile(piTemplatePath(in.Provider))
	if err != nil {
		return fmt.Errorf("pi template: %w", err)
	}
	var models struct {
		Providers map[string]map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(tmpl, &models); err != nil {
		return fmt.Errorf("pi template models.%s.json is not valid JSON", in.Provider)
	}
	p := models.Providers[pp.piName]
	w.BaseURL, _ = p["baseUrl"].(string)
	w.Key, _ = p["apiKey"].(string)
	if !in.Shell {
		// A turn: the template verbatim, as runPi always wrote it.
		w.Files = []wireFile{{Name: "models.json", Data: tmpl}}
	} else {
		if p == nil {
			return fmt.Errorf("pi template models.%s.json has no provider %q", in.Provider, pp.piName)
		}
		// Template headers kept, origin added; every other top-level key of
		// the template survives the rewrite.
		hdrs, _ := p["headers"].(map[string]any)
		if hdrs == nil {
			hdrs = map[string]any{}
		}
		hdrs[originHeader] = originShell
		p["headers"] = hdrs
		var top map[string]any
		if err := json.Unmarshal(tmpl, &top); err != nil {
			return fmt.Errorf("pi template models.%s.json is not valid JSON", in.Provider)
		}
		top["providers"] = models.Providers
		b, err := json.MarshalIndent(top, "", "  ")
		if err != nil {
			return err
		}
		w.Files = []wireFile{{Name: "models.json", Data: append(b, '\n')}}
	}
	if !in.Shell {
		if mj := piMcpConfig(w.MCP); mj != nil {
			w.Files = append(w.Files, wireFile{Name: "mcp.json", Data: mj})
		}
		return nil
	}
	w.piShellLaunch()
	return nil
}

// piShellLaunch adds the MCP config and the shell launch (env, argv prefix)
// to a pi wiring whose models.json is already in w.Files.
func (w *wiring) piShellLaunch() {
	mj := piMcpConfig(w.MCP)
	if mj != nil {
		w.Files = append(w.Files, wireFile{Name: "mcp.json", Data: mj})
	}
	w.Env = []string{"PI_CODING_AGENT_DIR=" + shellPiAgentDir,
		// Same fixed rootfs policy entrypointEnviron gives turns.
		"PI_OFFLINE=1", "PI_TELEMETRY=0", "PI_SKIP_VERSION_CHECK=1"}
	w.Args = []string{"--provider", w.PiName}
	if w.Model != "" {
		w.Args = append(w.Args, "--model", w.Model)
	}
	if piThinking[w.Effort] {
		w.Args = append(w.Args, "--thinking", w.Effort)
	}
	if mj != nil {
		w.Args = append(w.Args, "-e", "builtin:mcp")
	}
}

// file returns the named config file's bytes (nil when absent).
func (w *wiring) file(name string) []byte {
	for _, f := range w.Files {
		if f.Name == name {
			return f.Data
		}
	}
	return nil
}

// applyEnv returns env with w.Unset removed and w.Env set: a key already
// present is replaced IN PLACE (so a turn env that already carries the value
// is byte-identical), a new one is appended.
func (w *wiring) applyEnv(env []string) []string {
	out := make([]string, 0, len(env)+len(w.Env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, u := range w.Unset {
			if k == u {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return setEnv(out, w.Env...)
}

// setEnv sets each KEY=VALUE in env: replaces every existing entry of KEY in
// place (the first keeps its position, later duplicates are dropped), appends
// when absent.
func setEnv(env []string, kvs ...string) []string {
	for _, kv := range kvs {
		k, _, _ := strings.Cut(kv, "=")
		if last, ok := lastEnv(env, k); ok && last == kv {
			continue // already in effect (execve: last wins): leave env untouched
		}
		found := false
		out := env[:0:0]
		for _, e := range env {
			if ek, _, _ := strings.Cut(e, "="); ek == k {
				if !found {
					out = append(out, kv)
					found = true
				}
				continue
			}
			out = append(out, e)
		}
		if !found {
			out = append(out, kv)
		}
		env = out
	}
	return env
}

// lastEnv returns the last KEY=… entry of env (the one execve applies).
func lastEnv(env []string, key string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if k, _, _ := strings.Cut(env[i], "="); k == key {
			return env[i], true
		}
	}
	return "", false
}
