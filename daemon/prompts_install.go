package main

// The prompt files `koto install` puts into <state>/prompts, and who owns
// them:
//
//	global.md    koto. The harness policy; every install refreshes it.
//	operator.md  the operator. Install creates it at most once, while it
//	             migrates an edited global.md, and never writes over it.
//	others       /prompt templates: refreshed while they equal their .dist.
//
// Before the split the operator's text lived in global.md, and one edit kept
// the harness docs of that day through every later upgrade.

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	globalPromptName   = "global.md"
	operatorPromptName = "operator.md"
)

// shippedPromptsFS is the repository's prompts/ (the Makefile refreshes the
// copy, a test compares the two). They come from the binary, which the release
// signature covers, and not from the clone, which it does not.
//
//go:embed installer/prompts/*.md
var shippedPromptsFS embed.FS

func shippedPrompts() fs.FS {
	sub, err := fs.Sub(shippedPromptsFS, "installer/prompts")
	if err != nil {
		panic(err) // a constant, valid path
	}
	return sub
}

// harnessLinesTxt has a hash of every line a published global.md ever had
// (scripts/harness-lines.sh).
//
//go:embed harness_lines.txt
var harnessLinesTxt string

// harnessLineMin: shorter lines ("```sh") say nothing about who wrote them.
const harnessLineMin = 8

func harnessLineHash(l string) (string, bool) {
	l = strings.TrimSpace(l)
	if len(l) < harnessLineMin {
		return "", false
	}
	s := sha256.Sum256([]byte(l))
	return hex.EncodeToString(s[:8]), true
}

// seedPrompts copies the shipped prompts into the state dir.
//
// Every failure in here used to be discarded (audit 2026-09-11 L61): an
// unreadable source directory, an unreadable file, a failed write. The
// daemon then composed its system prompt from whatever survived, and a
// MISSING global.md is indistinguishable from an empty one on that path — so
// an install could report success and hand every group a turn with no harness
// policy at all. Copying a file is not a best-effort nicety here; global.md
// is the policy every guest runs under, so any trouble with it is fatal. The
// templates are advisory and only warn.
func seedPrompts(u *setupUI, src fs.FS, dstDir string) error {
	entries, err := fs.ReadDir(src, ".")
	if err != nil {
		return fmt.Errorf("read the shipped prompts: %w", err)
	}
	for _, e := range entries {
		switch {
		case e.IsDir():
		case e.Name() == operatorPromptName:
			// Never shipped: it is the operator's file, and koto does not
			// speak for the operator.
		case e.Name() == globalPromptName:
			if err := seedGlobalPrompt(u, src, dstDir); err != nil {
				return err
			}
		default:
			if err := seedTemplate(u, src, dstDir, e.Name()); err != nil {
				u.warn("%v", err)
			}
		}
	}
	if gp := filepath.Join(dstDir, globalPromptName); !exists(gp) {
		return fmt.Errorf("%s is missing after the prompt copy — refusing to report a successful install "+
			"(the daemon would run every group with no harness policy)", gp)
	}
	return nil
}

// seedTemplate refreshes a /prompt template unless the operator edited it.
// The .dist copy is how the two are told apart.
func seedTemplate(u *setupUI, src fs.FS, dstDir, name string) error {
	dst := filepath.Join(dstDir, name)
	dist := dst + ".dist"
	shipped, err := fs.ReadFile(src, name)
	if err != nil {
		return err
	}
	cur, curErr := os.ReadFile(dst)
	prev, prevErr := os.ReadFile(dist)
	switch {
	case curErr != nil, prevErr == nil && bytes.Equal(cur, prev):
		if err := os.WriteFile(dst, shipped, 0o644); err != nil {
			return err
		}
	case !bytes.Equal(cur, shipped):
		u.warn("%s differs from the shipped version — keeping yours (compare with %s)",
			dst, filepath.Base(dist))
	}
	// Losing the .dist copy costs an unnecessary "differs" later, no more.
	return os.WriteFile(dist, shipped, 0o644)
}

// seedGlobalPrompt makes <state>/prompts/global.md the shipped file. One that
// was edited is migrated first, in an order that is safe to interrupt at any
// point and to run again:
//
//  1. back up the edited file (a failure stops here, the file untouched)
//  2. create operator.md, when the operator's text is certain
//  3. replace global.md
//  4. record the shipped file as .dist
func seedGlobalPrompt(u *setupUI, src fs.FS, dstDir string) error {
	dst := filepath.Join(dstDir, globalPromptName)
	dist := dst + ".dist"
	shipped, err := fs.ReadFile(src, globalPromptName)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(shipped)) == 0 {
		return fmt.Errorf("the shipped %s is empty — refusing to install it as the harness policy", globalPromptName)
	}
	cur, err := os.ReadFile(dst)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// It may hold the operator's text, so it is not ours to replace.
		return fmt.Errorf("read %s: %w", dst, err)
	}
	missing := err != nil
	base, baseErr := os.ReadFile(dist)

	if !missing && !bytes.Equal(cur, shipped) {
		if baseErr != nil || !bytes.Equal(cur, base) {
			if err := migrateGlobalPrompt(u, dstDir, cur, base, shipped); err != nil {
				return err
			}
		}
		missing = true
	}
	if missing {
		if err := replaceFile(dst, shipped, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
	}
	if baseErr != nil || !bytes.Equal(base, shipped) {
		if err := replaceFile(dist, shipped, 0o644); err != nil {
			// The next install then takes global.md for edited and backs it
			// up once more; nothing is lost.
			u.warn("write %s: %v", dist, err)
		}
	}
	return nil
}

