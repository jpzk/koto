package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestVeniceToolLoopUncapped pins the operator decision of 2026-12-10: the
// venice harness (sidecar/venice_stream.js) has no per-message tool-call cap.
// The loop runs until the model answers without tool calls (or errors / is
// killed), and what keeps it from growing memory is the existing byte caps
// plus the per-round HISTORY_MAX_BYTES trim of the in-flight transcript.
// There is no JS test runner in this repo, so this guards the source text.
func TestVeniceToolLoopUncapped(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "sidecar", "venice_stream.js"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, bad := range []string{"TOOL_" + "BUDGET", "tool-call budget " + "exhausted"} {
		if strings.Contains(src, bad) {
			t.Errorf("venice_stream.js still contains %q: the tool-call cap was removed by operator decision", bad)
		}
	}
	if regexp.MustCompile(`for \(let iter = 0; iter <`).MatchString(src) {
		t.Error("venice_stream.js main loop is iteration-bounded again")
	}
	if !strings.Contains(src, "for (;;) {") {
		t.Error("venice_stream.js main loop is not the uncapped for (;;) loop")
	}
	// Bounds that must survive so an uncapped loop cannot grow memory.
	for _, keep := range []string{
		"const HISTORY_MAX_BYTES = 4 * 1024 * 1024;",
		"const OUTPUT_CAP_BYTES = 1_000_000;",
		"const FILE_READ_CAP_BYTES = 1_000_000;",
		"const BASH_TIMEOUT_MS = 30_000;",
		"const REPLY_CAP_BYTES = 2_000_000;",
		"const TOOLARG_CAP_BYTES = 1_000_000;",
		"const SSE_BUF_CAP = 16_000_000;",
		"function trimInFlight(messages, history) {",
		"    trimInFlight(messages, history);\n",
	} {
		if !strings.Contains(src, keep) {
			t.Errorf("venice_stream.js lost safety bound %q", strings.TrimSpace(keep))
		}
	}
}
