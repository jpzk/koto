package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// `koto voice install`, `koto update` and `koto uninstall` for the files of
// voice messages. install.sh runs for real against a file:// mirror with a
// release 9.9.1, the files are a few bytes each, and "root" is the test itself.

const (
	voiceTestCPU  = "processor : 0\nflags\t\t: fpu fma f16c avx avx2 bmi1 bmi2\n"
	voiceNewFiles = "LICENSES.txt=L\nggml-base.en-q5_1.bin=the model\nkoto-voice=the helper"
	voiceOldFiles = "ggml-base.en-q5_1.bin=old model\nkoto-voice=old helper"
)

func voiceSum(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// voicePinTo makes these the files this koto accepts.
func voicePinTo(t *testing.T, helper, model string) string {
	t.Helper()
	pins, lic := voicePins, voiceLicenses
	t.Cleanup(func() { voicePins, voiceLicenses = pins, lic })
	voicePins = voiceSum(model) + "  " + voiceModelName + "\n" + voiceSum(helper) + "  " + voiceHelperName + "\n"
	voiceLicenses = []byte("L")
	return voicePins
}

type voiceRel struct {
	sums   func(string) string // edits SHA256SUMS
	cpu    string              // /proc/cpuinfo
	gpgRC  int                 // what gpg says to the signature
	pins   string              // daemon/voice.sha256 of the release's tag
	lib    map[string]string   // /usr/local/lib/koto
	script string              // "" = ../install.sh
	signed bool                // with the real gpg and a key made for the test
}

type voiceHost struct {
	root, lib string
	sh        func(args ...string) error // install.sh
	out       *strings.Builder
}

func (h voiceHost) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(h.root, name))
	return string(b)
}

func newVoiceHost(t *testing.T, r voiceRel) voiceHost {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("install.sh is Linux/x86_64 only")
	}
	root := t.TempDir()
	h := voiceHost{root: root, lib: filepath.Join(root, "lib"), out: &strings.Builder{}}
	stubs := map[string]string{"git": "#!/bin/sh\nfor d; do :; done\ncp -R \"$STUB_CLONE\" \"$d\"\n"}
	for n, s := range sec172Stubs {
		stubs[n] = s
	}
	stubs["curl"] = strings.Replace(stubs["curl"], "out=\"\"; url=\"\"\n",
		"out=\"\"; url=\"\"\nfor a; do case \"$a\" in file://*) echo \"$a\" >>\"$STUB_ROOT/urls\" ;; esac; done\n", 1)

	mirror, sums := map[string]string{}, "# koto-version: 9.9.1\n"
	manifest := ""
	for _, a := range sec172AllAssets("9.9.1") {
		body, name := "asset "+a, a[:strings.LastIndex(a, "_")]
		if name == "koto" { // the release's own `koto install`
			body = "#!/bin/sh\necho ran >\"$STUB_ROOT/ran\"\n[ ! -e fcassets/fedora.oci ] || cp fcassets/fedora.oci \"$STUB_ROOT/fedora\"\n[ ! -d voice-assets ] || ls voice-assets >\"$STUB_ROOT/handed\"\n"
		}
		mirror[a+"_x86_64.zst"] = body
		sums += voiceSum(body) + "  " + a + "_x86_64.zst\n"
		if !strings.HasPrefix(name, "koto") {
			name = "fcassets/" + name
		}
		manifest += voiceSum(body) + "  " + name + "\n"
	}
	mirror["koto-voice_9.9.1_x86_64.zst"] = "the helper"
	mirror["koto-voice-model_9.9.1.zst"] = "the model"
	sums += "# voice: " + voiceSum("the helper") + "  koto-voice_9.9.1_x86_64.zst\n" +
		"# voice: " + voiceSum("the model") + "  koto-voice-model_9.9.1.zst\n" +
		"# voice-licenses: " + voiceSum("L") + "  koto-voice-licenses_9.9.1.txt\n"
	if r.sums != nil {
		sums = r.sums(sums)
	}
	if r.cpu == "" {
		r.cpu = voiceTestCPU
	}
	mirror["SHA256SUMS"], mirror["SHA256SUMS.asc"] = sums, "sig"
	fpr := sec172FPR
	writeTree(t, root, map[string]string{"key.asc": "key", "status": sec172Good(), "cpuinfo": r.cpu})
	writeTree(t, filepath.Join(root, "mirror"), mirror)
	if r.signed {
		delete(stubs, "gpg")
		fpr = voiceSign(t, root)
	}
	writeTree(t, filepath.Join(root, "bin"), stubs)
	// A tag that commits voice-assets/ must not get it installed.
	writeTree(t, filepath.Join(root, "clone"), map[string]string{"artifacts.sha256": manifest,
		"voice-assets/planted": "x", "daemon/voice.sha256": r.pins})
	writeTree(t, h.lib, map[string]string{".keep": ""})
	writeTree(t, h.lib, r.lib)
	if r.script == "" {
		r.script = "../install.sh"
	}
	h.sh = func(args ...string) error {
		cmd := exec.Command("sh", append([]string{r.script}, args...)...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no terminal
		cmd.Env = []string{
			"PATH=" + filepath.Join(root, "bin") + ":" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + root,
			"KOTO_BASE_URL=file://" + filepath.Join(root, "mirror"), "KOTO_RELEASE_PUBKEY=" + filepath.Join(root, "key.asc"),
			"KOTO_KEY_FPR=" + fpr, "KOTO_UNIT_FILE=" + filepath.Join(root, "unit"), "KOTO_WEB_LIB=" + h.lib,
			"KOTO_VOICE_LIB=" + filepath.Join(h.lib, "voice"), "KOTO_CPUINFO=" + filepath.Join(root, "cpuinfo"),
			"STUB_ROOT=" + root, "STUB_CLONE=" + filepath.Join(root, "clone"), "STUB_FPR=" + sec172FPR,
			"STUB_GPG_STATUS=" + filepath.Join(root, "status"), fmt.Sprint("STUB_GPG_RC=", r.gpgRC),
		}
		b, err := cmd.CombinedOutput()
		h.out.Write(b)
		return err
	}
	return h
}