// migrateGlobalPrompt saves the operator's text of an edited global.md (cur).
// It prints before global.md is replaced: an install that dies right after
// must not leave the operator without the message.
func migrateGlobalPrompt(u *setupUI, dstDir string, cur, base, shipped []byte) error {
	dst := filepath.Join(dstDir, globalPromptName)
	op := filepath.Join(dstDir, operatorPromptName)
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(dst); err == nil {
		mode = fi.Mode().Perm() | 0o600
	}
	backup, err := backupPrompt(dst, cur, mode)
	if err != nil {
		return fmt.Errorf("back up the edited %s: %w — it was left as it is, nothing was replaced", dst, err)
	}
	u.warn("%s was edited. It belongs to koto now and every install refreshes it;", dst)
	u.info("your own text belongs in %s.", op)
	u.info("backup of your version: %s", backup)

	byHand := func(why string) {
		u.warn("%s", u.bold("ACTION NEEDED: your edits are NOT active any more — "+why))
		u.hint("Copy your own text from\n  " + backup + "\ninto\n  " + op +
			"\nand leave the koto docs out. It applies from the next message on.")
	}
	text, sure := operatorAdditions(cur, base, shipped)
	if !sure {
		byHand("install cannot tell your text from koto's in this file.")
		return nil
	}
	if len(text) == 0 {
		u.info("only blank lines were added: nothing to move.")
		return nil
	}
	switch err := createFile(op, text, mode); {
	case err == nil:
		u.ok("moved your additions to %s", op)
	case errors.Is(err, fs.ErrExist):
		// An install interrupted after this step finds its own work here.
		if have, rerr := os.ReadFile(op); rerr == nil && bytes.Equal(have, text) {
			u.ok("your additions are in %s", op)
			return nil
		}
		byHand(operatorPromptName + " exists already and was not changed.")
	default:
		return fmt.Errorf("write %s: %w — %s was left as it is", op, err, dst)
	}
	return nil
}

// operatorAdditions is the text the operator put before and after the harness
// text in cur. It is sure only when cur holds base, the .dist copy, whole and
// in one piece, and no added line was ever a harness line.
//
// The second half is for a .dist newer than the file the operator edited:
// installs before the split rewrote .dist and kept the edited file. When the
// newer version only dropped lines at an end, cur still holds .dist whole,
// and the dropped harness lines look like additions.
func operatorAdditions(cur, base, shipped []byte) ([]byte, bool) {
	b := strings.Trim(string(base), "\r\n")
	if strings.TrimSpace(b) == "" {
		return nil, false
	}
	c := string(cur)
	i := strings.Index(c, b)
	if i < 0 {
		return nil, false
	}
	before, after := c[:i], c[i+len(b):]
	if before != "" && !strings.HasSuffix(before, "\n") || after != "" && after[0] != '\n' && !strings.HasPrefix(after, "\r\n") {
		return nil, false // a harness line itself was changed
	}
	harness := map[string]bool{}
	for _, h := range strings.Fields(harnessLinesTxt) {
		harness[h] = true
	}
	for _, l := range strings.Split(b+"\n"+string(shipped), "\n") {
		if h, ok := harnessLineHash(l); ok {
			harness[h] = true
		}
	}
	var parts []string
	for _, p := range []string{before, after} {
		for _, l := range strings.Split(p, "\n") {
			if h, ok := harnessLineHash(l); ok && harness[h] {
				return nil, false
			}
		}
		if strings.TrimSpace(p) != "" {
			parts = append(parts, strings.Trim(p, "\r\n"))
		}
	}
	if len(parts) == 0 {
		return nil, true
	}
	return []byte(strings.Join(parts, "\n\n") + "\n"), true
}

// promptBackupTime is the clock of the backup names; tests set it.
var promptBackupTime = time.Now

// backupPrompt writes data to a new timestamped file beside path and returns
// its name. A backup that already holds data is used as it is: an interrupted
// install that runs again does not pile up copies.
func backupPrompt(path string, data []byte, mode os.FileMode) (string, error) {
	prefix := filepath.Base(path) + ".backup-"
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) || !e.Type().IsRegular() {
			continue
		}
		p := filepath.Join(filepath.Dir(path), e.Name())
		if have, err := os.ReadFile(p); err == nil && bytes.Equal(have, data) {
			return p, nil
		}
	}
	name := path + ".backup-" + promptBackupTime().UTC().Format("20060102T150405Z")
	for n := 1; n <= 100; n++ {
		p := name
		if n > 1 {
			p = fmt.Sprintf("%s-%d", name, n)
		}
		err := createFile(p, data, mode)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("%s: too many backups with this name", name)
}

// createFile writes a new file: whole or not at all, and never over anything
// that exists under the name (fs.ErrExist).
func createFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := writeTemp(path, data, mode)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	// link, unlike rename, refuses an existing name.
	if err := os.Link(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// replaceFile writes path: the old content or the new, never a part.
func replaceFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := writeTemp(path, data, mode)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

func writeTemp(path string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
