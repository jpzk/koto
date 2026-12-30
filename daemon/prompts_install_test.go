package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	harnessV1 = "You are the agent.\n\n## Rules of v1\n\n- first harness rule\n- second harness rule\n"
	harnessV2 = "You are the agent.\n\n## Rules of v2\n\n- first harness rule\n- third harness rule\n"
)

// promptFix is a set of shipped prompts and a state dir with only prompts in it.
type promptFix struct {
	t        *testing.T
	src, dst string
}

func newPromptFix(t *testing.T, shipped string) promptFix {
	t.Helper()
	f := promptFix{t, t.TempDir(), t.TempDir()}
	f.ship(shipped)
	return f
}

func (f promptFix) ship(s string) { f.write(filepath.Join(f.src, "global.md"), s) }

func (f promptFix) write(p, s string) {
	f.t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f promptFix) state(name, s string) { f.write(filepath.Join(f.dst, name), s) }

// files is the whole prompts dir: name -> content.
func (f promptFix) files() map[string]string {
	f.t.Helper()
	ents, err := os.ReadDir(f.dst)
	if err != nil {
		f.t.Fatal(err)
	}
	m := map[string]string{}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(f.dst, e.Name()))
		if err != nil {
			f.t.Fatal(err)
		}
		m[e.Name()] = string(b)
	}
	return m
}

func (f promptFix) backups() []string {
	var out []string
	for n, s := range f.files() {
		if strings.HasPrefix(n, "global.md.backup-") {
			out = append(out, s)
		}
	}
	return out
}

// install runs the prompt step and returns what it printed.
func (f promptFix) install() (string, error) {
	f.t.Helper()
	var err error
	out := captureStdout(f.t, func() { err = seedPrompts(newSetupUI(true, true), os.DirFS(f.src), f.dst) })
	return out, err
}

func (f promptFix) mustInstall() string {
	f.t.Helper()
	out, err := f.install()
	if err != nil {
		f.t.Fatalf("install: %v\n%s", err, out)
	}
	return out
}

// checkMigrated: global.md and .dist are the shipped file, the edited file is
// in exactly one backup, and a second install changes and says nothing.
func (f promptFix) checkMigrated(edited, shipped string) {
	f.t.Helper()
	m := f.files()
	if m["global.md"] != shipped || m["global.md.dist"] != shipped {
		f.t.Errorf("global.md is not the shipped file:\n%q\n.dist %q", m["global.md"], m["global.md.dist"])
	}
	if b := f.backups(); len(b) != 1 || b[0] != edited {
		f.t.Errorf("want one backup with the edited file, got %q", b)
	}
	f.checkSettled()
}

func (f promptFix) checkSettled() {
	f.t.Helper()
	before := f.files()
	out := f.mustInstall()
	if after := f.files(); fmt.Sprint(before) != fmt.Sprint(after) {
		f.t.Errorf("a second install changed the prompts:\n%v\n%v", before, after)
	}
	if out != "" {
		f.t.Errorf("a second install printed: %s", out)
	}
}

func TestPromptsFreshInstall(t *testing.T) {
	f := newPromptFix(t, harnessV1)
	f.write(filepath.Join(f.src, "review.md"), "review this\n")
	f.write(filepath.Join(f.src, "operator.md"), "text from an untrusted clone\n")
	f.mustInstall()
	want := map[string]string{
		"global.md": harnessV1, "global.md.dist": harnessV1,
		"review.md": "review this\n", "review.md.dist": "review this\n",
	}
	if got := f.files(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("fresh install:\ngot  %v\nwant %v", got, want)
	}
	f.checkSettled()
}

func TestPromptsUntouchedUpgrade(t *testing.T) {
	f := newPromptFix(t, harnessV1)
	f.mustInstall()
	f.ship(harnessV2)
	if out := f.mustInstall(); out != "" {
		t.Errorf("an untouched upgrade printed: %s", out)
	}
	want := map[string]string{"global.md": harnessV2, "global.md.dist": harnessV2}
	if got := f.files(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v", got)
	}
	f.checkSettled()
}

