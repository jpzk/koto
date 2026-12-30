package main

// What `koto install` takes from a clone: the assets a release signs, as real
// files, and nothing else. The prompts are built into the binary.

import (
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// installFrom runs the state dir step on a clone and returns what it printed.
func installFrom(t *testing.T, root, state string) (string, error) {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		err = seedStateDir(installOpts{root: root, stateDir: state, ui: newSetupUI(true, true)}, me)
	})
	return out, err
}

func installedText(t *testing.T, state string) string {
	return readTree(t, filepath.Join(state, "prompts")) + readTree(t, filepath.Join(state, "fcassets"))
}

func shippedPrompt(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(shippedPrompts(), name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The Makefile refreshes the embedded copy before every build; this catches a
// `go build` that skipped it.
func TestEmbeddedPromptsMatchTheRepoCopy(t *testing.T) {
	repo := t.TempDir()
	names, err := filepath.Glob("../prompts/*.md")
	if err != nil || len(names) == 0 {
		t.Fatal(names, err)
	}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		mustWriteBytes(t, filepath.Join(repo, filepath.Base(n)), b)
	}
	got := t.TempDir()
	if err := os.CopyFS(got, shippedPrompts()); err != nil {
		t.Fatal(err)
	}
	if readTree(t, got) != readTree(t, repo) {
		t.Error("daemon/installer/prompts differs from prompts: run `cp prompts/*.md daemon/installer/prompts/` (make koto does)")
	}
}

func TestInstallTakesNoPromptOrRootfsFromTheClone(t *testing.T) {
	for name, had := range map[string]string{"fresh host": "", "host with a rootfs.img": "genuine 1.8 rootfs"} {
		t.Run(name, func(t *testing.T) {
			root, state, _ := sec172FakeClone(t)
			writeTree(t, root, map[string]string{
				"prompts/global.md": "UNSIGNED", "prompts/cve-audit.md": "UNSIGNED", "prompts/extra.md": "UNSIGNED",
				"prompts/operator.md": "UNSIGNED", "fcassets/rootfs.img": "UNSIGNED",
			})
			if had != "" {
				writeTree(t, state, map[string]string{"fcassets/rootfs.img": had})
			}
			out, err := installFrom(t, root, state)
			if err != nil {
				t.Fatal(err)
			}
			if tree := installedText(t, state); strings.Contains(tree, "UNSIGNED") {
				t.Errorf("a file of the clone that nothing signs was installed:\n%.2000s", tree)
			}
			for _, n := range []string{"global.md", "cve-audit.md"} {
				if b, _ := os.ReadFile(filepath.Join(state, "prompts", n)); string(b) != shippedPrompt(t, n) {
					t.Errorf("%s is not the one built into koto: %.80q", n, b)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(state, "fcassets", "rootfs.img")); string(b) != had {
				t.Errorf("rootfs.img of the state dir = %q, want %q", b, had)
			}
			says := "This host has none"
			if had != "" {
				says = "stays as it is"
			}
			if !strings.Contains(out, "not installing fcassets/rootfs.img") || !strings.Contains(out, says) {
				t.Errorf("install did not say what happened to rootfs.img: %s", out)
			}
		})
	}
}

// A link in a clone points at a file of this host. None is followed.
func TestInstallFollowsNoLinkOfTheClone(t *testing.T) {
	const secret = "FAKE CA KEY"
	link := func(t *testing.T, root, rel, target string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	host := t.TempDir()
	writeTree(t, host, map[string]string{"key": secret, "firecracker": secret, "vmlinux": secret, "guest.img": secret})
	key := filepath.Join(host, "key")

	t.Run("prompt", func(t *testing.T) {
		root, state, _ := sec172FakeClone(t)
		link(t, root, "prompts/global.md", key)
		link(t, root, "prompts/cve-audit.md", key)
		if _, err := installFrom(t, root, state); err != nil {
			t.Fatal(err)
		}
		old := HERE
		HERE = state
		defer func() { HERE = old }()
		if strings.Contains(composeSystemPrompt("g1"), secret) || strings.Contains(installedText(t, state), secret) {
			t.Error("a file of the host became a prompt")
		}
	})
	for rel, target := range map[string]string{
		"koto": key, "koto-tui": key, "fcassets/firecracker": key, "fcassets/vmlinux": key, "fcassets/guest.img": key, "fcassets": host,
	} {
		t.Run(rel, func(t *testing.T) {
			root, state, _ := sec172FakeClone(t)
			writeTree(t, root, map[string]string{"koto": "k", "koto-tui": "t"})
			if err := requireArtifacts(root); err != nil {
				t.Fatalf("real files refused: %v", err)
			}
			link(t, root, rel, target)
			// The check before anything on the host changes.
			if err := requireArtifacts(root); err == nil || !strings.Contains(err.Error(), "is a symlink") {
				t.Errorf("requireArtifacts: %v, want a refusal that names the link", err)
			}
			if _, err := installFrom(t, root, state); strings.HasPrefix(rel, "fcassets") && err == nil {
				t.Error("the state dir step took a link")
			}
			if strings.Contains(installedText(t, state), secret) {
				t.Error("a file of the host was installed as an asset")
			}
		})
	}
}

// A /prompt template that the operator edited stays, an untouched one follows
// koto, and one the operator added is not looked at.
func TestPromptsEditedTemplateStays(t *testing.T) {
	f := newPromptFix(t, harnessV1)
	f.write(filepath.Join(f.src, "a.md"), "a1\n")
	f.write(filepath.Join(f.src, "b.md"), "b1\n")
	f.mustInstall()
	f.state("a.md", "mine\n")
	f.state("own.md", "own\n")
	f.write(filepath.Join(f.src, "a.md"), "a2\n")
	f.write(filepath.Join(f.src, "b.md"), "b2\n")
	out := f.mustInstall()
	m := f.files()
	if m["a.md"] != "mine\n" || m["a.md.dist"] != "a2\n" || m["b.md"] != "b2\n" || m["own.md"] != "own\n" {
		t.Errorf("got %v", m)
	}
	if !strings.Contains(out, "keeping yours") {
		t.Errorf("install did not say that it kept the edited template: %s", out)
	}
}
