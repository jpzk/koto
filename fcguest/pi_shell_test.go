package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// piShellCase: what `pi` in the shared terminal must be wired to for one
// provider. Base URLs are the in-guest proxy (harnessTestEnv mirrors
// daemon/fc.go fcGuestInitEnv); keys are the placeholders the proxy drops.
type piShellCase struct {
	provider, model                 string
	piName, baseURL, api, key, want string // want: resolved model
	builtin                         bool
}

var piShellCases = []piShellCase{
	{"claudesdk", "", "anthropic", "http://127.0.0.1:18888", "", "proxied", "claude-default", true},
	{"claudesdk", "claude-x", "anthropic", "http://127.0.0.1:18888", "", "proxied", "claude-x", true},
	{"openai", "", "openai", "http://127.0.0.1:18888/v1", "", "koto-proxied", "gpt-default", true},
	{"openai", "gpt-y", "openai", "http://127.0.0.1:18888/v1", "", "koto-proxied", "gpt-y", true},
	{"venice", "", "venice", "http://127.0.0.1:18888/v1", "openai-completions", "proxied", "venice-default", false},
	{"venice", "kimi-z", "venice", "http://127.0.0.1:18888/v1", "openai-completions", "proxied", "kimi-z", false},
	{"minimax", "", "minimax", "http://127.0.0.1:18888/anthropic", "", "proxied", "MiniMax-M3", true},
}

type piModelsJSON struct {
	Providers map[string]struct {
		BaseURL string            `json:"baseUrl"`
		APIKey  string            `json:"apiKey"`
		API     string            `json:"api"`
		Headers map[string]string `json:"headers"`
		Models  []struct {
			ID string `json:"id"`
		} `json:"models"`
	} `json:"providers"`
}

// pi in the shell is never refused for a proxied provider: per provider the
// launch names pi's provider, the group's model, and a models.json pointing at
// that provider's proxy leg with the placeholder key, the right pi api type and
// the X-Koto-Origin: shell header. The whole table is also pinned byte for
// byte in testdata/pi_shell_wiring.golden.
func TestPiShellWiringPerProvider(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	var golden strings.Builder
	golden.WriteString("# pi in the shared terminal, per proxied provider (shimPlan pi): argv prefix + models.json\n")
	for _, c := range piShellCases {
		name := c.provider + "/" + c.model
		st := buildHarnessState([]byte(`{"provider":"`+c.provider+`","model":"`+c.model+`"}`), nil, harnessTestEnv)
		_, argv, _, w, err := shimPlan(harnessPi, nil, env, st)
		if err != nil {
			t.Fatalf("%s: pi refused: %v", name, err)
		}
		if w.Harness != harnessPi || w.PiName != c.piName || w.Model != c.want {
			t.Fatalf("%s: wiring %+v", name, w)
		}
		if argAfter(argv, "--provider") != c.piName || argAfter(argv, "--model") != c.want {
			t.Fatalf("%s: argv %q", name, argv)
		}
		mj := w.file("models.json")
		var m piModelsJSON
		if err := json.Unmarshal(mj, &m); err != nil {
			t.Fatalf("%s: models.json: %v\n%s", name, err, mj)
		}
		if len(m.Providers) != 1 {
			t.Fatalf("%s: providers %v", name, m.Providers)
		}
		p, ok := m.Providers[c.piName]
		if !ok {
			t.Fatalf("%s: models.json has no provider %q:\n%s", name, c.piName, mj)
		}
		if p.BaseURL != c.baseURL || p.API != c.api || p.APIKey != c.key {
			t.Fatalf("%s: provider %+v, want base %s api %q key %s", name, p, c.baseURL, c.api, c.key)
		}
		if p.Headers[originHeader] != originShell {
			t.Fatalf("%s: no origin header: %v", name, p.Headers)
		}
		// Built-in providers keep pi's catalog (no models list); a custom one
		// lists exactly the group's model.
		if c.builtin != (len(p.Models) == 0) || (!c.builtin && p.Models[0].ID != c.want) {
			t.Fatalf("%s: models %+v", name, p.Models)
		}
		// Never a real credential, never pi's command/env interpolation.
		if strings.Contains(string(mj), "sk-") || strings.ContainsAny(p.APIKey, "$!") || len(p.APIKey) > 16 {
			t.Fatalf("%s: key %q is not a placeholder", name, p.APIKey)
		}
		fmt.Fprintf(&golden, "%s\t%s\n%s", name, strings.Join(argv, " "), mj)
	}
	got := golden.String()
	if *updateHarnessGolden {
		if err := os.WriteFile("testdata/pi_shell_wiring.golden", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/pi_shell_wiring.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("pi shell wiring differs from testdata/pi_shell_wiring.golden:\n%s", got)
	}
}

// Turns keep their dispatch: forcing pi is a shell-only privilege, so a
// turn-side wireHarness for claudesdk/openai/venice never yields pi.
func TestPiShellLegIsShellOnly(t *testing.T) {
	usePiTemplates(t)
	for _, p := range []string{"claudesdk", "openai", "venice"} {
		_, err := wireHarness(wireInput{Provider: p, Env: harnessEnvList(), Harness: harnessPi})
		if !errors.Is(err, errNoShellHarness) {
			t.Fatalf("%s turn forced to pi: err %v", p, err)
		}
	}
	// And a provider no leg serves is refused with a reason, not launched.
	_, _, _, _, err := shimPlan(harnessPi, nil, []string{"PATH=/nonexistent"}, testState("bogus", nil))
	if !errors.Is(err, errProviderMismatch) || !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("pi for an unknown provider: %v", err)
	}
}