// Text before and after the untouched harness text is certainly the
// operator's: it moves to operator.md.
func TestPromptsEditedUpgradeMovesAdditions(t *testing.T) {
	const top, end = "# my persona\n\nbe terse with me\n", "\n## my rules\n\n```sh\nmake mine\n```\n"
	for name, c := range map[string]struct{ edited, want string }{
		"both ends":        {top + "\n" + harnessV1 + end, top + "\n" + strings.TrimLeft(end, "\n")},
		"start":            {top + harnessV1, top},
		"end":              {harnessV1 + end, strings.TrimLeft(end, "\n")},
		"no final newline": {harnessV1 + "my last line", "my last line\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPromptFix(t, harnessV1)
			f.mustInstall()
			f.state("global.md", c.edited)
			f.ship(harnessV2)
			out := f.mustInstall()
			if got := f.files()["operator.md"]; got != c.want {
				t.Errorf("operator.md:\ngot  %q\nwant %q", got, c.want)
			}
			if strings.Contains(out, "ACTION NEEDED") || !strings.Contains(out, "moved your additions") {
				t.Errorf("output: %s", out)
			}
			f.checkMigrated(c.edited, harnessV2)
		})
	}
}

// Whatever is not certain is not guessed at: the backup keeps it, and install
// says that the operator has to move it.
func TestPromptsEditedUpgradeUnclear(t *testing.T) {
	for name, edited := range map[string]string{
		"changed line":        strings.Replace(harnessV1, "- first harness rule", "- my own first rule", 1) + "my extra line\n",
		"deleted line":        strings.Replace(harnessV1, "- first harness rule\n", "", 1) + "my extra line\n",
		"line in the middle":  strings.Replace(harnessV1, "- second", "- my inserted rule\n- second", 1),
		"extended last line":  strings.TrimSuffix(harnessV1, "\n") + " and my addition\n",
		"extended first line": "my words. " + harnessV1,
		"rewritten":           "only my own text\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newPromptFix(t, harnessV1)
			f.mustInstall()
			f.state("global.md", edited)
			f.ship(harnessV2)
			f.checkByHand(edited)
		})
	}
}

func (f promptFix) checkByHand(edited string) {
	f.t.Helper()
	op, had := f.files()["operator.md"]
	out := f.mustInstall()
	if got, has := f.files()["operator.md"]; has != had || got != op {
		f.t.Errorf("operator.md written: %q", got)
	}
	if !strings.Contains(out, "ACTION NEEDED") || !strings.Contains(out, "global.md.backup-") {
		f.t.Errorf("install did not say what to move by hand: %s", out)
	}
	f.checkMigrated(edited, harnessV2)
}

func TestPromptsEditedNoDist(t *testing.T) {
	f := newPromptFix(t, harnessV2)
	edited := harnessV1 + "\nmy extra line\n"
	f.state("global.md", edited)
	f.checkByHand(edited)
}

// Installs before the split rewrote .dist and kept the edited file, so .dist
// can be newer than what the operator edited.
func TestPromptsDistNewerThanEditedBase(t *testing.T) {
	t.Run("changed harness", func(t *testing.T) {
		f := newPromptFix(t, harnessV2)
		edited := harnessV1 + "\nmy extra line\n"
		f.state("global.md", edited)
		f.state("global.md.dist", harnessV2)
		f.checkByHand(edited)
	})
	// The newer version only dropped the end: the edited file holds .dist
	// whole, and the dropped harness lines look like the operator's. These
	// are lines a published global.md really had.
	t.Run("harness only shrank", func(t *testing.T) {
		b, err := os.ReadFile(filepath.Join("..", "prompts", "global.md"))
		if err != nil {
			t.Fatal(err)
		}
		old := string(b)
		cut := strings.LastIndex(old[:len(old)*3/4], "\n\n") + 1
		newer, edited := old[:cut], old+"\nmy extra line\n"
		f := newPromptFix(t, harnessV2)
		f.state("global.md", edited)
		f.state("global.md.dist", newer)
		f.checkByHand(edited)
	})
}

