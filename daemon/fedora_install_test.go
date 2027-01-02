package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"koto/ociimage"
)

// The Fedora image in a release (issue #328): install.sh for real against a
// file:// mirror, and the `koto install` side.

const fedoraTestZst = "koto-fedora_9.9.1_x86_64.zst"

// pinFedoraFile makes body the file this koto accepts.
func pinFedoraFile(t *testing.T, body, manifest string) {
	t.Helper()
	old := ociimage.ReleasePins
	t.Cleanup(func() { ociimage.ReleasePins = old })
	ociimage.ReleasePins = "# a comment\n" + voiceSum(body) + "  fedora.oci\n" + manifest + "  manifest\n"
}

// fedoraHost is newVoiceHost with a release that has the image.
func fedoraHost(t *testing.T, script, line, body string) voiceHost {
	t.Helper()
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not installed: the signature cannot be checked")
	}
	h := newVoiceHost(t, voiceRel{script: script, signed: true, sums: func(s string) string {
		return s + line + "# fedora-packages: " + voiceSum("list") + "  koto-fedora-packages_9.9.1.txt\n"
	}})
	writeTree(t, filepath.Join(h.root, "mirror"), map[string]string{fedoraTestZst: body})
	return h
}

var fedoraGoodLine = "# fedora: " + voiceSum("the image") + "  " + fedoraTestZst + "\n"

func TestInstallShBringsTheFedoraImage(t *testing.T) {
	for name, c := range map[string]struct{ line, body, says string }{
		"good":            {fedoraGoodLine, "the image", "fcassets/fedora.oci"},
		"none":            {"", "the image", ""},
		"one byte off":    {fedoraGoodLine, "the imagE", "!! the Fedora image does not match"},
		"another version": {strings.Replace(fedoraGoodLine, "9.9.1", "9.9.0", 1), "the image", "!! the '# fedora:' line"},
		"any character":   {strings.Replace(fedoraGoodLine, "9.9.1", "9x9x1", 1), "the image", "!! the '# fedora:' line"},
		"two lines":       {fedoraGoodLine + fedoraGoodLine, "the image", "!! the '# fedora:' line"},
		"short hash":      {strings.Replace(fedoraGoodLine, "fedora: ", "fedora: x", 1), "the image", "!! the '# fedora:' line"},
	} {
		t.Run(name, func(t *testing.T) {
			h := fedoraHost(t, "", c.line, c.body)
			err := h.sh("--version", "9.9.1", "--yes")
			bad := strings.HasPrefix(c.says, "!!")
			if (err != nil) != bad || !strings.Contains(h.out.String(), c.says) {
				t.Fatalf("err=%v, want it to say %q\n%s", err, c.says, h.out)
			}
			if bad && h.read("ran") != "" {
				t.Error("koto install ran")
			}
			if got := h.read("fedora"); (got == "the image") != (name == "good") {
				t.Errorf("koto install was handed %q", got)
			}
		})
	}
	t.Run("only the image", func(t *testing.T) {
		h := fedoraHost(t, "", fedoraGoodLine, "the image")
		dir := t.TempDir()
		if err := h.sh("--fedora", dir, "--version", "9.9.1"); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		if got := readTree(t, dir); got != "fcassets/fedora.oci=the image" {
			t.Errorf("fetched %q", got)
		}
		if h.read("ran") != "" {
			t.Error("koto install ran")
		}
	})
}

// testdata/install-1.21.0.sh is the installer inside koto 1.20.0 and 1.21.0
// (the same bytes in both). `koto update` of these versions has to accept a
// release with the image. It does not bring it, the new `koto install` does.
func TestUpdateFromOlderKotoGetsTheFedoraImage(t *testing.T) {
	h := fedoraHost(t, "testdata/install-1.21.0.sh", fedoraGoodLine, "the image")
	if err := h.sh("--version", "9.9.1", "--no-attach", "--yes"); err != nil || h.read("ran") == "" {
		t.Fatalf("the old installer refuses the release: %v\n%s", err, h.out)
	}
	if strings.Contains(h.read("urls"), "koto-fedora") || h.read("fedora") != "" {
		t.Fatal("the old installer knows the image: this test is pointless")
	}
	pinFedoraFile(t, "the image", strings.Repeat("a", 64))
	n := fedoraHost(t, "", fedoraGoodLine, "the image")
	p := fedoraPlan{root: t.TempDir(), state: t.TempDir(), koto: "9.9.1", fetch: n.sh}
	got, err := p.plan()
	if err != nil || len(got.notes) != 0 || checkFedoraFile(got.src) != nil {
		t.Fatalf("plan = %+v %v\n%s", got, err, n.out)
	}
	got.cleanup()
	if isThere(got.src) {
		t.Error("the download was left behind")
	}
}

