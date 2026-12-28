package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func promptErrors(g string) (out []string) {
	logSubsLock.Lock()
	defer logSubsLock.Unlock()
	for _, le := range logRing {
		if le.Subsystem == "prompt" && le.Level == "error" && strings.Contains(le.Msg, "["+g+"]") {
			out = append(out, le.Msg)
		}
	}
	return out
}

func TestComposeSystemPromptOrder(t *testing.T) {
	prevHere, prevRoot := HERE, ROOT
	HERE, ROOT = t.TempDir(), t.TempDir()
	t.Cleanup(func() { HERE, ROOT = prevHere, prevRoot })
	put := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	op := filepath.Join(HERE, "prompts", "operator.md")
	put(filepath.Join(HERE, "prompts", "global.md"), "GLOBAL\n")
	const memory = "## Memory\n"

	// check composes for a group of its own: the log ring is process-global.
	check := func(g, want string) {
		t.Helper()
		put(filepath.Join(vol(g), "prompt.md"), "GROUP\n")
		if got := composeSystemPrompt(g); !strings.HasPrefix(got, want+"\n\n"+memory) {
			t.Errorf("%s: got %.80q, want it to start with %q", g, got, want)
		}
	}
	silent := func(g string) {
		t.Helper()
		if e := promptErrors(g); len(e) != 0 {
			t.Errorf("%s logged %q", g, e)
		}
	}

	check("opabsent", "GLOBAL\n\nGROUP")
	silent("opabsent")
	put(op, " \n\n")
	check("opempty", "GLOBAL\n\nGROUP")
	silent("opempty")
	put(op, "OPERATOR\n")
	check("opset", "GLOBAL\n\nOPERATOR\n\nGROUP")
	silent("opset")

	// Unreadable: a directory, because root reads any file mode.
	if err := os.Remove(op); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(op, 0o755); err != nil {
		t.Fatal(err)
	}
	// Other tests' log lines can push ours out of the ring, so try again.
	for i := 0; ; i++ {
		check("opbroken", "GLOBAL\n\nGROUP")
		if e := promptErrors("opbroken"); len(e) > 0 && strings.Contains(e[len(e)-1], "operator.md") {
			break
		}
		if i == 5 {
			t.Fatal("an unreadable operator.md logged no error")
		}
	}
}

// The limits global.md tells the agents are the ones the daemon enforces. The
// client's half is in clients/mygo/shell (TestGlobalPromptMedia).
func TestGlobalPromptMediaCaps(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "prompts", "global.md"))
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		fmt.Sprintf(".webp, at most %d MB", readFileMaxSize>>20),
		fmt.Sprintf(".webm, at most %d MB", readVideoMaxSize>>20),
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("global.md does not say %q", want)
		}
	}
}