// voiceSign signs the mirror's SHA256SUMS with a new key and returns its
// fingerprint.
func voiceSign(t *testing.T, root string) string {
	t.Helper()
	home, err := os.MkdirTemp("", "kg") // short: gpg-agent has a socket in it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", home, "--kill", "all").Run()
		os.RemoveAll(home)
	})
	gpg := func(args ...string) string {
		out, err := exec.Command("gpg", append([]string{"--homedir", home, "--batch", "--quiet", "--pinentry-mode", "loopback", "--passphrase", ""}, args...)...).Output()
		if err != nil {
			t.Fatalf("gpg %v: %v", args, err)
		}
		return string(out)
	}
	gpg("--quick-generate-key", "a test, not koto", "ed25519", "sign", "1d")
	sums := filepath.Join(root, "mirror", "SHA256SUMS")
	gpg("--yes", "--armor", "--detach-sign", "-o", sums+".asc", sums)
	writeTree(t, root, map[string]string{"key.asc": gpg("--armor", "--export")})
	for _, l := range strings.Split(gpg("--with-colons", "--list-keys"), "\n") {
		if f := strings.Split(l, ":"); f[0] == "fpr" {
			return f[9]
		}
	}
	t.Fatal("no fingerprint")
	return ""
}

func voicePlainRun(args ...string) error { return exec.Command(args[0], args[1:]...).Run() }

func (h voiceHost) installer(ran *int) voiceInstaller {
	return voiceInstaller{lib: h.lib, fetch: h.sh,
		run: func(a ...string) error { *ran++; return voicePlainRun(a...) },
		say: func(f string, a ...any) { fmt.Fprintf(h.out, f+"\n", a...) }}
}

func (h voiceHost) files(t *testing.T) string {
	t.Helper()
	if !isThere(filepath.Join(h.lib, "voice")) {
		return ""
	}
	return readTree(t, filepath.Join(h.lib, "voice"))
}

var voiceOldLib = map[string]string{"voice/" + voiceHelperName: "old helper", "voice/" + voiceModelName: "old model"}

