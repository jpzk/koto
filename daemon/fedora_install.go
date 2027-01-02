package main

// fedora_install.go: how the Fedora image of a release (docs/images.md, issue
// #328) gets into the state directory with `koto install`.
//
// install.sh brings it into the clone's fcassets/. The one inside koto 1.21.0 and
// older does not know the file and skips it, so when such a koto updates, this
// `koto install` is the first code that does: it then runs its own install.sh,
// which checks the signature of the release like for everything else.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"koto/ociimage"
)

type fedoraPlan struct {
	root, state string                     // the clone, the state directory
	koto        string                     // kotoVersion
	fetch       func(args ...string) error // runs the embedded install.sh
}

// fedoraSrc is what there is to copy ("" = nothing) and to tell at the end.
type fedoraSrc struct {
	src     string
	notes   []string
	cleanup func()
}

func checkFedoraFile(p string) error {
	f, err := ociimage.OpenReleaseFile(p)
	if err == nil {
		f.Close()
	}
	return err
}

// plan runs while nothing has changed yet and the daemon is still up. A file that
// is not the one of this koto is an error. A download that fails is not: the old
// image goes on working and the rest of the update matters more.
func (p fedoraPlan) plan() (fedoraSrc, error) {
	none := fedoraSrc{cleanup: func() {}}
	if ociimage.ReleaseRef() == "" {
		return none, nil // a development build
	}
	rel := filepath.Join("fcassets", ociimage.ReleaseFile)
	switch src, err := cloneFile(p.root, rel); {
	case err == nil:
		none.src = src
		return none, checkFedoraFile(src)
	case !errors.Is(err, fs.ErrNotExist):
		return none, err
	}
	if checkFedoraFile(filepath.Join(p.state, rel)) == nil {
		return none, nil // installed already
	}
	if !isReleaseVersion(p.koto) {
		none.notes = []string{fmt.Sprintf("%s is not in this clone: `make fedora` builds one, until then new groups start from the official image", rel)}
		return none, nil
	}
	fail := func(err error) (fedoraSrc, error) {
		none.notes = []string{
			fmt.Sprintf("the Fedora image of koto %s is missing: %v", p.koto, err),
			"Groups that exist are not affected. Get it with `koto update --reinstall`.",
		}
		return none, nil
	}
	tmp, err := os.MkdirTemp("", "koto-fedora-")
	if err != nil {
		return fail(err)
	}
	fmt.Println("==> the Fedora image for new groups")
	if err = p.fetch("--fedora", tmp, "--version", p.koto); err == nil {
		err = checkFedoraFile(filepath.Join(tmp, rel))
	}
	if err != nil {
		os.RemoveAll(tmp)
		return fail(err)
	}
	return fedoraSrc{src: filepath.Join(tmp, rel), cleanup: func() { os.RemoveAll(tmp) }}, nil
}