// pi follows the live activation like claude/codex: claudesdk → openai
// written on the host AFTER harness.json, the next `pi` launch talks to the
// openai leg with the new model, and `claude` is refused pointing at codex
// and pi.
func TestShimPiFollowsProviderChangeClaudesdkToOpenai(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	host := startFakeHost(t, `{"provider":"claudesdk","model":"claude-old"}`)
	writeHarnessState(buildHarnessState([]byte(`{"provider":"claudesdk","model":"claude-old"}`), nil, harnessTestEnv))
	readModels := func() piModelsJSON {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(shellPiAgentDir, "models.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m piModelsJSON
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	var c execCall
	if err := runShim(harnessPi, nil, env, io.Discard, recordExec(&c)); err != nil {
		t.Fatalf("pi before the change: %v", err)
	}
	if argAfter(c.argv, "--provider") != "anthropic" || argAfter(c.argv, "--model") != "claude-old" {
		t.Fatalf("pi before the change: argv %q", c.argv)
	}
	if _, ok := readModels().Providers["anthropic"]; !ok {
		t.Fatal("pi before the change: models.json not on the anthropic leg")
	}

	host.setConfig(`{"provider":"openai","model":"gpt-new","effort":"high"}`)
	if st, _ := readHarnessState(); st.Provider != "claudesdk" {
		t.Fatalf("precondition: harness.json should still be stale, has %q", st.Provider)
	}

	c = execCall{}
	if err := runShim(harnessPi, nil, env, io.Discard, recordExec(&c)); err != nil {
		t.Fatalf("pi after switch to openai: %v", err)
	}
	if c.bin != filepath.Join(bin, "pi") || argAfter(c.argv, "--provider") != "openai" ||
		argAfter(c.argv, "--model") != "gpt-new" || argAfter(c.argv, "--thinking") != "high" {
		t.Fatalf("pi after switch: exec %+v", c)
	}
	m := readModels()
	p, ok := m.Providers["openai"]
	if !ok || len(m.Providers) != 1 || p.BaseURL != "http://127.0.0.1:18888/v1" || p.APIKey != "koto-proxied" {
		t.Fatalf("pi models.json after switch: %+v", m)
	}

	c = execCall{}
	err := runShim(harnessClaude, nil, env, io.Discard, recordExec(&c))
	if c.called || !errors.Is(err, errProviderMismatch) {
		t.Fatalf("claude after switch: exec=%v err=%v", c.called, err)
	}
	if msg := err.Error(); !strings.Contains(msg, "Run `codex` instead") || !strings.Contains(msg, "`pi`") {
		t.Fatalf("refusal must name codex and pi: %q", msg)
	}
}