func TestVoiceInstallAndRemove(t *testing.T) {
	for name, r := range map[string]voiceRel{
		"nothing there": {},
		"old files":     {lib: voiceOldLib},
		"real gpg":      {signed: true},
	} {
		t.Run(name, func(t *testing.T) {
			if r.signed {
				if _, err := exec.LookPath("gpg"); err != nil {
					if os.Getenv("CI") != "" {
						t.Fatal("no gpg: the signature was not tested")
					}
					t.Skip("no gpg")
				}
			}
			voicePinTo(t, "the helper", "the model")
			h, ran := newVoiceHost(t, r), 0
			v := h.installer(&ran)
			if err := v.install("9.9.1", ""); err != nil {
				t.Fatalf("%v\n%s", err, h.out)
			}
			if got := h.files(t); got != voiceNewFiles {
				t.Errorf("installed:\n%s", got)
			}
			for n, mode := range map[string]os.FileMode{voiceHelperName: 0o755, voiceModelName: 0o644, voiceLicensesName: 0o644, ".": 0o755} {
				if fi, err := os.Stat(filepath.Join(h.lib, "voice", n)); err != nil || fi.Mode().Perm() != mode {
					t.Errorf("%s: %v, want mode %o", n, err, mode)
				}
			}
			if u := h.read("urls"); strings.Contains(u, "guest.img") || !strings.Contains(u, "koto-voice-model") {
				t.Errorf("downloaded:\n%s", u)
			}
			// Again: nothing to do, nothing downloaded.
			ran = 0
			os.Remove(filepath.Join(h.root, "urls"))
			if err := v.install("9.9.1", ""); err != nil || ran != 0 || h.read("urls") != "" {
				t.Errorf("a second install: %v, %d commands, downloaded %q", err, ran, h.read("urls"))
			}
			if err := v.remove(); err != nil || voiceInstalledIn(h.lib) {
				t.Errorf("remove: %v, left:\n%s", err, readTree(t, h.lib))
			}
			ran = 0
			if err := v.remove(); err != nil || ran != 0 {
				t.Errorf("a second remove: %v, %d commands", err, ran)
			}
		})
	}
}

// voiceBadLines are the ways a signed list can be wrong.
func voiceBadLines(t *testing.T) map[string]func(string) string {
	repl := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				t.Fatalf("no %q in %q", old, s)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	zero := strings.Repeat("0", 64)
	return map[string]func(string) string{
		"wrong hash of the helper": repl("# voice: "+voiceSum("the helper"), "# voice: "+zero),
		"wrong hash of the model":  repl("# voice: "+voiceSum("the model"), "# voice: "+zero),
		"missing line":             repl("# voice: ", "# was: "),
		"extra line":               func(s string) string { return s + "# voice: " + zero + "  extra.zst\n" },
		"extra line, not a hash":   func(s string) string { return s + "# voice: x  extra.zst\n" },
		"listed twice":             repl("koto-voice-model_9.9.1.zst", "koto-voice_9.9.1_x86_64.zst"),
		"other version":            repl("koto-voice_9.9.1", "koto-voice_9.9.0"),
		"path in the name":         repl("  koto-voice_9.9.1", "  ../koto-voice_9.9.1"),
	}
}

