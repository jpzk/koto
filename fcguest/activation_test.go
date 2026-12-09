package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// deadAddr is a loopback address nothing listens on.
func deadAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	l.Close()
	return a
}

// fakeHost stands in for the group's proxy (daemon/proxy_harness.go): it
// answers activationPath from a host-side config.json that the test rewrites
// the way config_set / TUI /config do — without telling the guest. A real
// net/http server, so the shim's HTTP/1.0 client is exercised end to end.
type fakeHost struct {
	mu     sync.Mutex
	config string // the host's config.json
	status int    // non-zero: answer this instead (an older daemon refuses)
	hits   int
}

func (f *fakeHost) setConfig(c string) { f.mu.Lock(); f.config = c; f.mu.Unlock() }

func startFakeHost(t *testing.T, config string) *fakeHost {
	t.Helper()
	f := &fakeHost{config: config}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits++
		if f.status != 0 {
			http.Error(w, "koto proxy: path not allowed", f.status)
			return
		}
		if r.URL.Path != activationPath || r.Method != http.MethodGet {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
			return
		}
		var c harnessActivation
		_ = json.Unmarshal([]byte(f.config), &c)
		if c.Provider == "" {
			c.Provider = "claudesdk"
		}
		_ = json.NewEncoder(w).Encode(c)
	}))
	t.Cleanup(srv.Close)
	activationAddr = strings.TrimPrefix(srv.URL, "http://")
	return f
}

type execCall struct {
	bin       string
	argv, env []string
	called    bool
}

func recordExec(c *execCall) func(string, []string, []string) error {
	return func(b string, a, e []string) error { *c = execCall{b, a, e, true}; return nil }
}

