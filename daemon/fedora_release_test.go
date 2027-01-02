package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"koto/ociimage"
)

// The Fedora image of a release as the default image (issue #328).

// testRelease writes a release's fedora.oci with one small layer, pins it into
// this koto and puts the converted layer into the store, so that no e2fsprogs
// are needed. It returns the digest of the image.
func testRelease(t *testing.T, osRelease string) string {
	t.Helper()
	l, blob := testGzLayer("etc/os-release", osRelease)
	blobs := map[string][]byte{}
	put := func(b []byte) map[string]any {
		blobs[ociimage.Sha(b)] = b
		return map[string]any{"digest": ociimage.Sha(b), "size": len(b)}
	}
	doc := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	layer := put(blob)
	layer["mediaType"] = "application/vnd.oci.image.layer.v1.tar+gzip"
	m := put(doc(map[string]any{"mediaType": ociimage.MTManifest, "layers": []any{layer}, "config": put(doc(map[string]any{
		"created": "2027-01-02T00:00:00Z", "architecture": "amd64", "os": "linux", "rootfs": map[string]any{"diff_ids": []string{l.DiffID}}}))}))
	dg := m["digest"].(string)
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	add := func(name string, body []byte) {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(body)
	}
	add("oci-layout", []byte("{}"))
	for d, body := range blobs {
		add("blobs/sha256/"+strings.TrimPrefix(d, "sha256:"), body)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	pinFedoraFile(t, b.String(), strings.TrimPrefix(dg, "sha256:"))
	writeTree(t, filepath.Dir(fedoraFilePath()), map[string]string{ociimage.ReleaseFile: b.String()})
	fakeExt4(t, ociimage.LayerFile(fcImagesDir(), l.DiffID), ociimage.LayerLabel(l.DiffID), ociimage.LayerUUID(l.DiffID))
	return dg
}

// noRegistry fails the test when anything is pulled the ordinary way.
func noRegistry(t *testing.T, e *imageTestEnv) {
	e.pull = func(r ociimage.Ref, _ string) (*ociimage.Image, error) {
		t.Errorf("asked a registry for %s", r.Name())
		return nil, errors.New("offline")
	}
}

func releaseVersion(t *testing.T, v string) {
	old := kotoVersion
	kotoVersion = v
	t.Cleanup(func() { kotoVersion = old })
}

func TestDefaultImageComesFromTheReleaseFile(t *testing.T) {
	fcHarness(t)
	e := newImageTestEnv(t)
	noRegistry(t, e)
	releaseVersion(t, "9.9.1")
	dg := testRelease(t, "ID=fedora\n")
	for range 2 {
		name, got, err := ensureDefaultImage(e.imageEnv, t.Logf)
		if err != nil || name != ociimage.FedoraName || got != dg {
			t.Fatalf("ensure = %s %s %v, want fedora %s", name, got, err, dg)
		}
	}
	c, _ := fcImageStore().Load()
	if s := c.Sources[ociimage.FedoraName]; s != "release.koto.invalid/fedora@"+dg {
		t.Errorf("source %q", s)
	}
	// What a picker does, and an update by name: the same image, no registry.
	if err := e.run("update", false, "fedora"); err != nil || !strings.Contains(e.log.String(), "unchanged") {
		t.Errorf("update: %v\n%s", err, e.log.String())
	}
}

func TestChangedReleaseFileIsRefused(t *testing.T) {
	fcHarness(t)
	e := newImageTestEnv(t)
	noRegistry(t, e)
	releaseVersion(t, "9.9.1")
	testRelease(t, "ID=fedora\n")
	good, err := os.ReadFile(fedoraFilePath())
	if err != nil {
		t.Fatal(err)
	}
	write := func(b []byte) {
		if err := os.WriteFile(fedoraFilePath(), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []int{0, len(good) / 2, len(good) - 1} {
		bad := bytes.Clone(good)
		bad[at] ^= 1
		write(bad)
		if _, _, err := ensureDefaultImage(e.imageEnv, t.Logf); err == nil || !strings.Contains(err.Error(), "the file was changed") {
			t.Fatalf("byte %d changed: %v", at, err)
		}
		if c, _ := fcImageStore().Load(); len(c.Names) != 0 || exists(filepath.Join(fcImagesDir(), "blobs")) {
			t.Fatalf("byte %d changed: something of it was taken", at)
		}
	}
	// Gone: a release does not go to Docker Hub instead. With an older image in
	// the catalog new groups get that one.
	if err := os.Remove(fedoraFilePath()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensureDefaultImage(e.imageEnv, t.Logf); err == nil || !strings.Contains(err.Error(), "koto update --reinstall") {
		t.Fatalf("no file: %v", err)
	}
	old := testOfficialFedora(t)
	if _, got, err := ensureDefaultImage(e.imageEnv, t.Logf); err != nil || got != old {
		t.Fatalf("no file, old image: %s %v", got, err)
	}
	write(good)
	if _, got, err := ensureDefaultImage(e.imageEnv, t.Logf); err != nil || got == old {
		t.Fatalf("file back: %s %v", got, err)
	}
}

// testOfficialFedora puts "fedora" into the catalog as koto 1.21.0 did.
func testOfficialFedora(t *testing.T) string {
	t.Helper()
	testCatalogImage(t, ociimage.FedoraName, "x")
	if err := fcImageStore().Update(func(c *ociimage.Catalog) error {
		e := *c.Images[c.Names[ociimage.FedoraName]]
		delete(c.Images, e.Digest)
		e.Digest, e.Ref = fedoraPinnedDigest, ociimage.FedoraRef
		c.Images[e.Digest], c.Names[ociimage.FedoraName] = &e, e.Digest
		c.Sources = map[string]string{ociimage.FedoraName: ociimage.FedoraRef}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	diff := ociimage.Sha([]byte("diff-x"))
	fakeExt4(t, ociimage.LayerFile(fcImagesDir(), diff), ociimage.LayerLabel(diff), ociimage.LayerUUID(diff))
	return fedoraPinnedDigest
}

// An existing group without image= keeps its disk and its image over an update
// of koto, and over the next one too. `koto image apply` moves it, and a
// rollback brings the old disk back.
func TestGroupKeepsItsDiskUntilApply(t *testing.T) {
	fcHarness(t)
	t.Setenv(fcImageAgentEnv, "")
	bin := t.TempDir()
	writeTree(t, bin, map[string]string{"mke2fs": "#!/bin/sh\nexit 0\n"}) // a fresh sys.img is just empty
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	fakeExt4(t, fcGuestPath(), ociimage.GuestLabel, "")
	e := newImageTestEnv(t)
	noRegistry(t, e)
	releaseVersion(t, "9.9.1")
	fcEnsureDefault = func(func(string, ...any)) (string, string, error) { return ensureDefaultImage(e.imageEnv, t.Logf) }

	old := testOfficialFedora(t)
	writeTree(t, vol("tg"), map[string]string{"sys.img": "vim is installed", "sys.digest": old + "\n"})
	writeTree(t, filepath.Dir(groupConfigPath("tg")), map[string]string{"config.json": `{}`})
	boot := func(g, want string) {
		t.Helper()
		p, err := fcImagePlanFor(g, false)
		if err != nil || p == nil || p.Digest != want {
			t.Fatalf("%s boots %+v %v, want %s", g, p, err, want)
		}
	}
	disk := func(want string) {
		t.Helper()
		f, err := os.Open(filepath.Join(vol("tg"), "sys.img"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, 100)) // a fresh one is 4 GB of nothing
		if err != nil || (want == "") == (string(b[:min(len(b), 3)]) == "vim") || (want != "" && string(b) != want) {
			t.Fatalf("sys.img is not %q: %.20q %v", want, b, err)
		}
	}

	// Two updates of koto, each with a new image. The group did not even run
	// between them.
	for _, v := range []string{"ID=fedora\nA=1\n", "ID=fedora\nA=2\n"} {
		dg := testRelease(t, v)
		syncFedoraAtStart(e.imageEnv)
		if c, _ := fcImageStore().Load(); c.Names[ociimage.FedoraName] != dg {
			t.Fatal("the name fedora did not move")
		}
		boot("tg", old)
		disk("vim is installed")
	}
	if b, _ := os.ReadFile(groupConfigPath("tg")); string(b) != `{}` {
		t.Errorf("config.json rewritten: %s", b)
	}
	c, _ := fcImageStore().Load()
	now := c.Names[ociimage.FedoraName]
	writeTree(t, vol("peer"), map[string]string{"workspace.img": ""})
	boot("peer", now) // a new group
	if err := e.run("gc", false); err != nil {
		t.Fatal(err)
	}
	boot("tg", old) // gc leaves its image alone

	if err := e.run("apply", true, "fedora"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.log.String(), "tg: "+ociimage.Short(old)+" -> fedora@"+ociimage.Short(now)) || strings.Contains(e.log.String(), "peer:") {
		t.Errorf("apply says:\n%s", e.log.String())
	}
	boot("tg", now)
	disk("")
	if err := e.run("rollback", false, "tg"); err != nil {
		t.Fatal(err)
	}
	boot("tg", old)
	disk("vim is installed")
}

func TestGroupDefaultBase(t *testing.T) {
	fcHarness(t)
	old := testOfficialFedora(t)
	deb := testCatalogImage(t, "debian", "d")
	for name, c := range map[string]struct {
		cfg, digest, mark string
		noDisk            bool
		want              string
	}{
		"new group":                       {},
		"default since 1.21.0":            {digest: old, want: old},
		"marked":                          {digest: old, mark: old, want: old},
		"has an image by name":            {cfg: `{"image":"fedora","image_digest":"` + old + `"}`, digest: old, mark: old},
		"back from debian":                {cfg: `{"image_prev":"` + deb + `"}`, digest: deb},
		"back from debian over ubuntu":    {cfg: `{"image_prev":"sha256:x"}`, digest: deb},
		"back from fedora by name":        {cfg: `{"image_prev":"` + old + `"}`, digest: old},
		"the same, but it was default":    {cfg: `{"image_prev":"` + old + `"}`, digest: old, mark: old, want: old},
		"default was set to debian":       {digest: deb, mark: deb, want: deb},
		"its disk is gone":                {digest: old, mark: old, noDisk: true},
		"its image is not in the catalog": {digest: "sha256:" + strings.Repeat("0", 64)},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.RemoveAll(vol("tg")); err != nil {
				t.Fatal(err)
			}
			if c.cfg == "" {
				c.cfg = "{}"
			}
			files := map[string]string{"x": ""}
			if c.digest != "" {
				files["sys.digest"] = c.digest + "\n"
			}
			if !c.noDisk {
				files["sys.img"] = "x"
			}
			if c.mark != "" {
				files[sysDefaultFile] = c.mark + "\n"
			}
			writeTree(t, vol("tg"), files)
			var cfg groupConfig
			if err := json.Unmarshal([]byte(c.cfg), &cfg); err != nil {
				t.Fatal(err)
			}
			cat, _ := fcImageStore().Load()
			if got := groupDefaultBase("tg", cfg, cat); got != c.want {
				t.Errorf("stays on %q, want %q", got, c.want)
			}
		})
	}
}

// A fedora the operator chose is not replaced by an update of koto.
func TestOperatorsFedoraStays(t *testing.T) {
	fcHarness(t)
	e := newImageTestEnv(t)
	noRegistry(t, e)
	releaseVersion(t, "9.9.1")
	dg := testRelease(t, "ID=fedora\n")
	own := testCatalogImage(t, ociimage.FedoraName, "own")
	if _, got, err := ensureDefaultImage(e.imageEnv, t.Logf); err != nil || got != own {
		t.Fatalf("ensure = %s %v, want the operator's %s", got, err, own)
	}
	if err := e.run("update", false, "fedora", "release"); err != nil {
		t.Fatal(err)
	}
	if _, got, err := ensureDefaultImage(e.imageEnv, t.Logf); err != nil || got != dg {
		t.Fatalf("ensure = %s %v, want the release's %s", got, err, dg)
	}
}

// The file that fcguest/build-fedora.sh wrote, for real: KOTO_FEDORA_DIR is its
// output directory. Needs e2fsprogs.
func TestRealReleaseFile(t *testing.T) {
	dir := os.Getenv("KOTO_FEDORA_DIR")
	if dir == "" {
		t.Skip("set KOTO_FEDORA_DIR")
	}
	pins, err := os.ReadFile(filepath.Join(dir, "fedora.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	old := ociimage.ReleasePins
	t.Cleanup(func() { ociimage.ReleasePins = old })
	ociimage.ReleasePins = string(pins)
	fcHarness(t)
	e := newImageTestEnv(t)
	noRegistry(t, e)
	releaseVersion(t, "9.9.1")
	if err := os.MkdirAll(fcAssetsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(filepath.Join(dir, ociimage.ReleaseFile), fedoraFilePath()); err != nil {
		t.Fatal(err)
	}
	_, dg, err := ensureDefaultImage(e.imageEnv, t.Logf)
	if err != nil || "@"+dg != ociimage.ReleaseRef()[strings.Index(ociimage.ReleaseRef(), "@"):] {
		t.Fatalf("ensure = %s %v", dg, err)
	}
}