func TestVoiceInstallRefuses(t *testing.T) {
	type refusal struct {
		rel       voiceRel
		koto      string
		pins      [2]string
		says      string
		downloads string // "" = not even the list, "list" = only that
	}
	cases := map[string]refusal{
		"old release": {rel: voiceRel{sums: func(s string) string { return s[:strings.Index(s, "# voice")] }},
			says: "has no files for voice messages", downloads: "list"},
		"no AVX2":                 {rel: voiceRel{cpu: strings.Replace(voiceTestCPU, " avx2", "", 1)}, says: "AVX2"},
		"no FMA":                  {rel: voiceRel{cpu: strings.Replace(voiceTestCPU, " fma", "", 1)}, says: "FMA"},
		"bad signature":           {rel: voiceRel{gpgRC: 1}, says: "gpg rejected", downloads: "list"},
		"files of another koto":   {pins: [2]string{"the helper", "a newer model"}, says: "not for this koto", downloads: "all"},
		"a development build":     {koto: "9.9.1-3-gabc", says: "development build"},
		"a build without version": {koto: "dev", says: "development build"},
	}
	for name, edit := range voiceBadLines(t) {
		c := refusal{rel: voiceRel{sums: edit}, says: "exactly", downloads: "list"}
		if strings.HasPrefix(name, "wrong hash") {
			c.says, c.downloads = "does not match the signed", "all"
		}
		cases[name] = c
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if c.pins[0] == "" {
				c.pins = [2]string{"the helper", "the model"}
			}
			if c.koto == "" {
				c.koto = "9.9.1"
			}
			voicePinTo(t, c.pins[0], c.pins[1])
			c.rel.lib = voiceOldLib
			h, ran := newVoiceHost(t, c.rel), 0
			err := h.installer(&ran).install(c.koto, "")
			if err == nil || !strings.Contains(h.out.String()+err.Error(), c.says) {
				t.Errorf("err=%v, want a refusal that says %q\n%s", err, c.says, h.out)
			}
			if got := h.files(t); got != voiceOldFiles || ran != 0 {
				t.Errorf("%d commands as root, installed is now:\n%s", ran, got)
			}
			urls := h.read("urls")
			got := map[bool]string{true: "all", false: "list"}[strings.Contains(urls, "koto-voice")]
			if urls == "" {
				got = ""
			}
			if got != c.downloads {
				t.Errorf("downloaded %q, want %q:\n%s", got, c.downloads, urls)
			}
		})
	}
	// A development build can name a release.
	voicePinTo(t, "the helper", "the model")
	h, ran := newVoiceHost(t, voiceRel{}), 0
	if err := h.installer(&ran).install("dev", "9.9.1"); err != nil || h.files(t) != voiceNewFiles {
		t.Errorf("--version: %v\n%s", err, h.out)
	}
}

// Only regular files count, in what install.sh hands over and in what is there.
func TestVoiceFilesNoLinks(t *testing.T) {
	voicePinTo(t, "the helper", "the model")
	for _, n := range []string{voiceHelperName, voiceModelName} {
		root, lib := t.TempDir(), t.TempDir()
		for _, dir := range []string{filepath.Join(root, voiceHandover), filepath.Join(lib, "voice")} {
			writeTree(t, dir, map[string]string{voiceHelperName: "the helper", voiceModelName: "the model"})
			if err := checkVoiceFiles(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir, n), filepath.Join(dir, "real")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("real", filepath.Join(dir, n)); err != nil {
				t.Fatal(err)
			}
			if err := checkVoiceFiles(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
				t.Errorf("%s is a link: %v", n, err)
			}
		}
		if _, _, err := planVoiceUpdate(root, lib); err == nil {
			t.Errorf("koto install takes %s as a link", n)
		}
	}
}

