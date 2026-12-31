package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// The web client in an update (issue #264): install.sh for real against a
// file:// mirror, then the `koto install` half on temp folders.

func webTar(t *testing.T, hs ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range hs {
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		body := ""
		if h.Typeflag == tar.TypeReg {
			body = "new " + h.Name
		}
		h.Size, h.Mode, h.Uid = int64(len(body)), 0o777, 4242
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func goodWebTar(t *testing.T) []byte {
	return webTar(t, tar.Header{Name: "web/", Typeflag: tar.TypeDir}, tar.Header{Name: "web/index.html"},
		tar.Header{Name: "web/icons/", Typeflag: tar.TypeDir}, tar.Header{Name: "web/icons/a.png"})
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// readTree is every file under root as path=content lines (dirs left out).
func readTree(t *testing.T, root string) string {
	t.Helper()
	var out []string
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		out = append(out, rel+"="+string(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

type webRel struct {
	unit     string            // the installed unit's text
	lib      map[string]string // /usr/local/lib/koto
	sums     func(string) string
	manifest func(string) string
	oldKoto  bool // the release's koto install ignores web-assets/
}

// runInstallWeb runs a full install.sh (no terminal, so it ends after `koto
// install`) of release 9.9.1. The release's koto is a script that lists
// web-assets/ in <root>/handed; every fetched URL lands in <root>/urls.
func runInstallWeb(t *testing.T, r webRel) (err error, out, handed, urls string) {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("install.sh is Linux/x86_64 only")
	}
	root := t.TempDir()
	stubs := map[string]string{"git": "#!/bin/sh\nfor d; do :; done\ncp -R \"$STUB_CLONE\" \"$d\"\n"}
	for n, s := range sec172Stubs {
		stubs["../bin/"+n] = s
	}
	stubs["curl"] = strings.Replace(sec172Stubs["curl"], "out=\"\"; url=\"\"\n",
		"out=\"\"; url=\"\"\nfor a; do case \"$a\" in file://*) echo \"$a\" >>\"$STUB_ROOT/urls\" ;; esac; done\n", 1)
	delete(stubs, "../bin/curl")
	writeTree(t, filepath.Join(root, "bin"), stubs)

	koto := "#!/bin/sh\necho ran >\"$STUB_ROOT/ran\"\nls fcassets >\"$STUB_ROOT/assets\"\n[ ! -d web-assets ] || ls web-assets >\"$STUB_ROOT/handed\"\n"
	if !r.oldKoto {
		koto += "rm -rf web-assets\n"
	}
	sum := func(b string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(b))) }
	sums, manifest, mirror := "# koto-version: 9.9.1\n", "", map[string]string{}
	for _, a := range sec172AllAssets("9.9.1") {
		body, name := "asset "+a, a[:strings.LastIndex(a, "_")]
		if name == "koto" {
			body = koto
		}
		mirror[a+"_x86_64.zst"] = body
		sums += sum(body) + "  " + a + "_x86_64.zst\n"
		if !strings.HasPrefix(name, "koto") {
			name = "fcassets/" + name
		}
		manifest += sum(body) + "  " + name + "\n"
	}
	static := string(goodWebTar(t))
	mirror["koto-web_9.9.1_x86_64.zst"] = "bridge"
	mirror["koto-web-static_9.9.1.tar.zst"] = static
	sums += "# web: " + sum("bridge") + "  koto-web_9.9.1_x86_64.zst\n# web: " + sum(static) + "  koto-web-static_9.9.1.tar.zst\n"
	manifest += "# web: " + sum("bridge") + "  koto-web\n# web: " + sum(static) + "  koto-web-static_9.9.1.tar\n"
	if r.sums != nil {
		sums = r.sums(sums)
	}
	if r.manifest != nil {
		manifest = r.manifest(manifest)
	}
	mirror["SHA256SUMS"], mirror["SHA256SUMS.asc"] = sums, "sig"
	writeTree(t, filepath.Join(root, "mirror"), mirror)
	// A tag that commits web-assets/ or fcassets/ must not get them installed.
	writeTree(t, filepath.Join(root, "clone"), map[string]string{"artifacts.sha256": manifest, "web-assets/planted": "x", "fcassets/rootfs.img": "x"})
	writeTree(t, root, map[string]string{"key.asc": "key", "status": sec172Good(), "unit": r.unit, "urls": "", "lib/.keep": ""})
	writeTree(t, filepath.Join(root, "lib"), r.lib)

	cmd := exec.Command("sh", "../install.sh", "--version", "9.9.1", "--yes")
	// No controlling terminal, or install.sh would go on to the real
	// /usr/local/bin/koto setup.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = []string{
		"PATH=" + filepath.Join(root, "bin") + ":" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + root,
		"KOTO_BASE_URL=file://" + filepath.Join(root, "mirror"), "KOTO_RELEASE_PUBKEY=" + filepath.Join(root, "key.asc"),
		"KOTO_KEY_FPR=" + sec172FPR, "KOTO_UNIT_FILE=" + filepath.Join(root, "unit"), "KOTO_WEB_LIB=" + filepath.Join(root, "lib"),
		"STUB_ROOT=" + root, "STUB_CLONE=" + filepath.Join(root, "clone"),
		"STUB_FPR=" + sec172FPR, "STUB_GPG_STATUS=" + filepath.Join(root, "status"), "STUB_GPG_RC=0",
	}
	b, err := cmd.CombinedOutput()
	h, _ := os.ReadFile(filepath.Join(root, "handed"))
	u, _ := os.ReadFile(filepath.Join(root, "urls"))
	if ran := exists(filepath.Join(root, "ran")); ran != (err == nil) {
		t.Errorf("koto install ran: %v, but install.sh returned %v\n%s", ran, err, b)
	}
	if a, _ := os.ReadFile(filepath.Join(root, "assets")); err == nil && string(a) != "firecracker\nguest.img\nvmlinux\n" {
		t.Errorf("koto install was handed these assets: %q, want the signed ones only", a)
	}
	return err, string(b), string(h), string(u)
}

const webTestUnit = "[Service]\nExecStart=/usr/local/bin/koto daemon --web 127.0.0.1:7414\n"

func TestInstallShHandsOverTheWebClient(t *testing.T) {
	const both = "koto-web\nkoto-web-static.tar\n"
	cut := func(prefix string) func(string) string {
		return func(s string) string {
			var keep []string
			for _, l := range strings.Split(s, "\n") {
				if !strings.HasPrefix(l, prefix) {
					keep = append(keep, l)
				}
			}
			return strings.Join(keep, "\n")
		}
	}
	for name, c := range map[string]struct {
		rel    webRel
		handed string
		says   string
	}{
		"unit has --web":       {webRel{unit: webTestUnit}, both, "updating it too"},
		"only the binary":      {webRel{lib: map[string]string{"koto-web": "old"}}, both, ""},
		"only the folder":      {webRel{lib: map[string]string{"web/index.html": "old"}}, both, ""},
		"none installed":       {webRel{unit: webUnitExampleComment + "\nExecStart=/usr/local/bin/koto daemon\n"}, "", ""},
		"release without one":  {webRel{unit: webTestUnit, sums: cut("# web:")}, "", "left as it is"},
		"manifest without one": {webRel{unit: webTestUnit, manifest: cut("# web:")}, both, ""},
		"older koto install":   {webRel{unit: webTestUnit, oldKoto: true}, both, "does not install the web client itself"},
	} {
		t.Run(name, func(t *testing.T) {
			err, out, handed, urls := runInstallWeb(t, c.rel)
			if err != nil || handed != c.handed || !strings.Contains(out, c.says) {
				t.Errorf("err=%v handed=%q, want %q and output saying %q\n%s", err, handed, c.handed, c.says, out)
			}
			if fetched := strings.Contains(urls, "koto-web"); fetched != (c.handed != "") {
				t.Errorf("web assets fetched: %v\n%s", fetched, urls)
			}
		})
	}
}

func TestInstallShRefusesABadWebClient(t *testing.T) {
	repl := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				t.Fatalf("no %q in %q", old, s)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	wrong := "# web: " + strings.Repeat("0", 64)
	bridge := fmt.Sprintf("# web: %x", sha256.Sum256([]byte("bridge")))
	for name, r := range map[string]webRel{
		"wrong hash":          {sums: repl(bridge, wrong)},
		"wrong manifest hash": {manifest: repl(bridge, wrong)},
		"other version":       {sums: repl("koto-web_9.9.1", "koto-web_9.9.0")},
		"path in the name":    {sums: repl("  koto-web_9.9.1", "  ../koto-web_9.9.1")},
		"one missing":         {sums: repl("# web: ", "# was: ")},
		"one too many":        {sums: func(s string) string { return s + wrong + "  extra.zst\n" }},
		"listed twice":        {sums: repl("koto-web-static_9.9.1.tar.zst", "koto-web_9.9.1_x86_64.zst")},
	} {
		t.Run(name, func(t *testing.T) {
			r.unit = webTestUnit
			if err, out, _, _ := runInstallWeb(t, r); err == nil || !strings.Contains(out, "nothing was installed") {
				t.Errorf("err=%v, want a refusal\n%s", err, out)
			}
			// The same release is fine for a host without a web client.
			r.unit = ""
			if r.sums != nil {
				if err, out, _, _ := runInstallWeb(t, r); err != nil {
					t.Errorf("refused without a web client: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestUntarWeb(t *testing.T) {
	idx := tar.Header{Name: "web/index.html"}
	for name, hs := range map[string][]tar.Header{
		"absolute":        {idx, {Name: "/web/x"}},
		"dotdot":          {idx, {Name: "web/../../x"}},
		"leading dotdot":  {idx, {Name: "../web/x"}},
		"outside web":     {idx, {Name: "koto-web"}},
		"web prefix only": {idx, {Name: "webx/a"}},
		"symlink":         {idx, {Name: "web/l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
		"hard link":       {idx, {Name: "web/l", Typeflag: tar.TypeLink, Linkname: "web/index.html"}},
		"device":          {idx, {Name: "web/d", Typeflag: tar.TypeChar}},
		"web is a file":   {{Name: "web"}},
		"file twice":      {idx, idx},
		"no index.html":   {{Name: "web/a"}},
	} {
		dir := filepath.Join(t.TempDir(), "in")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := untarWeb(bytes.NewReader(webTar(t, hs...)), dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if got := readTree(t, filepath.Dir(dir)); strings.Contains(got, "x=") {
			t.Errorf("%s: wrote %q", name, got)
		}
	}
}

func TestPlanWebUpdate(t *testing.T) {
	const manifest = "# web: 00  koto-web\n"
	handed := map[string]string{"web-assets/koto-web": "bridge", "web-assets/koto-web-static.tar": string(goodWebTar(t))}
	const command = "    koto update --version 1.19.1 --reinstall"
	for name, c := range map[string]struct {
		root, lib map[string]string
		unit      string
		web       *webConfig
		version   string
		swap      bool
		says      string
	}{
		"nothing installed":     {version: "1.19.1"},
		"1.19.0 to 1.19.1":      {unit: webTestUnit, version: "1.19.1", says: command},
		"files, no unit flag":   {lib: map[string]string{"web/index.html": ""}, version: "1.19.1", says: command},
		"development build":     {unit: webTestUnit, version: "1.19.1-3-gabc", says: "docs/web.md"},
		"handed over":           {root: handed, unit: webTestUnit, version: "1.19.1", swap: true},
		"custom binary":         {root: handed, unit: webTestUnit, web: &webConfig{Bin: "/opt/koto-web"}, says: "--web-bin /opt/koto-web"},
		"custom folder":         {root: handed, unit: webTestUnit, web: &webConfig{Static: "/opt/web"}, says: "--web-static /opt/web"},
		"default paths spelled": {root: handed, unit: webTestUnit, web: &webConfig{Bin: webDefaultBin, Static: webDefaultStatic + "/"}, swap: true},
	} {
		root, lib := t.TempDir(), t.TempDir()
		writeTree(t, root, map[string]string{"artifacts.sha256": manifest})
		writeTree(t, root, c.root)
		writeTree(t, lib, c.lib)
		got, err := planWebUpdate(root, lib, c.unit, c.web, c.version)
		notes := strings.Join(got.notes, "\n")
		if err != nil || (got.dir != "") != c.swap || !strings.Contains(notes, c.says) || (c.says == "") != (notes == "") {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}

	root := t.TempDir()
	writeTree(t, root, map[string]string{"web-assets/koto-web": "b", "web-assets/koto-web-static.tar": "not a tar, not a tar"})
	if got, err := planWebUpdate(root, t.TempDir(), webTestUnit, nil, "1.19.1"); err == nil {
		t.Errorf("a broken archive was accepted: %+v", got)
	}
}

func TestSwapWeb(t *testing.T) {
	plain := func(args ...string) error {
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Logf("%v: %v %s", args, err, out)
		}
		return err
	}
	const oldPair = "koto-web=old\nweb/index.html=old\nweb/stale.js=old"
	const newPair = "koto-web=bridge\nweb/icons/a.png=new web/icons/a.png\nweb/index.html=new web/index.html"
	setup := func(t *testing.T, old bool) (src, lib string) {
		src, lib = t.TempDir(), filepath.Join(t.TempDir(), "koto")
		writeTree(t, src, map[string]string{"koto-web": "bridge"})
		if err := untarWeb(bytes.NewReader(goodWebTar(t)), src); err != nil {
			t.Fatal(err)
		}
		if old {
			writeTree(t, lib, map[string]string{"koto-web": "old", "web/index.html": "old", "web/stale.js": "old"})
		}
		return src, lib
	}
	for _, old := range []bool{true, false} {
		want, count := "", 0
		if old {
			want = oldPair
		}
		src, lib := setup(t, old)
		if err := swapWeb(func(a ...string) error { count++; return plain(a...) }, src, lib); err != nil {
			t.Fatal(err)
		}
		if got := readTree(t, lib); got != newPair {
			t.Fatalf("after the swap (old=%v):\n%s", old, got)
		}
		for p, mode := range map[string]os.FileMode{"koto-web": 0o755, "web": 0o755, "web/index.html": 0o644, "web/icons": 0o755} {
			if fi, err := os.Stat(filepath.Join(lib, p)); err != nil || fi.Mode().Perm() != mode {
				t.Errorf("%s: %v, %v; want mode %o", p, fi.Mode(), err, mode)
			}
		}
		// Any one command but the first (nothing there yet) and the last
		// (only cleans up) fails: the old state is back. All from there on
		// fail, the restore too, as if the run had died: the next run ends
		// with the new pair whole, or with the old one if it fails as well.
		for n := 2; n < count; n++ {
			for _, dies := range []bool{false, true} {
				src, lib := setup(t, old)
				i := 0
				err := swapWeb(func(a ...string) error {
					if i++; i == n || (dies && i > n) {
						return errors.New("injected")
					}
					return plain(a...)
				}, src, lib)
				if err == nil {
					t.Errorf("command %d failed (old=%v), swapWeb did not say so", n, old)
				}
				if !dies {
					if got := readTree(t, lib); got != want {
						t.Errorf("command %d failed (old=%v), left:\n%s", n, old, got)
					}
					continue
				}
				_ = swapWeb(func(a ...string) error {
					if a[0] == "cp" {
						return errors.New("injected")
					}
					return plain(a...)
				}, src, lib)
				// With no old pair there is nothing to put back.
				if got := readTree(t, lib); old && got != want {
					t.Errorf("died at command %d (old=%v), then a failed run, left:\n%s", n, old, got)
				}
				if err := swapWeb(plain, src, lib); err != nil || readTree(t, lib) != newPair {
					t.Errorf("died at command %d (old=%v), then a good run: %v\n%s", n, old, err, readTree(t, lib))
				}
			}
		}
	}
}

func TestUpdateReinstall(t *testing.T) {
	for _, c := range []struct {
		installed, target string
		update            bool
	}{
		{"1.19.1", "1.19.1", true},
		{"1.19.1", "1.19.2", true},
		{"1.19.1", "1.19.0", false},
		{"1.19.1", "nightly", false},
	} {
		if v := updateReinstall(updateDecide(c.installed, c.target, false), c.installed, c.target); v.update != c.update {
			t.Errorf("%s -> %s: %+v", c.installed, c.target, v)
		}
	}
}