func TestFedoraPlan(t *testing.T) {
	const rel = "fcassets/fedora.oci"
	pinFedoraFile(t, "the image", strings.Repeat("a", 64))
	pins := ociimage.ReleasePins
	for name, c := range map[string]struct {
		clone, state string // content of the file, "" = not there
		link, noPin  bool
		koto, serves string
		src, note    string
		fails        string
	}{
		"in the clone":           {clone: "the image", koto: "9.9.1", src: "clone"},
		"changed in the clone":   {clone: "the imagE", koto: "9.9.1", fails: "has sha256"},
		"a link in the clone":    {link: true, koto: "9.9.1", fails: "symlink"},
		"installed already":      {state: "the image", koto: "9.9.1"},
		"an old one installed":   {state: "old image", koto: "9.9.1", serves: "the image", src: "temp"},
		"download fails":         {koto: "9.9.1", note: "offline"},
		"download is another":    {koto: "9.9.1", serves: "the imagE", note: "has sha256"},
		"a development build":    {koto: "9.9.1-3-gabc", serves: "the image", note: "make fedora"},
		"koto without a release": {noPin: true, koto: "9.9.1", clone: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			if ociimage.ReleasePins = pins; c.noPin {
				ociimage.ReleasePins = "# nothing\n"
			}
			root, state := t.TempDir(), t.TempDir()
			if c.clone != "" {
				writeTree(t, root, map[string]string{rel: c.clone})
			}
			if c.state != "" {
				writeTree(t, state, map[string]string{rel: c.state})
			}
			if c.link {
				writeTree(t, root, map[string]string{"real": "the image", "fcassets/.keep": ""})
				if err := os.Symlink("../real", filepath.Join(root, rel)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := fedoraPlan{root: root, state: state, koto: c.koto, fetch: func(a ...string) error {
				if c.serves == "" {
					return errors.New("offline")
				}
				if fmt.Sprint(a) != fmt.Sprintf("[--fedora %s --version %s]", a[1], c.koto) {
					t.Errorf("fetch %v", a)
				}
				writeTree(t, a[1], map[string]string{rel: c.serves})
				return nil
			}}.plan()
			if c.fails != "" {
				if err == nil || !strings.Contains(err.Error(), c.fails) {
					t.Fatalf("err = %v, want %q", err, c.fails)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer got.cleanup()
			where := ""
			if got.src != "" {
				if where = "temp"; strings.HasPrefix(got.src, root) {
					where = "clone"
				}
			}
			if where != c.src || !strings.Contains(strings.Join(got.notes, "\n"), c.note) || (c.note == "") != (len(got.notes) == 0) {
				t.Errorf("plan = %q %q, want %q %q", got.src, got.notes, c.src, c.note)
			}
		})
	}
}

// The Makefile's half: only the pinned image of these days is packed, and a
// release that is not whole is refused.
func TestFedoraReleaseScript(t *testing.T) {
	script, err := os.ReadFile("../fcguest/fedora-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	const head, old = "# Packages of the Fedora image of koto, built %s\n", "2026-01-01T00:00:00Z"
	now := time.Now().UTC().Format(time.RFC3339)
	run := func(t *testing.T, image, built string, spoil func(dist string)) error {
		tree, dist := t.TempDir(), t.TempDir()
		writeTree(t, tree, map[string]string{"fcguest/fedora-release.sh": string(script), "bin/zstd": sec172Stubs["zstd"],
			"daemon/ociimage/fedora.sha256": voiceSum("the image") + "  fedora.oci\n",
			"built/fedora.oci":              image, "built/fedora-packages.txt": fmt.Sprintf(head, built) + "bash 0:5 x86_64\n"})
		sh := func(args ...string) (string, error) {
			cmd := exec.Command("sh", append([]string{filepath.Join(tree, "fcguest/fedora-release.sh")}, args...)...)
			cmd.Env = append(os.Environ(), "PATH="+tree+"/bin:"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		if out, err := sh("pack", tree+"/built", dist, "v9.9.1", "x86_64"); err != nil {
			return fmt.Errorf("pack: %s", out)
		}
		out, err := sh("lines", dist, "v9.9.1", "x86_64")
		if err != nil {
			t.Fatal(out)
		}
		writeTree(t, dist, map[string]string{"SHA256SUMS": "# koto-version: 9.9.1\n" + out})
		if spoil != nil {
			spoil(dist)
		}
		if out, err := sh("check", dist, "v9.9.1", "x86_64"); err != nil {
			return fmt.Errorf("check: %s", out)
		}
		return nil
	}
	if err := run(t, "the image", now, nil); err != nil {
		t.Fatal(err)
	}
	if err := run(t, "another", now, nil); err == nil || !strings.Contains(err.Error(), "pack: ") {
		t.Errorf("packed another image: %v", err)
	}
	if err := run(t, "the image", old, nil); err == nil || !strings.Contains(err.Error(), "hours ago") {
		t.Errorf("packed an old image: %v", err)
	}
	for name, spoil := range map[string]func(string){
		"changed image": func(d string) { writeTree(t, d, map[string]string{fedoraTestZst: "the imagE"}) },
		"changed list":  func(d string) { writeTree(t, d, map[string]string{"koto-fedora-packages_9.9.1.txt": "x"}) },
		"plain entry": func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, "SHA256SUMS"))
			writeTree(t, d, map[string]string{"SHA256SUMS": string(b) + voiceSum("the image") + "  " + fedoraTestZst + "\n"})
		},
		"no line": func(d string) { writeTree(t, d, map[string]string{"SHA256SUMS": "# koto-version: 9.9.1\n"}) },
	} {
		if err := run(t, "the image", now, spoil); err == nil || !strings.Contains(err.Error(), "check: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
