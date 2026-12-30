package main

// voice_install.go: `koto voice install` and `koto voice remove`, and the part
// of `koto install` and `koto uninstall` that is about the same files
// (docs/voice.md). Nothing here decides whether a download is trustworthy:
// install.sh does, with the signature of the release (update.go says why). This
// code then holds the unpacked bytes to the hashes compiled into koto, copies
// them as root and swaps the directory as a whole.

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	voiceHandover     = "voice-assets" // written by install.sh, into the clone or --voice DIR
	voiceLicensesName = "LICENSES.txt"
)

// voiceLicenses are the licences of everything in the helper and the model.
// Installed next to them and published with each release.
//
//go:embed voice-licenses.txt
var voiceLicenses []byte

func voiceUsage() {
	fmt.Fprintln(os.Stderr, `usage: koto voice install [--version X]
       koto voice remove

Voice messages in koto web, turned into text on this host (docs/voice.md).

install downloads the speech helper and its model, 60 MB, from the release of
this koto, checks the signature and puts them into `+voiceDefaultDir+`.
koto update keeps them current from then on. remove deletes them.
Neither stops the daemon or a group. Reload koto web in the browser afterwards.

flags of install:
  --version X  take the files from release X (a development build has none of
               its own); they still have to be the ones this koto knows`)
}

func voiceMain(args []string) {
	if len(args) == 0 {
		voiceUsage()
		os.Exit(2)
	}
	fs := flag.NewFlagSet("voice "+args[0], flag.ExitOnError)
	fs.Usage = voiceUsage
	version := ""
	if args[0] == "install" {
		fs.StringVar(&version, "version", "", "release to take the files from")
	}
	_ = fs.Parse(args[1:])
	if fs.NArg() != 0 || (args[0] != "install" && args[0] != "remove") {
		voiceUsage()
		os.Exit(2)
	}
	u := newSetupUI(false, false)
	v := voiceInstaller{lib: webLibDir, fetch: runInstaller,
		run: func(args ...string) error { return sudoRun(u, args...) }, say: u.info}
	err := errors.New("run as your normal user, not root: sudo is used where it must be")
	if os.Getuid() != 0 {
		if args[0] == "install" {
			err = v.install(kotoVersion, version)
		} else {
			err = v.remove()
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "koto voice %s: %v\n", args[0], err)
		os.Exit(1)
	}
}

// voiceInstaller has what the tests replace.
type voiceInstaller struct {
	lib   string                     // webLibDir
	fetch func(args ...string) error // runs the embedded install.sh
	run   func(args ...string) error // runs one command as root
	say   func(format string, a ...any)
}