// `koto update`: install.sh of this koto, then the new koto's `koto install`.
func TestVoiceUpdate(t *testing.T) {
	const both = "ggml-base.en-q5_1.bin\nkoto-voice\n"
	pins := voicePinTo(t, "the helper", "the model")
	current := map[string]string{"voice/" + voiceHelperName: "the helper", "voice/" + voiceModelName: "the model"}
	type update struct {
		rel          voiceRel
		handed, says string
		refused      bool
	}
	cases := map[string]update{
		"not installed":  {},
		"old files":      {rel: voiceRel{lib: voiceOldLib}, handed: both, says: "updating them too"},
		"the same files": {rel: voiceRel{lib: current}, says: "the same files"},
		"old release": {rel: voiceRel{lib: voiceOldLib, sums: func(s string) string { return s[:strings.Index(s, "# voice")] }},
			says: "left as they are"},
		"no AVX2": {rel: voiceRel{lib: voiceOldLib, cpu: "flags : fpu\n"}, says: "this CPU cannot run them"},
	}
	for name, edit := range voiceBadLines(t) {
		cases[name] = update{rel: voiceRel{lib: voiceOldLib, sums: edit}, refused: true, says: "nothing was installed"}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			c.rel.pins = pins
			h := newVoiceHost(t, c.rel)
			err := h.sh("--version", "9.9.1", "--yes")
			if (err != nil) != c.refused || !strings.Contains(h.out.String(), c.says) {
				t.Errorf("err=%v, want refused=%v and %q\n%s", err, c.refused, c.says, h.out)
			}
			if got := h.read("handed"); got != c.handed {
				t.Errorf("handed to koto install: %q, want %q", got, c.handed)
			}
			if ran := h.read("ran") != ""; ran == c.refused {
				t.Errorf("koto install ran: %v", ran)
			}
			if fetched := strings.Contains(h.read("urls"), "koto-voice"); fetched != (c.handed != "" || strings.HasPrefix(name, "wrong hash")) {
				t.Errorf("downloaded: %v", fetched)
			}
			if c.refused { // the same list does not stop a host without voice messages
				c.rel.lib = nil
				h := newVoiceHost(t, c.rel)
				if err := h.sh("--version", "9.9.1", "--yes"); err != nil {
					t.Errorf("without voice messages: %v\n%s", err, h.out)
				}
			}
		})
	}
}

func TestPlanVoiceUpdate(t *testing.T) {
	voicePinTo(t, "the helper", "the model")
	good := map[string]string{"voice-assets/" + voiceHelperName: "the helper", "voice-assets/" + voiceModelName: "the model"}
	for name, c := range map[string]struct {
		root, lib map[string]string
		swap, bad bool
		says      string
	}{
		"nothing":           {},
		"handed over":       {root: good, lib: voiceOldLib, swap: true},
		"removed since":     {root: good},
		"other bytes":       {root: map[string]string{"voice-assets/" + voiceHelperName: "x", "voice-assets/" + voiceModelName: "the model"}, lib: voiceOldLib, bad: true},
		"one file missing":  {root: map[string]string{"voice-assets/" + voiceHelperName: "the helper"}, lib: voiceOldLib, bad: true},
		"installed and old": {lib: voiceOldLib, says: "koto voice install"},
		"installed and right": {lib: map[string]string{"voice/" + voiceHelperName: "the helper",
			"voice/" + voiceModelName: "the model"}},
	} {
		root, lib := t.TempDir(), t.TempDir()
		writeTree(t, root, c.root)
		writeTree(t, lib, c.lib)
		dir, notes, err := planVoiceUpdate(root, lib)
		n := strings.Join(notes, "\n")
		if (err != nil) != c.bad || (err == nil && (dir != "") != c.swap) || !strings.Contains(n, c.says) || (c.says == "") != (n == "") {
			t.Errorf("%s: %q, %q, %v", name, dir, n, err)
		}
	}
}

