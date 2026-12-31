package main

// The installer side of the web client's files (docs/web.md): `koto install`
// replaces an installed koto-web and its static folder with the pair
// install.sh verified and left in <clone>/web-assets/. Everything that can be
// refused is refused before the daemon stops; the swap itself runs as root,
// one echoed sudo command at a time, while it is stopped.

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	webHandover    = "web-assets"          // in the clone, written by install.sh
	webHandoverTar = "koto-web-static.tar" // next to koto-web in there
)

// webExecStart matches a unit that serves koto web. install.sh's
// web_installed uses the same pattern: change them together.
var webExecStart = regexp.MustCompile(`(?m)^[ \t]*ExecStart=.*[ \t]--?web([ \t=]|$)`)

// webClientInstalled: does this host have a web client to keep up to date?
func webClientInstalled(unit, lib string) bool {
	return webExecStart.MatchString(unit) ||
		exists(filepath.Join(lib, "koto-web")) || exists(filepath.Join(lib, "web"))
}

// webCustomPaths lists the --web-bin/--web-static values that are not the
// default ones. Those files are the operator's, install never touches them.
func webCustomPaths(w *webConfig) []string {
	if w == nil {
		return nil
	}
	var out []string
	if w.Bin != "" && filepath.Clean(w.Bin) != webDefaultBin {
		out = append(out, "--web-bin "+w.Bin)
	}
	if w.Static != "" && filepath.Clean(w.Static) != webDefaultStatic {
		out = append(out, "--web-static "+w.Static)
	}
	return out
}

// webUpdate is what this install does about the web client: swap in the pair
// in dir ("" = nothing to swap), and tell the operator notes at the very end.
type webUpdate struct {
	dir   string
	notes []string
}

// planWebUpdate decides that, and unpacks and checks the handed-over pair. It
// changes nothing outside root, so an error here leaves the host as it was.
func planWebUpdate(root, lib, unit string, web *webConfig, version string) (webUpdate, error) {
	hand := filepath.Join(root, webHandover)
	handed := exists(hand)
	if !handed && !webClientInstalled(unit, lib) {
		return webUpdate{}, nil
	}
	if custom := webCustomPaths(web); len(custom) > 0 {
		// Both stay: updating only the other half would pair two versions.
		return webUpdate{notes: []string{
			"the web client was NOT updated: the unit uses " + strings.Join(custom, " and ") + ".",
			"Those files are yours, koto install does not touch them. Update both yourself (docs/web.md).",
		}}, nil
	}
	if !handed {
		return webUpdate{notes: webMissingNotes(root, version)}, nil
	}
	if _, err := cloneFile(root, filepath.Join(webHandover, "koto-web")); err != nil {
		return webUpdate{}, fmt.Errorf("%s has no koto-web file: %w", hand, err)
	}
	tarball, err := cloneFile(root, filepath.Join(webHandover, webHandoverTar))
	if err != nil {
		return webUpdate{}, err
	}
	f, err := os.Open(tarball)
	if err != nil {
		return webUpdate{}, err
	}
	defer f.Close()
	if err := untarWeb(f, hand); err != nil {
		return webUpdate{}, fmt.Errorf("%s: %w", webHandoverTar, err)
	}
	return webUpdate{dir: hand}, nil
}

// webMissingNotes: a web client is installed and nobody handed over a new one.
// That is what an update started by koto 1.19.0 or older looks like (`koto
// update` runs the OLD version's install.sh), and `make fetch && make install`.
// Nothing is downloaded here: the koto just installed carries an install.sh
// that fetches and verifies the web client, so that is the command to run.
func webMissingNotes(root, version string) []string {
	manifest, _ := os.ReadFile(filepath.Join(root, "artifacts.sha256"))
	v, ok := parseSemver(version)
	if !ok || v.String() != version || !strings.Contains("\n"+string(manifest), "\n# web: ") {
		return []string{
			"the web client was NOT updated: this build (" + version + ") came without one.",
			"The installed one is as it was. To replace it by hand, see docs/web.md.",
		}
	}
	return []string{
		"the web client was NOT updated, it is still the OLD one. Run this once now:",
		"",
		"    koto update --version " + version + " --reinstall",
		"",
		"It downloads the web client of " + version + ", checks the signature and installs it.",
		"Later updates include the web client.",
	}
}

