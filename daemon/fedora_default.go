package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"koto/ociimage"
)

// The default base image. Since guest.img, a group with no image= (or an
// empty one) no longer boots the monolithic rootfs: it boots the catalog's
// default name (ociimage.Catalog.DefaultImage, "fedora" unless the operator
// set another) through the OCI image path, with guest.img as vda. The
// group's config.json is not rewritten, so a 1.8.0 rollback still sees a
// no-image group and boots it on rootfs.img.
//
// "fedora" is the image that came with the koto release (ociimage/release.go,
// issue #328). With each release the catalog name moves to the new one, for new
// groups. A group that has a disk made on an older default stays there, with its
// packages, until `koto image apply` (groupDefaultBase).

// fedoraFilePath is where `koto install` puts the release's Fedora image.
func fedoraFilePath() string { return filepath.Join(fcAssetsDir(), ociimage.ReleaseFile) }

// isReleaseVersion: v is exactly a release, not a build from somewhere after it.
func isReleaseVersion(v string) bool {
	r, ok := parseSemver(v)
	return ok && r.String() == strings.TrimPrefix(v, "v")
}

// fedoraRef is where "fedora" comes from: the image of this release. Only a
// development build that lacks the file takes the official one from the registry.
func fedoraRef() string {
	r := ociimage.ReleaseRef()
	if r == "" || (!fileExists(fedoraFilePath()) && !isReleaseVersion(kotoVersion)) {
		return ociimage.FedoraRef
	}
	return r
}

// pullRelease is imageFetch's pull for the reference of a release image: from
// the file, never from a registry.
func pullRelease(cl *ociimage.Client, r ociimage.Ref, root string) (*ociimage.Image, error) {
	if r.Pinned(r.Digest) == ociimage.ReleaseRef() {
		err := ociimage.ImportRelease(fedoraFilePath(), root)
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s is missing, the Fedora image of koto %s: `koto update --reinstall` brings it", fedoraFilePath(), kotoVersion)
		}
		if err != nil {
			return nil, err
		}
	}
	img, err := cl.Pull(r, root) // everything is in the store already
	if err != nil {
		return nil, fmt.Errorf("the image of a koto release is not in any registry: %w", err)
	}
	return img, nil
}

// syncFedora moves the catalog name "fedora" to the image of this release, or
// adds it. A fedora that the operator chose stays. Call with defaultImageMu held.
func syncFedora(env imageEnv, out func(string, ...any)) error {
	ref := fedoraRef()
	if r, err := ociimage.ParseRef(ref); err != nil || !r.IsRelease() {
		return err
	}
	c, err := env.store.Load()
	if err != nil {
		return err
	}
	dg, have := c.Names[ociimage.FedoraName]
	if strings.HasSuffix(ref, "@"+dg) || (!have && c.DefaultImage() != ociimage.FedoraName) {
		return nil
	}
	if src := fedoraSource(c); have && !ociimage.IsKotoFedora(src) {
		out("the image fedora is %s, set by the operator: it stays (koto image update fedora release takes the one of koto %s)", src, kotoVersion)
		return nil
	}
	out("default image fedora: taking the one of koto %s from %s", kotoVersion, fedoraFilePath())
	return imageFetch(env, ociimage.FedoraName, ref, have, out)
}

// fedoraSource is the reference "fedora" was added or updated from.
func fedoraSource(c *ociimage.Catalog) string {
	if s := c.Sources[ociimage.FedoraName]; s != "" {
		return s
	}
	if e, ok := c.Lookup(ociimage.FedoraName); ok { // not recorded by old versions
		return e.Ref
	}
	return ""
}

// fedoraInCatalog is the digest of "fedora", "" when the catalog has none.
func fedoraInCatalog(env imageEnv) string {
	c, err := env.store.Load()
	if err != nil {
		return ""
	}
	return c.Names[ociimage.FedoraName]
}

// syncFedoraAtStart runs once per daemon start, in the background, so that the
// first new group after an update does not have to wait for it.
func syncFedoraAtStart(env imageEnv) {
	defaultImageMu.Lock()
	defer defaultImageMu.Unlock()
	if err := syncFedora(env, func(f string, a ...any) { emitLogf("image", "info", f, a...) }); err != nil {
		emitLogf("image", "warn", "the Fedora image of this release cannot be used: %v", err)
	}
}