// All or nothing: whichever command fails, and whether or not the run dies
// there, the old set is back or still there, and the next run succeeds.
func TestSwapVoice(t *testing.T) {
	voicePinTo(t, "the helper", "the model")
	setup := func(t *testing.T, old bool) (src string, h voiceHost) {
		src, h = t.TempDir(), voiceHost{lib: filepath.Join(t.TempDir(), "koto")}
		writeTree(t, src, map[string]string{voiceHelperName: "the helper", voiceModelName: "the model"})
		if old {
			writeTree(t, h.lib, voiceOldLib)
		}
		return src, h
	}
	for _, old := range []bool{true, false} {
		want, count := "", 0
		if old {
			want = voiceOldFiles
		}
		src, h := setup(t, old)
		if err := swapVoice(func(a ...string) error { count++; return voicePlainRun(a...) }, src, h.lib); err != nil {
			t.Fatal(err)
		}
		if got := h.files(t); got != voiceNewFiles {
			t.Fatalf("after the swap (old=%v):\n%s", old, got)
		}
		for n := 1; n < count; n++ { // the last one only cleans up
			for _, dies := range []bool{false, true} {
				src, h := setup(t, old)
				i := 0
				err := swapVoice(func(a ...string) error {
					if i++; i == n || (dies && i > n) {
						return errors.New("injected")
					}
					return voicePlainRun(a...)
				}, src, h.lib)
				if err == nil {
					t.Errorf("command %d failed (old=%v), swapVoice did not say so", n, old)
				}
				if got := h.files(t); !dies && got != want {
					t.Errorf("command %d failed (old=%v), left:\n%s", n, old, got)
				}
				// Then a run that fails while it copies: the old set is there.
				_ = swapVoice(func(a ...string) error {
					if a[0] == "install" {
						return errors.New("injected")
					}
					return voicePlainRun(a...)
				}, src, h.lib)
				if got := h.files(t); got != want {
					t.Errorf("died at command %d (old=%v), then a failed run, left:\n%s", n, old, got)
				}
				if err := swapVoice(voicePlainRun, src, h.lib); err != nil || h.files(t) != voiceNewFiles {
					t.Errorf("after a failure at command %d (old=%v): %v\n%s", n, old, err, h.files(t))
				}
			}
		}
	}
	// A copy that went wrong without an error is found before the old set goes.
	src, h := setup(t, true)
	err := swapVoice(func(a ...string) error {
		if strings.HasSuffix(a[len(a)-1], voiceModelName) {
			return os.WriteFile(a[len(a)-1], []byte("half a mod"), 0o644)
		}
		return voicePlainRun(a...)
	}, src, h.lib)
	if err == nil || h.files(t) != voiceOldFiles {
		t.Errorf("a broken copy: %v\n%s", err, h.files(t))
	}
}

