package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"koto-protocol/pb"
)

var updateHarnessGolden = flag.Bool("update-harness-golden", false, "rewrite testdata/harness_wiring.golden")

// harnessTestEnv is the init env the daemon pushes (daemon/fc.go
// fcGuestInitEnv), with fixed default models.
var harnessTestEnv = map[string]string{
	"KOTO_DEFAULT_CLAUDE_MODEL":  "claude-default",
	"KOTO_DEFAULT_VENICE_MODEL":  "venice-default",
	"KOTO_DEFAULT_OPENAI_MODEL":  "gpt-default",
	"KOTO_DEFAULT_MINIMAX_MODEL": "MiniMax-M3",
	"ANTHROPIC_BASE_URL":         "http://127.0.0.1:18888",
	"KOTO_OPENAI_BASE_URL":       "http://127.0.0.1:18888/v1",
	"KOTO_OPENAI_API_KEY":        "koto-proxied",
}

func harnessEnvList() []string {
	var out []string
	for k, v := range harnessTestEnv {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

func usePiTemplates(t *testing.T) {
	t.Helper()
	prev := piTemplateDir
	piTemplateDir = "pi"
	t.Cleanup(func() { piTemplateDir = prev })
}

type harnessCase struct {
	name, provider, model, effort string
	mcp                           []string
}

var harnessCases = []harnessCase{
	{"claude", "claudesdk", "", "", nil},
	{"claude-model-mcp", "claudesdk", "claude-x", "high", []string{"docs", "git-hub"}},
	{"codex", "openai", "", "", nil},
	{"codex-model-mcp", "openai", "gpt-y", "high", []string{"docs", "git-hub"}},
	{"pi", "minimax", "", "", nil},
	{"pi-model-mcp", "minimax", "MiniMax-M2.7", "high", []string{"docs", "git-hub"}},
}

func wireBoth(t *testing.T, c harnessCase) (turn, shell *wiring) {
	t.Helper()
	in := wireInput{Provider: c.provider, Model: c.model, Effort: c.effort, MCP: c.mcp, Env: harnessEnvList()}
	turn, err := wireHarness(in)
	if err != nil {
		t.Fatalf("%s turn: %v", c.name, err)
	}
	in.Shell = true
	shell, err = wireHarness(in)
	if err != nil {
		t.Fatalf("%s shell: %v", c.name, err)
	}
	return turn, shell
}

// The shell's wiring is pinned byte for byte (argv prefix, env, generated
// config files); regenerate with -update-harness-golden after an intended
// change, and review the diff.
func TestShellWiringGolden(t *testing.T) {
	usePiTemplates(t)
	var b strings.Builder
	b.WriteString("# shell-harness wiring (wireHarness Shell=true) per provider; turn values are pinned by TestTurnAndShellWiringSameSource.\n")
	for _, c := range harnessCases {
		_, sh := wireBoth(t, c)
		files := map[string]string{}
		for _, f := range sh.Files {
			files[f.Name] = string(f.Data)
		}
		js, _ := json.Marshal(map[string]any{"args": sh.Args, "env": sh.Env, "unset": sh.Unset, "files": files})
		fmt.Fprintf(&b, "%s\t%s\n", c.name, js)
	}
	got := b.String()
	if *updateHarnessGolden {
		if err := os.WriteFile("testdata/harness_wiring.golden", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/harness_wiring.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("shell wiring differs from testdata/harness_wiring.golden:\n%s", got)
	}
}

// Turn and shell wiring come from the same function: identical provider,
// harness, base URL, placeholder credential, model, effort and MCP servers —
// and each launch's rendered config carries exactly those values.
func TestTurnAndShellWiringSameSource(t *testing.T) {
	usePiTemplates(t)
	for _, c := range harnessCases {
		turn, sh := wireBoth(t, c)
		if turn.Provider != sh.Provider || turn.Harness != sh.Harness || turn.BaseURL != sh.BaseURL ||
			turn.Key != sh.Key || turn.Model != sh.Model || turn.Effort != sh.Effort ||
			!slices.Equal(turn.MCP, sh.MCP) || turn.PiName != sh.PiName {
			t.Fatalf("%s: turn %+v\nshell %+v", c.name, turn, sh)
		}
		if turn.BaseURL == "" || turn.Key == "" {
			t.Fatalf("%s: no base URL / placeholder: %+v", c.name, turn)
		}
		if strings.Contains(turn.Key, "sk-") || len(turn.Key) > 16 {
			t.Fatalf("%s: credential %q does not look like a placeholder", c.name, turn.Key)
		}
		if c.mcp != nil && !slices.Equal(sh.MCP, []string{"docs", "git-hub"}) {
			t.Fatalf("%s: MCP %q", c.name, sh.MCP)
		}
		switch turn.Harness {
		case harnessClaude:
			// Turn flags are the shell's minus the --settings pair (the
			// shell's apiKeyHelper replacing the turn's ANTHROPIC_API_KEY).
			if len(sh.Args) < 2 || sh.Args[0] != "--settings" || !slices.Equal(sh.Args[2:], turn.Args) {
				t.Fatalf("%s: turn args %q vs shell %q", c.name, turn.Args, sh.Args)
			}
			var s map[string]string
			if err := json.Unmarshal([]byte(sh.Args[1]), &s); err != nil || s["apiKeyHelper"] != "echo "+turn.Key {
				t.Fatalf("%s: settings %q", c.name, sh.Args[1])
			}
			if envValue(sh.Env, "ANTHROPIC_BASE_URL") != envValue(turn.Env, "ANTHROPIC_BASE_URL") ||
				envValue(turn.Env, "ANTHROPIC_API_KEY") != claudePlaceholderKey {
				t.Fatalf("%s: env turn %q shell %q", c.name, turn.Env, sh.Env)
			}
			if c.mcp != nil && !slices.Equal(turn.Args[len(turn.Args)-3:], claudeMcpArgs(c.mcp)) {
				t.Fatalf("%s: MCP flags %q", c.name, turn.Args)
			}
		case harnessCodex:
			// The turn's -c layer and the shell's config.toml are the same
			// key=value lines.
			argv := codexArgs(turn.BaseURL, turn.Model, turn.Effort, "", "", turn.MCP)
			var cs []string
			for i := 0; i+1 < len(argv); i++ {
				if argv[i] == "-c" {
					cs = append(cs, argv[i+1])
				}
			}
			want := append(append([]string(nil), turn.ConfigKV...), turn.MCPKV...)
			if !slices.Equal(cs, want) {
				t.Fatalf("%s: turn -c %q\nwant %q", c.name, cs, want)
			}
			var lines []string
			for _, l := range strings.Split(string(sh.file("config.toml")), "\n") {
				if l != "" && !strings.HasPrefix(l, "#") {
					lines = append(lines, l)
				}
			}
			if len(lines) != len(want)+1 {
				t.Fatalf("%s: config.toml %q", c.name, lines)
			}
			for i, kv := range want {
				k, v, _ := strings.Cut(kv, "=")
				if lines[i] != k+" = "+v {
					t.Fatalf("%s: config.toml line %d %q, want %q", c.name, i, lines[i], k+" = "+v)
				}
			}
			if !strings.HasPrefix(lines[len(want)], "model_providers.koto.http_headers=") &&
				!strings.HasPrefix(lines[len(want)], "model_providers.koto.http_headers = ") {
				t.Fatalf("%s: origin header line %q", c.name, lines[len(want)])
			}
			if envValue(sh.Env, "KOTO_OPENAI_API_KEY") != turn.Key || envValue(sh.Env, "CODEX_HOME") == envValue(turn.Env, "CODEX_HOME") {
				t.Fatalf("%s: env turn %q shell %q", c.name, turn.Env, sh.Env)
			}
		case harnessPi:
			if string(turn.file("mcp.json")) != string(sh.file("mcp.json")) {
				t.Fatalf("%s: mcp.json differs", c.name)
			}
			if (turn.file("mcp.json") != nil) != (c.mcp != nil) {
				t.Fatalf("%s: mcp.json present=%v", c.name, turn.file("mcp.json") != nil)
			}
			pick := func(b []byte) map[string]any {
				var m struct {
					Providers map[string]map[string]any `json:"providers"`
				}
				if err := json.Unmarshal(b, &m); err != nil {
					t.Fatal(err)
				}
				return m.Providers[turn.PiName]
			}
			tp, sp := pick(turn.file("models.json")), pick(sh.file("models.json"))
			if tp["baseUrl"] != sp["baseUrl"] || tp["apiKey"] != sp["apiKey"] || tp["baseUrl"] != turn.BaseURL {
				t.Fatalf("%s: models.json turn %v shell %v", c.name, tp, sp)
			}
			argv := piArgs(turn.PiName, turn.Model, turn.Effort, "/s", "", "", turn.file("mcp.json") != nil)
			for i := 0; i+1 < len(sh.Args); i += 2 {
				if sh.Args[i] == "-e" {
					if !slices.Contains(argv, "builtin:mcp") {
						t.Fatalf("%s: shell loads MCP, turn does not", c.name)
					}
					continue
				}
				if argAfter(argv, sh.Args[i]) != sh.Args[i+1] {
					t.Fatalf("%s: shell %s=%q, turn argv %q", c.name, sh.Args[i], sh.Args[i+1], argv)
				}
			}
		}
	}
}

// The turn path really launches with the wiring: runClaude's argv ends with
// wireHarness's flags, and the turn env (initEnv + entrypointEnviron) already
// carries every variable of the wiring — so the turn env is untouched.
func TestClaudeTurnArgvAndEnvFromWiring(t *testing.T) {
	prev := startClaudeWorker
	t.Cleanup(func() { startClaudeWorker = prev })
	env := entrypointEnviron(harnessTestEnv)
	for _, c := range harnessCases[:2] {
		var argv, gotEnv []string
		startClaudeWorker = func(_ string, args, e []string, _ io.Reader) (*worker, error) {
			argv, gotEnv = args, e
			return nil, os.ErrClosed
		}
		runClaude(&turnConn{c: &strings.Builder{}}, &pb.MsgReq{Msg: []byte("hi"), McpServers: c.mcp},
			groupConfig{Provider: c.provider, Model: c.model, Effort: c.effort}, t.TempDir()+"/d.id", false, env)
		turn, _ := wireBoth(t, c)
		if len(argv) < len(turn.Args) || !slices.Equal(argv[len(argv)-len(turn.Args):], turn.Args) {
			t.Fatalf("%s: turn argv %q does not end with the wiring %q", c.name, argv, turn.Args)
		}
		if !slices.Equal(gotEnv, env) {
			t.Fatalf("%s: turn env changed", c.name)
		}
		for _, kv := range turn.Env {
			if !slices.Contains(env, kv) {
				t.Fatalf("%s: turn env lacks the wiring's %q", c.name, kv)
			}
		}
	}
}