// sysDefaultFile is next to a group's sys.img: the digest of the image it booted
// last as the default. It tells that disk from one of an image the group had by
// name.
const sysDefaultFile = "sys.default"

func markDefaultDisk(g, dg string) error {
	p := filepath.Join(vol(g), sysDefaultFile)
	if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == dg {
		return nil
	}
	tmp := p + ".part"
	if err := os.WriteFile(tmp, []byte(dg+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// markDefaultDisks marks the disks that were made on dg by groups without
// image=, before the default moves on. Those groups stay on dg.
func markDefaultDisks(groups []string, dg string) error {
	for _, g := range groups {
		if loadGroupConfig(g).str(cfgImage) == "" && ociimage.SysReady(vol(g), dg) {
			if err := markDefaultDisk(g, dg); err != nil {
				return fmt.Errorf("group %s: %w", g, err)
			}
		}
	}
	return nil
}

// groupDefaultBase is the image a group without image= stays on: the one its
// sys.img was made from, if that was the default image. "" means the group takes
// the current default: it is new, or it came back from an image it had by name.
func groupDefaultBase(g string, cfg groupConfig, c *ociimage.Catalog) string {
	dg := ociimage.SysDigest(vol(g))
	e, ok := c.ByDigest(dg)
	if cfg.str(cfgImage) != "" || !ok || !ociimage.SysReady(vol(g), dg) {
		return ""
	}
	if b, err := os.ReadFile(filepath.Join(vol(g), sysDefaultFile)); err == nil && strings.TrimSpace(string(b)) == dg {
		return dg
	}
	// No mark: a disk of an older koto.
	if ociimage.IsKotoFedora(e.Ref) && cfg.str(cfgImagePrev) != dg {
		return dg
	}
	return ""
}

// baseName is a catalog name for dg, for the log and /etc/koto/image.
func baseName(c *ociimage.Catalog, dg string) string {
	if n := c.NamesFor(dg); len(n) > 0 {
		return n[0]
	}
	return ociimage.FedoraName
}

// defaultImageMu serialises the first-boot add, so two groups booting at
// once pull the base once.
var defaultImageMu sync.Mutex

// ensureDefaultImage returns the catalog name and digest a new group without
// image= boots. When that is fedora, it is the image of this release (syncFedora),
// and a development build adds the digest-pinned ociimage.FedoraRef exactly like
// `koto image add fedora`. Any other default name must already be in the
// catalog: the operator put it there.
func ensureDefaultImage(env imageEnv, out func(string, ...any)) (name, digest string, err error) {
	defaultImageMu.Lock()
	defer defaultImageMu.Unlock()
	look := func() (string, string, bool, error) {
		c, err := env.store.Load()
		if err != nil {
			return "", "", false, err
		}
		n := c.DefaultImage()
		dg, ok := c.Names[n]
		return n, dg, ok, nil
	}
	serr := syncFedora(env, out)
	name, dg, ok, err := look()
	if err != nil {
		return "", "", fmt.Errorf("image catalog: %w", err)
	}
	if ok {
		if serr != nil {
			out("WARNING: the Fedora image of this release cannot be used, staying on the one from before: %v", serr)
		}
		return name, dg, nil
	}
	if name != ociimage.FedoraName {
		return "", "", fmt.Errorf("default image %q is not in the catalog (koto image ls)", name)
	}
	if err = serr; err == nil {
		out("default image %s is not in the catalog yet: adding %s", name, ociimage.FedoraRef)
		err = imageFetch(env, name, ociimage.FedoraRef, false, out)
	}
	if err != nil {
		return "", "", fmt.Errorf("add default image %s: %w (then: koto image add %s)", name, err, name)
	}
	name, dg, ok, err = look()
	if err != nil {
		return "", "", fmt.Errorf("image catalog: %w", err)
	}
	if !ok {
		return "", "", fmt.Errorf("default image %s vanished from the catalog after add", name)
	}
	return name, dg, nil
}