// The daemon that runs notices both, and koto-web always has the socket to ask.
func TestVoiceComesAndGoes(t *testing.T) {
	voicePinTo(t, "the helper", "the model")
	src, dir := t.TempDir(), t.TempDir()
	writeTree(t, src, map[string]string{voiceHelperName: "the helper", voiceModelName: "the model"})
	state, err := os.MkdirTemp("", "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(state)
	v := newVoiceServer(state, filepath.Join(dir, "voice"))
	if err := v.start(); err != nil {
		t.Fatal(err)
	}
	defer v.stop()
	voiceWant(t, v, nil, voiceAbsent, "")
	if env := strings.Join((&webSupervisor{voice: v}).env(""), "\n"); !strings.Contains(env, "\nKOTO_VOICE_SOCKET="+v.sock) {
		t.Errorf("koto-web gets no socket:\n%s", env)
	}
	if err := swapVoice(voicePlainRun, src, dir); err != nil {
		t.Fatal(err)
	}
	voiceWant(t, v, nil, voiceOK, "")
	if err := removeVoice(voicePlainRun, dir); err != nil {
		t.Fatal(err)
	}
	voiceWant(t, v, nil, voiceAbsent, "")
}

func TestUninstallRemovesVoice(t *testing.T) {
	if me, err := user.Current(); err != nil || me.Uid == "0" {
		t.Skip("koto uninstall does not run as root")
	}
	lib := t.TempDir()
	writeTree(t, lib, voiceOldLib)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	err = runUninstall(uninstallOpts{stateDir: t.TempDir(), dry: true, lib: lib, ui: newSetupUI(true, true)})
	os.Stdout = stdout
	w.Close()
	out, _ := io.ReadAll(r)
	if want := "sudo rm -rf " + filepath.Join(lib, "voice") + " "; err != nil || !strings.Contains(string(out), want) {
		t.Errorf("%v, want %q in\n%s", err, want, out)
	}
}

// voice/release.sh, which `make dist`, `make release-draft` and `make release`
// run: only the pinned bytes get out, listed exactly as install.sh wants them.
func TestVoiceReleaseCheck(t *testing.T) {
	pins := voicePinTo(t, "the helper", "the model")
	type release struct{ tree, dist string }
	var env []string
	sh := func(r release, args ...string) (string, error) {
		cmd := exec.Command("sh", append([]string{filepath.Join(r.tree, "voice/release.sh")}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	script, err := os.ReadFile("../voice/release.sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	writeTree(t, bin, map[string]string{"zstd": sec172Stubs["zstd"]})
	env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	build := func(t *testing.T) release {
		r := release{t.TempDir(), t.TempDir()}
		writeTree(t, r.tree, map[string]string{"voice/release.sh": string(script), "daemon/voice.sha256": pins,
			"daemon/voice-licenses.txt": "L", "built/" + voiceHelperName: "the helper", "built/" + voiceModelName: "the model"})
		return r
	}
	pack := func(t *testing.T, r release) error {
		if out, err := sh(r, "pack", filepath.Join(r.tree, "built"), r.dist, "v9.9.1", "x86_64"); err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		out, err := sh(r, "lines", r.dist, "v9.9.1", "x86_64")
		if err != nil {
			t.Fatal(out)
		}
		writeTree(t, r.dist, map[string]string{"SHA256SUMS": "# koto-version: 9.9.1\n" + out})
		return nil
	}
	edit := func(name, old, new string) func(*testing.T, release) {
		return func(t *testing.T, r release) {
			b, err := os.ReadFile(filepath.Join(r.dist, name))
			if err != nil || !strings.Contains(string(b), old) {
				t.Fatalf("no %q in %s, %v", old, b, err)
			}
			writeTree(t, r.dist, map[string]string{name: strings.Replace(string(b), old, new, 1)})
		}
	}
	const helper, model = "koto-voice_9.9.1_x86_64.zst", "koto-voice-model_9.9.1.zst"
	other := func(name, was, body string) func(*testing.T, release) { // other bytes, listed correctly
		return func(t *testing.T, r release) {
			writeTree(t, r.dist, map[string]string{name: body})
			edit("SHA256SUMS", voiceSum(was), voiceSum(body))(t, r)
		}
	}
	for name, spoil := range map[string]func(*testing.T, release){
		"":                       func(*testing.T, release) {},
		"no voice lines":         edit("SHA256SUMS", "# voice: ", "# was: "),
		"extra line":             edit("SHA256SUMS", "# voice: ", "# voice: "+voiceSum("x")+"  x.zst\n# voice: "),
		"no licence line":        edit("SHA256SUMS", "# voice-licenses: ", "# was: "),
		"a plain entry":          edit("SHA256SUMS", "# voice: ", voiceSum("x")+"  koto-voice_1_x86_64.zst\n# voice: "),
		"another version":        edit("SHA256SUMS", helper, "koto-voice_9.9.0_x86_64.zst"),
		"changed after the list": edit(helper, "the helper", "a helper"),
		"wrong hash in the list": edit("SHA256SUMS", voiceSum("the helper"), voiceSum("x")),
		"file gone":              func(t *testing.T, r release) { os.Remove(filepath.Join(r.dist, model)) },
		"another helper":         other(helper, "the helper", "a helper"),
		"another model":          other(model, "the model", "a model"),
		"other licence texts":    other("koto-voice-licenses_9.9.1.txt", "L", "none"),
	} {
		t.Run("check "+name, func(t *testing.T) {
			r := build(t)
			if err := pack(t, r); err != nil {
				t.Fatal(err)
			}
			spoil(t, r)
			out, err := sh(r, "check", r.dist, "v9.9.1", "x86_64")
			if (err == nil) != (name == "") {
				t.Errorf("err=%v\n%s", err, out)
			}
		})
	}
	for _, n := range []string{voiceHelperName, voiceModelName} {
		r := build(t)
		writeTree(t, r.tree, map[string]string{"built/" + n: "something else"})
		if err := pack(t, r); err == nil || !strings.Contains(err.Error(), "not the one in daemon/voice.sha256") {
			t.Errorf("packed another %s: %v", n, err)
		}
	}
	// The Makefile runs it at the three places where a release can still stop.
	mk, err := os.ReadFile("../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"dist: ", "release-draft:", "release:"} {
		_, rest, ok := strings.Cut(string(mk), "\n"+target)
		if body, _, _ := strings.Cut(rest, "\n\n"); !ok || !strings.Contains(body, "\t@sh voice/release.sh check $(DIST_DIR)") {
			t.Errorf("make %s does not check the voice assets", strings.Trim(target, ": "))
		}
	}
}