// untarWeb unpacks the static bundle into dir/web. Strict, because the result
// is copied as root: plain files and folders under web/ only. Owners and modes
// of the archive are ignored.
func untarWeb(r io.Reader, dir string) error {
	if err := os.RemoveAll(filepath.Join(dir, "web")); err != nil {
		return err
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := h.Name
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		// No ".." anywhere, not even inside a name: simple to check, for people
		// and for CodeQL's zip slip rule.
		if strings.Contains(name, "..") {
			return fmt.Errorf("refusing entry %q: it contains \"..\"", h.Name)
		}
		if path.Clean(name) != name || (name != "web" && !strings.HasPrefix(name, "web/")) {
			return fmt.Errorf("refusing entry %q: not a plain path under web/", h.Name)
		}
		dst := filepath.Join(dir, name)
		switch {
		case h.Typeflag == tar.TypeDir:
			err = os.MkdirAll(dst, 0o755)
		case h.Typeflag == tar.TypeReg && name != "web":
			err = untarFile(tr, dst)
		default:
			return fmt.Errorf("refusing entry %q: only plain files and folders are allowed", h.Name)
		}
		if err != nil {
			return err
		}
	}
	if !exists(filepath.Join(dir, "web", "index.html")) {
		return errors.New("no web/index.html in it")
	}
	return nil
}

func untarFile(r io.Reader, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// swapWeb replaces lib/koto-web and lib/web with src's, as a pair: both are
// copied next to the target first, then only renames follow, and a failed one
// puts the old pair back. run executes one command as root (sudoRun).
//
// The old pair waits in lib/.web-old. If a run dies between the renames, the
// next one starts by putting it back.
func swapWeb(run func(args ...string) error, src, lib string) error {
	next, old := filepath.Join(lib, ".web-new"), filepath.Join(lib, ".web-old")
	names := []string{"koto-web", "web"}
	has := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	// restore puts the old pair back: whatever is no longer in .web-new has
	// been placed and goes, then .web-old moves home.
	restore := func() error {
		for _, n := range names {
			cur := filepath.Join(lib, n)
			if has(cur) && !has(filepath.Join(next, n)) {
				if err := run("rm", "-rf", cur); err != nil {
					return err
				}
			}
			if has(filepath.Join(old, n)) {
				if err := run("mv", filepath.Join(old, n), cur); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if err := run("install", "-d", "-m", "0755", lib); err != nil {
		return err
	}
	// A run that died between the renames: something is in .web-old while
	// .web-new still holds a file it did not place.
	if (has(filepath.Join(old, names[0])) || has(filepath.Join(old, names[1]))) &&
		(has(filepath.Join(next, names[0])) || has(filepath.Join(next, names[1]))) {
		if err := restore(); err != nil {
			return fmt.Errorf("restoring the web client an interrupted install left in %s: %w", old, err)
		}
	}
	// Copied by root, so root owns them; the modes are set, not inherited.
	for _, c := range [][]string{
		{"rm", "-rf", next, old},
		{"install", "-d", "-m", "0755", next, old},
		{"install", "-m", "0755", filepath.Join(src, "koto-web"), filepath.Join(next, "koto-web")},
		{"cp", "-R", filepath.Join(src, "web"), filepath.Join(next, "web")},
		{"chmod", "-R", "u=rwX,go=rX", filepath.Join(next, "web")},
	} {
		if err := run(c...); err != nil {
			_ = run("rm", "-rf", next, old)
			return fmt.Errorf("%s: %w", c[0], err)
		}
	}
	for _, n := range names {
		cur := filepath.Join(lib, n)
		var err error
		if has(cur) {
			err = run("mv", cur, filepath.Join(old, n))
		}
		if err == nil {
			err = run("mv", filepath.Join(next, n), cur)
		}
		if err == nil {
			continue
		}
		if uerr := restore(); uerr != nil {
			return fmt.Errorf("%w; putting the old web client back failed too (%v): it is in %s", err, uerr, old)
		}
		_ = run("rm", "-rf", next, old)
		return fmt.Errorf("%w; the old web client is back in place", err)
	}
	_ = run("rm", "-rf", next, old) // leftovers are harmless, the next run clears them
	return nil
}