// The operator switches the group claudesdk → openai (the codex harness's
// provider) AFTER fc-agent wrote harness.json (no turn, no re-attach since). The next shim launch must wire
// the NEW provider and model, and `claude` — fine a moment ago — is now
// refused with a message that names the harness serving openai: codex.
func TestShimFollowsProviderChangeClaudesdkToCodex(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	host := startFakeHost(t, `{"provider":"claudesdk","model":"claude-old"}`)
	writeHarnessState(buildHarnessState([]byte(`{"provider":"claudesdk","model":"claude-old"}`), nil, harnessTestEnv))
	var c execCall
	if err := runShim(harnessClaude, nil, env, io.Discard, recordExec(&c)); err != nil {
		t.Fatalf("claude before the change: %v", err)
	}
	if argAfter(c.argv, "--model") != "claude-old" {
		t.Fatalf("claude before the change: argv %q", c.argv)
	}

	// config_set provider=openai model=gpt-new: the host's config.json
	// changes; harness.json in the guest does not.
	host.setConfig(`{"provider":"openai","model":"gpt-new","effort":"high"}`)
	if st, _ := readHarnessState(); st.Provider != "claudesdk" {
		t.Fatalf("precondition: harness.json should still be stale, has %q", st.Provider)
	}

	c = execCall{}
	err := runShim(harnessClaude, nil, env, io.Discard, recordExec(&c))
	if c.called || !errors.Is(err, errProviderMismatch) {
		t.Fatalf("claude after switch to openai: exec=%v err=%v, want refusal", c.called, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, `provider is "openai"`) || !strings.Contains(msg, "Run `codex` instead") {
		t.Fatalf("refusal must name the current provider and codex: %q", msg)
	}

	c = execCall{}
	if err := runShim(harnessCodex, nil, env, io.Discard, recordExec(&c)); err != nil {
		t.Fatalf("codex after switch to openai: %v", err)
	}
	if c.bin != filepath.Join(bin, "codex") {
		t.Fatalf("codex exec %+v", c)
	}
	toml, err := os.ReadFile(filepath.Join(shellCodexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`model = "gpt-new"`, `model_reasoning_effort = "high"`} {
		if !strings.Contains(string(toml), want) {
			t.Fatalf("codex config.toml lacks %q (new activation):\n%s", want, toml)
		}
	}
	if strings.Contains(string(toml), "claude-old") {
		t.Fatalf("stale model in codex config:\n%s", toml)
	}
}

// A model (and effort) change within one provider is picked up the same way.
func TestShimFollowsModelChangeSameProvider(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	host := startFakeHost(t, `{"provider":"claudesdk","model":"claude-a"}`)
	writeHarnessState(buildHarnessState([]byte(`{"provider":"claudesdk","model":"claude-a"}`), nil, harnessTestEnv))

	host.setConfig(`{"provider":"claudesdk","model":"claude-b","effort":"max"}`)
	var c execCall
	if err := runShim(harnessClaude, []string{"-p", "hi"}, env, io.Discard, recordExec(&c)); err != nil {
		t.Fatal(err)
	}
	if got := argAfter(c.argv, "--model"); got != "claude-b" {
		t.Fatalf("model %q, want the new claude-b (argv %q)", got, c.argv)
	}
	if got := argAfter(c.argv, "--effort"); got != "max" {
		t.Fatalf("effort %q, want max (argv %q)", got, c.argv)
	}
	if !slices.Equal(c.argv[len(c.argv)-2:], []string{"-p", "hi"}) {
		t.Fatalf("user args lost: %q", c.argv)
	}

	// Model unset again → the provider default, not the last explicit one.
	host.setConfig(`{"provider":"claudesdk"}`)
	if err := runShim(harnessClaude, nil, env, io.Discard, recordExec(&c)); err != nil {
		t.Fatal(err)
	}
	if got := argAfter(c.argv, "--model"); got != "claude-default" {
		t.Fatalf("model %q, want the provider default", got)
	}
	if slices.Contains(c.argv, "--effort") {
		t.Fatalf("stale effort: %q", c.argv)
	}
}

// A daemon without the endpoint (or no proxy at all): the shim falls back to
// fc-agent's cache and says so on stderr instead of failing to start.
func TestShimActivationFallsBackToCache(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	writeHarnessState(buildHarnessState([]byte(`{"provider":"openai","model":"gpt-cached"}`), nil, harnessTestEnv))
	for _, name := range []string{"no listener", "older daemon (403)"} {
		if name != "no listener" {
			host := startFakeHost(t, `{"provider":"claudesdk"}`)
			host.status = http.StatusForbidden
		}
		var c execCall
		var stderr strings.Builder
		if err := runShim(harnessCodex, nil, env, &stderr, recordExec(&c)); err != nil || !c.called {
			t.Fatalf("%s: err %v exec %v", name, err, c.called)
		}
		if !strings.Contains(stderr.String(), `using the one fc-agent last recorded ("openai")`) {
			t.Fatalf("%s: no fallback warning: %q", name, stderr.String())
		}
	}
}

func TestActivationBody(t *testing.T) {
	for _, c := range []struct {
		raw, body, err string
	}{
		{"HTTP/1.0 200 OK\r\nContent-Length: 2\r\n\r\n{}", "{}", ""},
		{"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}trailing", "{}", ""},
		{"HTTP/1.0 200 OK\r\n\r\n{\"provider\":\"x\"}", `{"provider":"x"}`, ""},
		{"HTTP/1.0 403 Forbidden\r\n\r\nno", "", "proxy answered 403 Forbidden"},
		{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n", "", "transfer-encoding"},
		{"HTTP/1.0 200 OK\r\nContent-Length: 99\r\n\r\n{}", "", "bad content-length"},
		{"SSH-2.0-x\r\n\r\n", "", "not an HTTP reply"},
		{"HTTP/1.0 200 OK\r\n", "", "truncated"},
	} {
		b, err := activationBody([]byte(c.raw))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: err %v, want %q", c.raw, err, c.err)
			}
			continue
		}
		if err != nil || string(b) != c.body {
			t.Errorf("%q: body %q err %v", c.raw, b, err)
		}
	}
}

// pi in a claudesdk group: the host reports the credential kind with the
// activation. A Claude subscription (OAuth) is refused at launch with one
// clear line and no exec (Anthropic serves it to Claude Code only); an API
// key keeps pi on, and the switch is live (the next launch sees it). codex's
// refusal stops suggesting pi on a subscription.
func TestShimPiRefusesClaudeSubscription(t *testing.T) {
	bin := shimSandbox(t)
	env := []string{"PATH=" + bin}
	host := startFakeHost(t, `{"provider":"claudesdk","cred":"subscription"}`)
	writeHarnessState(testState("claudesdk", nil))
	var c execCall
	err := runShim(harnessPi, []string{"-p", "hi"}, env, io.Discard, recordExec(&c))
	if c.called || !errors.Is(err, errPiSubscription) {
		t.Fatalf("pi on a subscription: exec=%v err=%v", c.called, err)
	}
	const want = "pi cannot use a Claude subscription; it needs an Anthropic API key, or use `claude`"
	if err.Error() != want {
		t.Fatalf("message %q, want %q", err, want)
	}
	if _, err := os.Stat(filepath.Join(shellPiAgentDir, "models.json")); !os.IsNotExist(err) {
		t.Fatalf("refused pi still wrote its config: %v", err)
	}
	// claude is the harness that serves it.
	if err := runShim(harnessClaude, nil, env, io.Discard, recordExec(&c)); err != nil || !c.called {
		t.Fatalf("claude on a subscription: %v", err)
	}
	err = runShim(harnessCodex, nil, env, io.Discard, recordExec(&execCall{}))
	if !errors.Is(err, errProviderMismatch) || strings.Contains(err.Error(), "`pi`") ||
		!strings.Contains(err.Error(), "Run `claude` instead") {
		t.Fatalf("codex refusal on a subscription: %v", err)
	}

	for _, cred := range []string{"api-key", "env", "upstream", ""} {
		host.setConfig(`{"provider":"claudesdk","cred":"` + cred + `"}`)
		c = execCall{}
		if err := runShim(harnessPi, []string{"-p", "hi"}, env, io.Discard, recordExec(&c)); err != nil || !c.called {
			t.Fatalf("pi with cred %q: exec=%v err=%v", cred, c.called, err)
		}
		if argAfter(c.argv, "--provider") != "anthropic" {
			t.Fatalf("pi with cred %q: argv %q", cred, c.argv)
		}
	}
	// A subscription only matters on claudesdk.
	host.setConfig(`{"provider":"minimax","cred":"subscription"}`)
	if err := runShim(harnessPi, nil, env, io.Discard, recordExec(&c)); err != nil {
		t.Fatalf("pi on minimax: %v", err)
	}
}