func (v voiceInstaller) install(koto, version string) error {
	if checkVoiceFiles(filepath.Join(v.lib, "voice")) == nil {
		v.say("already installed: these are the files this koto needs")
		return nil
	}
	if version == "" {
		r, ok := parseSemver(koto)
		if !ok || r.String() != strings.TrimPrefix(koto, "v") {
			return fmt.Errorf("koto %s is a development build, no release has its files; name one with --version", koto)
		}
		version = koto
	}
	tmp, err := os.MkdirTemp("", "koto-voice-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := v.fetch("--voice", tmp, "--version", version); err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	src := filepath.Join(tmp, voiceHandover)
	if err := checkVoiceFiles(src); err != nil {
		return fmt.Errorf("the files of koto %s are not for this koto (%s): %w; nothing was changed", version, koto, err)
	}
	if err := swapVoice(v.run, src, v.lib); err != nil {
		return err
	}
	v.say("voice messages are installed. The daemon needs no restart: reload koto web in the browser.")
	return nil
}

func (v voiceInstaller) remove() error {
	if !voiceInstalledIn(v.lib) {
		v.say("voice messages are not installed")
		return nil
	}
	if err := removeVoice(v.run, v.lib); err != nil {
		return err
	}
	v.say("voice messages are removed. The daemon needs no restart: reload koto web in the browser.")
	return nil
}

// voiceDirs are the directory and what an interrupted swap can leave.
func voiceDirs(lib string) (cur, next, old string) {
	return filepath.Join(lib, "voice"), filepath.Join(lib, ".voice-new"), filepath.Join(lib, ".voice-old")
}

func isThere(p string) bool { _, err := os.Lstat(p); return err == nil }

func voiceInstalledIn(lib string) bool {
	cur, next, old := voiceDirs(lib)
	return isThere(cur) || isThere(next) || isThere(old)
}

func removeVoice(run func(args ...string) error, lib string) error {
	cur, next, old := voiceDirs(lib)
	if err := run("rm", "-rf", cur, next, old); err != nil {
		return fmt.Errorf("remove %s: %w", cur, err)
	}
	return nil
}

// checkVoiceFiles: are the helper and the model in dir regular files with the
// bytes that are compiled into this koto?
func checkVoiceFiles(dir string) error {
	for _, n := range []string{voiceHelperName, voiceModelName} {
		p := filepath.Join(dir, n)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		got, err := voiceHash(p)
		if err != nil {
			return err
		}
		if want := voicePin(n); got != want {
			return fmt.Errorf("%s has sha256 %s, want %s", n, got, want)
		}
	}
	return nil
}

// planVoiceUpdate is the `koto install` side: the directory to swap in ("" =
// nothing to do) and what to tell the operator at the end. It changes nothing.
func planVoiceUpdate(root, lib string) (dir string, notes []string, err error) {
	// Only where voice messages are installed: a hand-over that an earlier run left
	// behind must not bring them back after `koto voice remove`.
	if hand := filepath.Join(root, voiceHandover); isThere(hand) && voiceInstalledIn(lib) {
		return hand, nil, checkVoiceFiles(hand)
	}
	cur, _, _ := voiceDirs(lib)
	if !isThere(cur) || checkVoiceFiles(cur) == nil {
		return "", nil, nil
	}
	return "", []string{
		"voice messages are OFF now: this koto needs other files than the installed ones.",
		"Get them with `koto voice install`, or drop the old ones with `koto voice remove`.",
	}, nil
}

// swapVoice replaces lib/voice with the helper and the model in src and the
// licence texts. Everything is copied next to the target first and checked
// there once more, as root's own files. Then two renames follow, and a failed
// one puts the old directory back. The daemon may be running: a recording it
// works on keeps the old files, and between the renames there are none, which
// it reports as not installed. run executes one command as root (sudoRun).
//
// If a run dies between the renames, the old directory waits in lib/.voice-old
// and the next run starts by putting it back.
func swapVoice(run func(args ...string) error, src, lib string) error {
	cur, next, old := voiceDirs(lib)
	if isThere(old) && !isThere(cur) {
		if err := run("mv", "-T", old, cur); err != nil {
			return fmt.Errorf("restoring what an interrupted install left in %s: %w", old, err)
		}
	}
	lic, err := os.CreateTemp("", "koto-voice-licenses-")
	if err != nil {
		return err
	}
	defer os.Remove(lic.Name())
	_, err = lic.Write(voiceLicenses)
	if cerr := lic.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Copied by root, so root owns them; the modes are set, not inherited.
	for _, c := range [][]string{
		{"rm", "-rf", next, old},
		{"install", "-d", "-m", "0755", lib, next},
		{"install", "-m", "0755", filepath.Join(src, voiceHelperName), filepath.Join(next, voiceHelperName)},
		{"install", "-m", "0644", filepath.Join(src, voiceModelName), filepath.Join(next, voiceModelName)},
		{"install", "-m", "0644", lic.Name(), filepath.Join(next, voiceLicensesName)},
	} {
		if err = run(c...); err != nil {
			err = fmt.Errorf("%s: %w", c[0], err)
			break
		}
	}
	if err == nil {
		err = checkVoiceFiles(next)
	}
	if err != nil {
		_ = run("rm", "-rf", next)
		return fmt.Errorf("%w; nothing was changed", err)
	}
	had := isThere(cur)
	if had {
		err = run("mv", "-T", cur, old)
	}
	if err == nil {
		err = run("mv", "-T", next, cur)
	}
	if err != nil {
		if had && !isThere(cur) {
			if uerr := run("mv", "-T", old, cur); uerr != nil {
				return fmt.Errorf("%w; putting the old files back failed too (%v): they are in %s", err, uerr, old)
			}
		}
		_ = run("rm", "-rf", next)
		return fmt.Errorf("%w; what was installed before is still in place", err)
	}
	_ = run("rm", "-rf", old) // harmless if it stays, the next run clears it
	return nil
}
