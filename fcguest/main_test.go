package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEntrypointEnvironEnforcesPiRuntimePolicy(t *testing.T) {
	got := make(map[string]string)
	for _, assignment := range entrypointEnviron(nil) {
		key, value, ok := strings.Cut(assignment, "=")
		if ok {
			got[key] = value
		}
	}
	want := map[string]string{
		"PI_OFFLINE":            "1",
		"PI_TELEMETRY":          "0",
		"PI_SKIP_VERSION_CHECK": "1",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
}

// The claude-code kill switches (verified present in the pinned 2.1.337)
// must reach every agent launch path: the turn env (inherited by cs-subagent
// and cs-job) and the worker execs that inherit fc-agent's env (exec,
// run_script, the shared shell harness).
var wantNoTelemetry = map[string]string{
	"DISABLE_TELEMETRY":                        "1",
	"DISABLE_ERROR_REPORTING":                  "1",
	"DISABLE_BUG_COMMAND":                      "1",
	"DISABLE_FEEDBACK_COMMAND":                 "1",
	"CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY":      "1",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
	"DISABLE_AUTOUPDATER":                      "1",
	"DISABLE_UPDATES":                          "1",
	"DISABLE_GROWTHBOOK":                       "1",
	"CLAUDE_CODE_DISABLE_FEATURE_FLAGS":        "1",
	"CLAUDE_CODE_ENABLE_TELEMETRY":             "0",
	"DO_NOT_TRACK":                             "1",
	"NO_UPDATE_NOTIFIER":                       "1",
}

func envMap(env []string) map[string]string {
	got := make(map[string]string)
	for _, assignment := range env {
		if key, value, ok := strings.Cut(assignment, "="); ok {
			got[key] = value // last wins, like execve consumers
		}
	}
	return got
}

func TestClaudeNoTelemetryEnvOnEveryLaunchPath(t *testing.T) {
	paths := map[string][]string{
		"entrypointEnviron": entrypointEnviron(nil),
		"workerEnv":         workerEnv(),
		"workerEnv(shell)":  workerEnv("TERM=xterm-256color", "LANG=C.UTF-8"),
	}
	for name, env := range paths {
		got := envMap(env)
		for key, value := range wantNoTelemetry {
			if got[key] != value {
				t.Errorf("%s: %s = %q, want %q", name, key, got[key], value)
			}
		}
	}
	if len(noTelemetryEnv) != len(wantNoTelemetry) {
		t.Errorf("noTelemetryEnv has %d entries, test expects %d: keep them in sync", len(noTelemetryEnv), len(wantNoTelemetry))
	}
}

// 2026-09-11 L118: every concurrent turn materialises the same config.json, and
// writeWorkerFile used ONE shared "<path>.tmp" — so the second writer's
// os.Remove unlinked the first's inode mid-write, its O_EXCL open then
// succeeded on a name the first still had open, and the renames raced. A turn
// could read a truncated, half-written or missing config and fall back to
// defaults with nothing said.
func TestWriteWorkerFileIsConcurrencySafe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	payloads := [][]byte{
		[]byte(strings.Repeat("a", 64<<10)),
		[]byte(strings.Repeat("b", 64<<10)),
		[]byte(strings.Repeat("c", 64<<10)),
	}
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			writeWorkerFile(path, payloads[i%len(payloads)])
		}(i)
	}
	// Readers see either nothing or ONE writer's complete bytes, never a mix.
	stop := make(chan struct{})
	bad := make(chan string, 1)
	var rwg sync.WaitGroup
	for i := 0; i < 4; i++ {
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				b, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				ok := false
				for _, p := range payloads {
					if bytes.Equal(b, p) {
						ok = true
					}
				}
				if !ok {
					select {
					case bad <- fmt.Sprintf("read %d bytes that match no writer's payload", len(b)):
					default:
					}
					return
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	rwg.Wait()
	select {
	case msg := <-bad:
		t.Fatal(msg)
	default:
	}
	// A direct consequence, and the one that is deterministic: another
	// writer's temporary file is never destroyed. The old shared name was
	// unlinked by whoever came second — mid-write, out from under the first.
	sibling := path + ".tmp"
	if err := os.WriteFile(sibling, []byte("another writer's work in progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWorkerFile(path, payloads[0])
	if b, err := os.ReadFile(sibling); err != nil || string(b) != "another writer's work in progress" {
		t.Fatalf("a concurrent writer's temporary file was destroyed: %v %q", err, b)
	}
	_ = os.Remove(sibling)

	// And no temporary files are left behind.
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "config.json" {
			t.Errorf("leftover temporary file %q", e.Name())
		}
	}
}

// F38 (coderabbit r5): provision.sh waits for the L3 route; a failed netUp
// must not consume the once-per-boot start.
func TestShouldProvisionWaitsForL3(t *testing.T) {
	for _, c := range []struct {
		net            string
		netUp, started bool
		want           bool
	}{
		{"", false, false, true},
		{"l3", true, false, true},
		{"l3", false, false, false},
		{"", false, true, false},
		{"l3", true, true, false},
	} {
		if got := shouldProvision(c.net, c.netUp, c.started); got != c.want {
			t.Errorf("shouldProvision(%q, netUp=%v, started=%v) = %v, want %v", c.net, c.netUp, c.started, got, c.want)
		}
	}
}

// guest/claude-managed-settings.json and guest/koto-no-telemetry.sh are the
// system-wide copies of noTelemetryEnv baked into the images; they must
// carry exactly the same set.
func TestNoTelemetryImageFilesMatchEnv(t *testing.T) {
	raw, err := os.ReadFile("guest/claude-managed-settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var ms struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &ms); err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile("guest/koto-no-telemetry.sh")
	if err != nil {
		t.Fatal(err)
	}
	exports := map[string]string{}
	for _, line := range strings.Split(string(sh), "\n") {
		if kv, ok := strings.CutPrefix(line, "export "); ok {
			k, v, _ := strings.Cut(kv, "=")
			exports[k] = v
		}
	}
	want := envMap(noTelemetryEnv)
	for name, got := range map[string]map[string]string{"managed-settings env": ms.Env, "profile.d": exports} {
		if len(got) != len(want) {
			t.Errorf("%s has %d vars, noTelemetryEnv %d", name, len(got), len(want))
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s = %q, want %q", name, k, got[k], v)
			}
		}
	}
}