func TestPromptsExistingOperatorKept(t *testing.T) {
	f := newPromptFix(t, harnessV1)
	f.mustInstall()
	f.state("operator.md", "mine already\n")
	f.checkSettled()
	edited := harnessV1 + "\nmy extra line\n"
	f.state("global.md", edited)
	f.ship(harnessV2)
	f.checkByHand(edited)
	if got := f.files()["operator.md"]; got != "mine already\n" {
		t.Errorf("operator.md = %q", got)
	}
}

// Every backup name is taken: the install must fail, change nothing and leave
// the older backups alone.
func TestPromptsFailedBackupChangesNothing(t *testing.T) {
	prev := promptBackupTime
	t.Cleanup(func() { promptBackupTime = prev })
	promptBackupTime = func() time.Time { return time.Unix(0, 0) }

	f := newPromptFix(t, harnessV1)
	f.mustInstall()
	f.state("global.md", harnessV1+"\nmy extra line\n")
	const name = "global.md.backup-19700101T000000Z"
	f.state(name, "older backup")
	for n := 2; n <= 100; n++ {
		f.state(fmt.Sprintf("%s-%d", name, n), "older backup")
	}
	f.ship(harnessV2)
	before := f.files()
	if _, err := f.install(); err == nil || !strings.Contains(err.Error(), "back up") {
		t.Fatalf("want a backup error, got %v", err)
	}
	if after := f.files(); fmt.Sprint(before) != fmt.Sprint(after) {
		t.Error("a failed backup changed the prompts")
	}
}

// Two edits within one second: the second backup gets a name of its own.
func TestPromptsBackupNameTaken(t *testing.T) {
	prev := promptBackupTime
	t.Cleanup(func() { promptBackupTime = prev })
	promptBackupTime = func() time.Time { return time.Unix(0, 0) }
	f := newPromptFix(t, harnessV1)
	f.mustInstall()
	f.state("global.md", "first edit\n")
	f.mustInstall()
	f.state("global.md", "second edit\n")
	f.mustInstall()
	m := f.files()
	if m["global.md.backup-19700101T000000Z"] != "first edit\n" || m["global.md.backup-19700101T000000Z-2"] != "second edit\n" {
		t.Errorf("backups: %v", m)
	}
}

// An install that died after any of its steps is finished by the next one.
func TestPromptsInterruptedMigration(t *testing.T) {
	const mine = "my extra line\n"
	edited := harnessV1 + "\n" + mine
	const backup = "global.md.backup-20260101T000000Z"
	for name, st := range map[string]map[string]string{
		"after the backup":  {"global.md": edited, "global.md.dist": harnessV1, backup: edited},
		"after operator.md": {"global.md": edited, "global.md.dist": harnessV1, backup: edited, "operator.md": mine},
		"after global.md":   {"global.md": harnessV2, "global.md.dist": harnessV1, backup: edited, "operator.md": mine},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPromptFix(t, harnessV2)
			for n, s := range st {
				f.state(n, s)
			}
			if out := f.mustInstall(); strings.Contains(out, "ACTION NEEDED") {
				t.Errorf("output: %s", out)
			}
			if got := f.files()["operator.md"]; got != mine {
				t.Errorf("operator.md = %q", got)
			}
			f.checkMigrated(edited, harnessV2)
		})
	}
}

// An unreadable global.md may hold the operator's text: do not replace it.
func TestPromptsUnreadableGlobalIsFatal(t *testing.T) {
	f := newPromptFix(t, harnessV1)
	if err := os.Mkdir(filepath.Join(f.dst, "global.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := f.install(); err == nil {
		t.Error("install replaced or ignored an unreadable global.md")
	}
}
