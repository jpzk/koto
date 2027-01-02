package ociimage

// The Fedora image that comes with a koto release (docs/images.md): one file,
// fedora.oci, an OCI archive with the official Fedora and all updates of the
// day the release was built. It is the default image, so setting that up needs
// no registry.
//
// What makes the file trustworthy is compiled into koto: fedora.sha256 has the
// hash of the file and the digest of the image in it. A build without these
// lines (a development build) has no image of its own and uses FedoraRef.

import (
	"archive/tar"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ReleaseFile is the name of the image file, in the release and in fcassets/.
const ReleaseFile = "fedora.oci"

// releaseHost is the registry in the reference of a release image. There is no
// such registry: .invalid never resolves (RFC 2606). So an older koto that finds
// the reference in the catalog cannot pull a stranger's image with it.
const releaseHost = "release.koto.invalid"

// ReleasePins is fedora.sha256. Only tests change it.
//
//go:embed fedora.sha256
var ReleasePins string

func releasePin(name string) string {
	for _, l := range strings.Split(ReleasePins, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[1] == name && ValidDigest("sha256:"+f[0]) {
			return f[0]
		}
	}
	return ""
}

// ReleaseRef is the reference of this koto's own Fedora image, "" when it has none.
func ReleaseRef() string {
	if releasePin(ReleaseFile) == "" || releasePin("manifest") == "" {
		return ""
	}
	return releaseHost + "/" + FedoraName + "@sha256:" + releasePin("manifest")
}

// IsRelease says whether r names the image of a koto release, this or another.
func (r Ref) IsRelease() bool { return r.Host == releaseHost }

// oldFedoraRefs are the FedoraRef of earlier koto versions.
var oldFedoraRefs = []string{
	"docker.io/library/fedora@sha256:be9d65e2344d805cc11114319c685ecaa96b6d9b4350a0a6460cdb931babbd19",
}

// IsKotoFedora says whether ref is a Fedora that some koto version chose as its
// default image, and not one of the operator's.
func IsKotoFedora(ref string) bool {
	if ref == FedoraRef {
		return true
	}
	for _, r := range oldFedoraRefs {
		if ref == r {
			return true
		}
	}
	r, err := ParseRef(ref)
	return err == nil && r.IsRelease()
}

// CheckReleaseFile holds f to the hash that is compiled into this koto.
func CheckReleaseFile(f io.Reader) error {
	want := releasePin(ReleaseFile)
	if want == "" {
		return errors.New("this koto has no Fedora image of its own")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s has sha256 %s, this koto wants %s: the file was changed or is from another release", ReleaseFile, got, want)
	}
	return nil
}

// OpenReleaseFile opens the image file at p and checks it. Its directory may be
// a clone, so a link is refused.
func OpenReleaseFile(p string) (*os.File, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	if err = CheckReleaseFile(f); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// ImportRelease puts the blobs of the image file at p into the store at root,
// each one under its digest and checked against it. Pull then finds all of them
// there and asks no registry.
func ImportRelease(p, root string) error {
	f, err := OpenReleaseFile(p)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %w", ReleaseFile, err)
		}
		if n > 2*MaxLayers {
			return fmt.Errorf("%s: too many entries", ReleaseFile)
		}
		dg := "sha256:" + filepath.Base(h.Name)
		if h.Typeflag != tar.TypeReg || !ValidDigest(dg) {
			continue // index.json, oci-layout: the digests are known already
		}
		if h.Size > MaxBlob {
			return fmt.Errorf("%s: blob %s is too large", ReleaseFile, dg)
		}
		if err := importBlob(tr, root, dg); err != nil {
			return fmt.Errorf("%s: %w", ReleaseFile, err)
		}
	}
	if !VerifyFile(BlobPath(root, "sha256:"+releasePin("manifest")), "sha256:"+releasePin("manifest")) {
		return fmt.Errorf("%s does not hold the image this koto wants", ReleaseFile)
	}
	return nil
}

func importBlob(r io.Reader, root, dg string) error {
	dst := BlobPath(root, dg)
	if VerifyFile(dst, dg) {
		TouchCached(dst)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".part-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone after the rename
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != dg {
		return fmt.Errorf("blob %s: sha256 mismatch, rejected", dg)
	}
	if err := os.Chmod(tmp.Name(), 0o444); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
