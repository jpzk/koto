package main

// `koto install` — INTEGRATION, the middle of three stages. Acquisition comes
// before it (`make fetch` downloads the artifacts, `make build` builds them
// from source) and configuration after it (`koto setup`, the wizard). This
// stage turns acquired artifacts into an installed system: a state directory
// that outlives the clone, the binaries on PATH, /etc/koto/koto.env, and a
// systemd service that brings the daemon up at boot.
//
// It builds nothing and configures nothing. In particular it does not START
// the daemon on a fresh install: the daemon cannot come up without the TLS
// material `koto setup` mints, so the unit is enabled and left stopped, and
// the wizard performs the first start. An upgrade, which already has its
// credentials, restarts as before.
//
// The state directory MIRRORS THE CLONE'S LAYOUT exactly (groups/ creds/
// fcassets/ prompts/ run/ groups.json …). That is the whole trick behind
// KOTO_HOME being a single env var: installed mode and dev mode differ only
// in which directory the daemon points at, so there is no second layout to
// maintain, no migration to write, and a state dir can be inspected with the
// same commands as a clone.
//
// Every privileged action is a discrete `sudo` exec, echoed before it runs,
// so the operator can see exactly what is being changed as root: three writes
// (/usr/local/bin/koto, /etc/koto/koto.env, the unit) plus systemctl calls.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"koto/ociimage"
)

const (
	defaultStateDir = "/var/lib/koto"
	envFilePath     = "/etc/koto/koto.env"
	unitPath        = "/etc/systemd/system/koto.service"
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// hostCPUs is the fleet-wide CPU ceiling, in whole cores. Default nproc-1 so
// the host stays responsive whatever the fleet does; "0" means unlimited.
// Rendered into the unit as CPUQuota (installCPUQuota) — the host counterpart
// of what podman --cpus used to do.
func hostCPUs() string {
	v := os.Getenv("KOTO_HOST_CPUS")
	if v == "0" {
		return ""
	}
	if v != "" {
		return v
	}
	n := runtime.NumCPU() - 1
	if n < 1 {
		n = 1
	}
	return strconv.Itoa(n)
}

type installOpts struct {
	stateDir string
	root     string // the clone
	// migrateClone opts in to moving the clone's creds/ and daemon state
	// into the state dir. Off by default: the clone is not trusted input.
	migrateClone bool
	// web is the --web* flag set for the unit's ExecStart (web_install.go);
	// nil keeps what an installed unit already has. noWeb drops it.
	web   *webConfig
	noWeb bool
	ui    *setupUI
	ctx   *setupCtx
}

func installUsage() {
	fmt.Fprintln(os.Stderr, `usage: koto install [flags]

Installs koto as a systemd service running directly on the host: creates the
state directory, installs the koto and koto-tui binaries, writes
/etc/koto/koto.env and the unit, and starts the service. No container is
involved at runtime. Re-running upgrades in place (config and state are
preserved).

flags:
  -state DIR   state directory (default /var/lib/koto)
  -y           accept defaults, never prompt
  -web ADDR    serve koto web from the daemon (also -web-allow-host,
               -web-pair-url, -web-shell, -web-tls-cert/-web-tls-key,
               -web-static, -web-bin: see koto daemon -h). Written into
               the unit's ExecStart; kept across upgrades.
  -no-web      remove koto web from an installed unit
  -migrate-clone
               move creds/ and daemon state (groups, groups.json,
               schedules.json, goals.json, metrics.jsonl) from THIS checkout
               into the state dir. Only for your own dev checkout: a
               release clone is not signature-checked, so it is never
               trusted for creds or state by default.`)
}

func installMain(args []string) {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	fs.Usage = installUsage
	state := fs.String("state", defaultStateDir, "state directory")
	assumeYes := fs.Bool("y", false, "accept defaults")
	noColor := fs.Bool("no-color", false, "disable color")
	migrateClone := fs.Bool("migrate-clone", false, "move creds/ and daemon state from this checkout into the state dir (your own dev checkout only)")
	var web webConfig
	registerWebFlags(fs, &web)
	noWeb := fs.Bool("no-web", false, "remove koto web (the --web* flags) from an installed unit")
	_ = fs.Parse(args)

	// The state path is interpolated into the systemd unit (WorkingDirectory,
	// Environment=HOME, ReadWritePaths) and into koto.env as a KEY=VALUE line,
	// and both files are installed through sudo and consumed by the privileged
	// service manager. A newline in it writes additional DIRECTIVES (audit
	// M67). An unrestricted sudo user already has this authority — the case
	// that matters is delegated sudo or privileged automation supplying the
	// argument, where the caller is meant to choose a directory, not the
	// unit's contents.
	if err := unitSafeValue(*state); err != nil {
		ctlFatal(2, "-state: %v", err)
	}
	// Same reasoning for the --web* values: they land in ExecStart. Checked
	// before anything is installed, so a bad one changes nothing.
	if _, err := webUnitArgs(&web); err != nil {
		ctlFatal(2, "%v", err)
	}
	if *noWeb && web.enabled() {
		ctlFatal(2, "-no-web and --web together")
	}

	root, err := os.Getwd()
	if err != nil {
		ctlFatal(1, "cwd: %v", err)
	}
	ui := newSetupUI(*assumeYes, *noColor)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sc := &setupCtx{ui: ui, root: root, ctx: ctx}
	if err := runInstall(installOpts{
		stateDir: *state, root: root, ui: ui, ctx: sc, migrateClone: *migrateClone,
		web: installWebOpt(&web), noWeb: *noWeb,
	}); err != nil {
		ctlFatal(1, "install: %v", err)
	}
}

func installed() bool { return exists(unitPath) && exists(envFilePath) }

// artifacts are the five files both acquisition routes produce, named exactly
// as the Makefile's ARTIFACTS list names them. Kept in step with it by hand;
// they are the contract between the acquire stage and this one.
var artifacts = []string{
	"koto", "koto-tui",
	"fcassets/firecracker", "fcassets/vmlinux", "fcassets/guest.img",
}

// installAssetNames are the fcassets install copies from the clone into the
// state dir: those a release signs. rootfs.img is not one of them since 1.9.0,
// so install does not take it from a clone (leaveCloneRootfs). It never deletes
// the state dir's own either: that is what image=koto-default and the offline
// fallback boot, and what a rollback to 1.8.x boots (design.md, migration).
var installAssetNames = []string{"firecracker", "vmlinux", "guest.img"}

// requiredAssetNames must be in the state dir after install.
var requiredAssetNames = installAssetNames

// cloneFile is the path of rel in the clone, for a regular file that is reached
// without a symlink. A tag can commit links, and what they point at is a file of
// this host, not a part of the release.
func cloneFile(root, rel string) (string, error) {
	p, parts := root, strings.Split(filepath.Clean(rel), string(filepath.Separator))
	for i, name := range parts {
		p = filepath.Join(p, name)
		fi, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("%s is a symlink: koto install takes only real files from a clone, put the file itself there", p)
		}
		ok := fi.IsDir()
		if i == len(parts)-1 {
			ok = fi.Mode().IsRegular()
		}
		if !ok {
			return "", fmt.Errorf("%s is not what a release has there (%s)", p, fi.Mode().Type())
		}
	}
	return p, nil
}

func requireArtifacts(root string) error {
	var missing []string
	for _, a := range artifacts {
		switch _, err := cloneFile(root, a); {
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, a)
		case err != nil:
			return err
		}
	}
	if len(missing) == 0 {
		// Presence only. The artifacts were verified where they ARRIVED: `make
		// fetch` and install.sh check a signed SHA256SUMS (and fetch the committed
		// artifacts.sha256) in a staging dir, and move nothing into place on a
		// mismatch. Install used to re-check the tree against the committed
		// manifest (audits M12, M116, M142), but the builds do not reproduce —
		// koto stamps `git describe`, vmlinux and rootfs.img embed timestamps and
		// resolved package versions — so a published manifest made every
		// `make build` install a refusal. A from-source build is trusted because
		// you built it, not because it matches the release.
		return nil
	}
	return fmt.Errorf("missing artifact(s): %s\n"+
		"  install integrates artifacts, it does not produce them — acquire them first:\n"+
		"    make fetch      download them (minutes)\n"+
		"    make build      build them yourself (~40 min cold)",
		strings.Join(missing, ", "))
}

func runInstall(o installOpts) error {
	u := o.ui
	upgrade := installed()
	if upgrade {
		u.info("existing installation detected — upgrading in place")
	}
	if !exists(filepath.Join(o.root, "Makefile")) || !exists(filepath.Join(o.root, "daemon")) {
		return fmt.Errorf("run this from a koto clone (no Makefile/daemon here)")
	}
	// Integration consumes artifacts; it does not produce them. Check all of
	// them up front rather than discovering a missing rootfs after three sudo
	// writes have already landed on the system.
	if err := requireArtifacts(o.root); err != nil {
		return err
	}
	me, err := user.Current()
	if err != nil {
		return err
	}
	if me.Uid == "0" {
		return fmt.Errorf("run as your normal user, not root — the daemon runs as you (sudo is used only for the system files)")
	}
	// The host checks live HERE, not in the wizard: this is the stage that
	// commits changes to the system, and an install onto a host with no KVM,
	// no newuidmap and no e2fsprogs used to succeed and only fail later, at
	// the first boot of the first group.
	u.printf("%s", u.bold("host requirements"))
	pre, err := preflightGate(u)
	if err != nil {
		return err
	}
	u.blank()

	oldUnit, _ := os.ReadFile(unitPath)
	web := o.web
	if web == nil && !o.noWeb {
		// An upgrade keeps koto web as configured (web_install.go).
		if web = webFromUnit(string(oldUnit)); web != nil {
			u.info("keeping koto web from the installed unit: %s", strings.Join(web.daemonArgs(), " "))
		}
	}
	// The web client's files, checked while nothing has changed yet.
	webNew, err := planWebUpdate(o.root, webLibDir, string(oldUnit), web, kotoVersion)
	if err != nil {
		return fmt.Errorf("web client: %w; nothing was changed", err)
	}

	voiceNew, voiceNotes, err := planVoiceUpdate(o.root, webLibDir)
	if err != nil {
		return fmt.Errorf("voice messages: %w; nothing was changed", err)
	}

	fed, err := fedoraPlan{root: o.root, state: o.stateDir, koto: kotoVersion, fetch: runInstaller}.plan()
	if err != nil {
		return fmt.Errorf("the Fedora image: %w; nothing was changed", err)
	}
	defer fed.cleanup()

	// 0. Nothing below may run under a live daemon: it replaces the binary the
	// service execs and the guest images every VM boots from (see
	// installStopDaemon).
	if err := installStopDaemon(o); err != nil {
		return err
	}

	// 1. state directory
	if err := seedStateDir(o, me); err != nil {
		return err
	}

	if fed.src != "" {
		if _, err := installAsset(fed.src, filepath.Join(o.stateDir, "fcassets", ociimage.ReleaseFile)); err != nil {
			return fmt.Errorf("fcassets/%s: %w", ociimage.ReleaseFile, err)
		}
		u.ok("the Fedora image for new groups is that of koto %s", kotoVersion)
	}

	// 2. the binaries on PATH. No image is built: podman is a BUILD-time
	// dependency now, and an installed koto runs straight on the host.
	self, err2 := os.Executable()
	if err2 != nil {
		return err2
	}
	if err := sudoRun(u, "install", "-m", "0755", self, "/usr/local/bin/koto"); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	if tui := filepath.Join(o.root, "koto-tui"); exists(tui) {
		if err := sudoRun(u, "install", "-m", "0755", tui, "/usr/local/bin/koto-tui"); err != nil {
			return fmt.Errorf("install tui binary: %w", err)
		}
	} else {
		u.warn("koto-tui not built (run `make tui-build`) — installing without the TUI")
	}

	// 2a. The web client, when one is installed and install.sh brought its
	// successor (web_assets.go). A failure puts the old one back and is
	// reported at the end: it must not leave the fleet stopped.
	var webErr error
	if webNew.dir != "" {
		run := func(args ...string) error { return sudoRun(u, args...) }
		if webErr = swapWeb(run, webNew.dir, webLibDir); webErr == nil {
			u.ok("web client updated in %s", webLibDir)
			if !web.enabled() {
				u.warn("the daemon does not run koto-web on this host: restart yours to use it")
			}
		}
	}
	// Gone = dealt with; install.sh warns when it is still there.
	if err := os.RemoveAll(filepath.Join(o.root, webHandover)); err != nil {
		u.warn("%v", err)
	}

	// 2a'. The files of voice messages, on the same terms (voice_install.go).
	var voiceErr error
	if voiceNew != "" {
		if voiceErr = swapVoice(func(args ...string) error { return sudoRun(u, args...) }, voiceNew, webLibDir); voiceErr == nil {
			u.ok("voice messages updated in %s", voiceDefaultDir)
		}
	}
	if err := os.RemoveAll(filepath.Join(o.root, voiceHandover)); err != nil {
		u.warn("%v", err)
	}

	// 2b. The AppArmor profile, if the operator accepted it at the gate. It
	// has to happen HERE and not in the preflight: the profile attaches by
	// executable path, so it is meaningless until the binary exists at that
	// path, and it cannot be verified until it can be exec'd. That ordering is
	// the whole reason this is a post-install step rather than a remediation
	// the operator applies before running install.
	// Refresh an EXISTING koto-managed profile on every install, the same way
	// koto.env and the unit are refreshed, and write a new one only with
	// consent. Without the refresh a profile written by an older koto is never
	// corrected: the first version of this shipped without a dbus rule, so
	// systemctl under the profile returned an empty string and `koto setup
	// --check` reported a healthy daemon as broken — and re-running install
	// could not fix it, because the preflight passed (userns worked) and so
	// never asked. sudoWriteIfChanged makes the no-op case silent.
	if apparmorUsernsRestricted() && apparmorAvailable() &&
		(pre.setupAppArmor || exists(apparmorProfilePath)) {
		if err := installAppArmorProfile(u, installedKotoBin); err != nil {
			return err
		}
	}

	// 3. /etc/koto/koto.env. The claude CLI is resolved HERE, in the
	// operator's shell, because the daemon's own environment cannot find it:
	// the unit's PATH is systemd's default and ProtectHome hides ~/.local/bin,
	// which is where the native installer puts it. Recording the path is what
	// lets the proxy refresh an OAuth token at all (claudebin.go).
	claude := installClaudeBin(u)
	if err := writeEnvFile(o, claude); err != nil {
		return err
	}

	// 4. the unit
	// From o.stateDir, not $KOTO_HOME: a `make dev` shell exports KOTO_HOME
	// to the clone's .dev/, and the unit used to render its sandbox from
	// that while koto.env named /var/lib/koto (audit L8).
	unit, err := renderUnit(me, o.stateDir, claude, web)
	if err != nil {
		return fmt.Errorf("unit: %w", err)
	}
	changed, err := sudoWriteIfChanged(u, unitPath, unit, "0644")
	if err != nil {
		return err
	}
	if changed {
		if err := sudoRun(u, "systemctl", "daemon-reload"); err != nil {
			return err
		}
	}

	// 5. enable. No loginctl enable-linger: that existed so rootless podman
	// had a live user manager and delegated cgroup tree at boot. The daemon
	// no longer runs under podman, so the service stands on its own.
	//
	// A FRESH INSTALL IS ENABLED BUT NOT STARTED. serverTLSConfig needs
	// server.crt, which `koto setup` has not minted yet, so `enable --now`
	// here would only crash-loop the unit from the moment it exists — and a
	// service that is red on arrival teaches operators to ignore it. The
	// wizard's service step performs the first start. An upgrade has its
	// credentials already, and installStopDaemon stopped it, so it starts
	// again — on the new binary and the new guest assets.
	if upgrade {
		if err := sudoRun(u, "systemctl", "start", "koto"); err != nil {
			return err
		}
		u.ok("service started")
	} else {
		if err := sudoRun(u, "systemctl", "enable", "koto"); err != nil {
			return err
		}
		u.ok("service enabled (not started — `koto setup` starts it)")
	}

	version, _ := o.ctx.capture("git", "describe", "--tags", "--always", "--dirty")
	if version == "" {
		version = kotoVersion
	}
	if err := os.WriteFile(filepath.Join(o.stateDir, ".koto-version"), []byte(version+"\n"), 0o644); err != nil {
		u.warn("could not record version: %v", err)
	}
	if !upgrade {
		u.blank()
		u.info("installed, not yet configured — run `koto setup` to mint the TLS")
		u.info("identities, connect your Anthropic credentials and start the daemon.")
	}
	if notes := append(append(webNew.notes, voiceNotes...), fed.notes...); len(notes) > 0 {
		u.blank()
		for _, n := range notes {
			u.warn("%s", n)
		}
		u.blank()
	}
	if webErr != nil {
		webErr = fmt.Errorf("koto itself is installed, but the web client was not updated: %w", webErr)
	}
	if voiceErr != nil {
		voiceErr = fmt.Errorf("koto itself is installed, but voice messages were not updated and may be off: %w", voiceErr)
	}
	return errors.Join(webErr, voiceErr)
}

// stateDirTrusted says whether an existing state dir may be used: a real
// directory (not a symlink), owned by the invoking user, with no group or
// other write bit.
func stateDirTrusted(fi os.FileInfo, me *user.User) error {
	if fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("is a symlink")
	}
	if !fi.IsDir() {
		return errors.New("is not a directory")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if fmt.Sprint(st.Uid) != me.Uid {
			return fmt.Errorf("is owned by uid %d, not you (%s)", st.Uid, me.Uid)
		}
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("is writable by group/other (mode %04o)", fi.Mode().Perm())
	}
	return nil
}

// seedStateDir creates the state tree and fills it: the assets come from the
// clone, the prompts from this binary, daemon state from neither.
func seedStateDir(o installOpts, me *user.User) error {
	u := o.ui
	if fi, err := os.Lstat(o.stateDir); err != nil {
		if err := sudoRun(u, "install", "-d", "-o", me.Uid, "-g", me.Gid, "-m", "0750", o.stateDir); err != nil {
			return fmt.Errorf("create %s: %w", o.stateDir, err)
		}
	} else if err := stateDirTrusted(fi, me); err != nil {
		// The wizard mints the CA key, the admin token and the OAuth
		// credentials into this tree; a pre-created one under /tmp or a
		// symlink is another user's directory wearing the name (audit L9).
		return fmt.Errorf("%s: %v — remove it or choose another -state", o.stateDir, err)
	}
	for _, d := range []string{"groups", "creds", "fcassets", "prompts", "run"} {
		if err := os.MkdirAll(filepath.Join(o.stateDir, d), 0o750); err != nil {
			return fmt.Errorf("%s: %w (is %s owned by you?)", d, err, o.stateDir)
		}
	}

	// $HOME/.claude must BE the creds dir, which is how the container had it
	// (creds/ was mounted at /root/.claude). The unit sets HOME to the state
	// dir, so this symlink is what keeps the proxy and the `claude` refresh
	// subprocess off the operator's personal credentials.
	claudeLink := filepath.Join(o.stateDir, ".claude")
	if _, err := os.Lstat(claudeLink); err != nil {
		if err := os.Symlink("creds", claudeLink); err != nil {
			return fmt.Errorf("link .claude -> creds: %w", err)
		}
	}

	// Clone state is NOT trusted input (audit supply/release-clone-seeds-creds-
	// state). install.sh runs this from a fresh `git clone --branch <tag>` of
	// an UNSIGNED tree: anyone who can push a tag — without the release key —
	// could commit creds/{ca.key,server.key,clients.allow,tokens.json,acl.json}
	// and schedules.json and have them seeded as the new daemon's trust
	// anchors, admin identity and standing orders for main. So nothing under
	// creds/ and no daemon state (groups, groups.json, schedules.json,
	// goals.json, metrics.jsonl) moves from the clone unless the operator asks
	// for it with -migrate-clone, which only makes sense for their OWN dev
	// checkout. Without the flag we name what was left behind and stop there.
	tightenSecretDir(filepath.Join(o.stateDir, "creds"))
	if !o.migrateClone {
		warnUnmigratedCloneState(o)
	} else if err := migrateCloneState(o); err != nil {
		return err
	}
	// NO PKI MINTING HERE. It used to mint a CA when the clone had none,
	// which was right when the wizard ran BEFORE install and had already
	// minted into the clone — "no CA in the clone" then meant something had
	// gone wrong. Now the wizard runs after, so that condition is the normal
	// case, and minting here would fire on every fresh install and take the
	// pki step's job. Worse, it would take it badly: pkiInit never
	// regenerates an existing CA or server cert, so the wizard's "will you
	// reach this daemon from another machine?" answer would be silently
	// dropped, and the operator would get default SANs with no warning.
	// An install with no PKI is expected — the unit is enabled but stopped,
	// and `koto setup` mints before the first start.

	// prompts, built into this binary: global.md is koto's and always refreshed,
	// operator.md is the operator's and never written over (prompts_install.go).
	if err := seedPrompts(u, shippedPrompts(), filepath.Join(o.stateDir, "prompts")); err != nil {
		return err
	}

	// fcassets: bring the big three in from the clone — copied when absent,
	// REPLACED when they differ. They used to be copied only when absent, so
	// an upgrade replaced the daemon and never the guest: a host installed on
	// 2026-09-03 was still booting that day's rootfs (guest agent,
	// claude-code) weeks and several upgrades later. Replacing is safe
	// because installStopDaemon has already stopped the service, so no VM is
	// booting from these files.
	dstAssets := filepath.Join(o.stateDir, "fcassets")
	for _, a := range installAssetNames {
		dst := filepath.Join(dstAssets, a)
		src, err := cloneFile(o.root, filepath.Join("fcassets", a))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		replaced, err := installAsset(src, dst)
		if err != nil {
			return fmt.Errorf("fcassets/%s: %w", a, err)
		}
		if replaced {
			u.ok("fcassets/%s updated", a)
		}
	}
	leaveCloneRootfs(o)
	var missing []string
	for _, a := range requiredAssetNames {
		if !exists(filepath.Join(dstAssets, a)) {
			missing = append(missing, a)
		}
	}
	// Install copies assets; it does not build them. `make install` depends on
	// `build`, and `make assets` produces these — so a missing asset here means
	// the checkout was never fully built, which is the operator's call to make,
	// not something to discover mid-install as a 40-minute compile.
	if len(missing) > 0 {
		return fmt.Errorf("guest assets missing from %s (%s)\n"+
			"  run `make assets` in %s, then re-run", dstAssets, strings.Join(missing, ", "), o.root)
	}
	return nil
}

// readEnvFile parses /etc/koto/koto.env as KEY=VALUE lines; nil when it does
// not exist or cannot be read (it is root-owned 0600, so an unprivileged
// re-run sees nothing — which is why the file is rewritten with sudo).
// sudoReadFile reads a root-owned file the installer cannot open directly.
// Returns ok=false when the file does not exist; an error means it is there
// and could not be read, which is never the same thing (audit 2026-09-11 L4).
func sudoReadFile(path string) (content string, ok bool, err error) {
	b, rerr := os.ReadFile(path)
	if rerr == nil {
		return string(b), true, nil
	}
	if os.IsNotExist(rerr) {
		return "", false, nil
	}
	// /etc/koto/koto.env is root-owned 0600 and the installer deliberately
	// refuses to run as root, so EACCES here is the NORMAL case on every
	// upgrade — not an edge case. Ask sudo, the same way every write does.
	out, serr := exec.Command("sudo", "cat", path).Output()
	if serr != nil {
		if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read %s: %v (and directly: %v)", path, serr, rerr)
	}
	return string(out), true, nil
}

// readEnvFile parses the installed koto.env. An error means "it is there and I
// could not read it", which the caller must not treat as "empty" — see
// renderEnvFile.
func readEnvFile() (map[string]string, error) {
	raw, err := readEnvFileRaw()
	if err != nil || raw == "" {
		return nil, err
	}
	return parseEnvFile(raw), nil
}

// readEnvFileRaw is readEnvFile's text: "" when the file does not exist. It
// goes through the same koto.env seams as the setup wizard (setup_provider.go)
// so the installer's rewrite is testable against a temp file.
func readEnvFileRaw() (string, error) {
	raw, ok, err := setupEnvRead(setupEnvPath)
	if err != nil || !ok {
		return "", err
	}
	return raw, nil
}

// parseEnvFile reads KEY=VALUE lines, ignoring blanks and comments.
func parseEnvFile(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// installClaudeBin decides which claude the installed daemon will exec for
// OAuth token refresh. A KOTO_CLAUDE_BIN the operator already has in koto.env
// wins (their edit, preserved like every other value there); otherwise the
// binary on this shell's PATH. Empty when there is none — an API-key install
// never calls it, so that is a warning, not a failure. The same value feeds
// both koto.env and the unit's bind, so the two cannot disagree.
func installClaudeBin(u *setupUI) string {
	env, _ := readEnvFile() // a read failure here only means "no preference"
	if v := strings.TrimSpace(env[claudeBinEnv]); v != "" {
		if exists(v) {
			return v
		}
		u.warn("%s=%s in %s no longer exists — re-resolving", claudeBinEnv, v, envFilePath)
	}
	p, err := claudeBinResolve()
	if err != nil {
		u.warn("claude not found on PATH — the daemon cannot refresh a subscription (OAuth)")
		u.warn("token; API-key auth is unaffected. Install claude and re-run `koto install`.")
		return ""
	}
	dirs := claudeBindDirs(p, protectHomeHides)
	switch {
	case len(dirs) > 0:
		u.info("claude is %s — the unit binds %s read-only through ProtectHome", p, strings.Join(dirs, " and "))
	case protectHomeHides(p) && protectHomeRoot(filepath.Dir(p)):
		// Reachable only by binding a whole home, which is refused (M93).
		u.warn("claude is %s — directly in a home directory, so the unit would have to", p)
		u.warn("bind all of %s read-only into the service namespace. Refusing: move it", filepath.Dir(p))
		u.warn("(e.g. ~/.local/bin/claude) and re-run `koto install`. Until then the daemon")
		u.warn("cannot refresh a subscription (OAuth) token; API-key auth is unaffected.")
	default:
		u.info("claude is %s", p)
	}
	return p
}

// writeEnvFile creates /etc/koto/koto.env, or rewrites an existing one
// without losing anything the operator set there. claude is the resolved CLI
// path (installClaudeBin), or "" for none.
//
// envFileKeys is the set of keys koto.env is SEEDED with: defaults always
// present, optional ones commented out until set. It is not a whitelist —
// every other KEY=VALUE already in the file (OTEL_EXPORTER_OTLP_*,
// KOTO_OTEL_*, KOTO_UPSTREAM*, anything a future release or the operator
// adds) is carried over verbatim by renderEnvFile. List a key here only to
// give a fresh install its default or placeholder.
func envFileKeys(stateDir, claude string) (defaults, optional [][2]string) {
	defaults = [][2]string{
		{"KOTO_HOME", stateDir},
		// Loopback, not 0.0.0.0. The container set 0.0.0.0 because it was
		// binding inside its own network namespace and needed a host publish
		// to be reachable at all; on the host that same value would expose the
		// control plane on every interface. Widen it deliberately if you want
		// remote clients, and reissue the server cert with a matching SAN.
		{"KOTO_BIND", "127.0.0.1"},
		{"KOTO_PORT", "8443"},
	}
	optional = [][2]string{
		{"KOTO_HOST_CPUS", ""},
		{"KOTO_HOST_MEM_MIB", ""},
		{"ANTHROPIC_API_KEY", ""},
		// The claude CLI the proxy execs to refresh an OAuth token. Resolved
		// at install time in the operator's shell; the unit's PATH cannot
		// find it and ProtectHome may hide it (claudebin.go).
		{claudeBinEnv, claude},
		// The host default provider (providers.go). Written by `koto setup`'s
		// provider step; listed here so a fresh koto.env shows its placeholder.
		{defaultProviderEnv, ""},
		// Guest-agent boot wait (agentboot.go), raised on loaded hosts.
		// Seeded as a placeholder so operators find it in koto.env.
		{agentBootTimeoutEnv, ""},
	}
	// ANTHROPIC_API_KEY is deliberately NOT seeded from <state>/creds: the
	// proxy already reads that file per request (currentAPIKey), and a copy
	// folded in here outlived the key's revocation — `koto claude-login`
	// renames the creds-dir key aside but cannot touch koto.env, and the env
	// value outranks everything (audit L7). An operator-set value is still
	// preserved below like every other key.
	return defaults, optional
}

func writeEnvFile(o installOpts, claude string) error {
	// Every value lands as a KEY=VALUE line, so a newline in one starts an
	// assignment systemd will honour (audit M67). Only these two can carry
	// one: the state dir comes from -state, and the claude path from a PATH
	// lookup. Values PRESERVED from an existing koto.env cannot — readEnvFile
	// parses it line by line, so a newline was already a line boundary there.
	for _, v := range []string{o.stateDir, claude} {
		if err := unitSafeValue(v); err != nil {
			return fmt.Errorf("koto.env: %w", err)
		}
	}
	defaults, optional := envFileKeys(o.stateDir, claude)

	// A koto.env that EXISTS but cannot be read must stop the rewrite (audit
	// 2026-09-11 L4). It used to collapse to nil, and since the file is
	// root-owned 0600 while the installer refuses to run as root, that was the
	// case on EVERY upgrade: every operator-set value — the API key, a hand-set
	// KOTO_CLAUDE_BIN, KOTO_HOST_MEM_MIB, KOTO_HOST_CPUS — was re-rendered as a
	// commented-out blank and then written over by sudo, whose own
	// unchanged-check was blind for exactly the same reason. Which contradicts
	// the line this file prints about itself three lines below.
	existing, err := readEnvFileRaw()
	if err != nil {
		return fmt.Errorf("%w\n  refusing to rewrite it: re-running install must preserve the values set there", err)
	}
	body := renderEnvFile(existing, defaults, optional)
	// setupEnvWrite: `sudo install -d /etc/koto`, then the 0600 write (this
	// file can hold an API key) — a seam, so tests write a temp file instead.
	_, werr := setupEnvWrite(o.ui, setupEnvPath, body)
	return werr
}

// envPreservedHeader opens the section of koto.env keys `koto install` does
// not seed (envFileKeys) but carries over from the file it is rewriting.
const envPreservedHeader = "# preserved — set here before this (re)install; koto install keeps every KEY=VALUE"

// renderEnvFile is writeEnvFile's pure half: the koto.env text for the given
// defaults and optional keys, rendered over existing — the current file's
// text, "" for a fresh install. NOTHING set in existing is lost:
//   - a seeded key (defaults/optional) keeps its existing value in place;
//   - every other KEY=VALUE (OTel exporter config, KOTO_UPSTREAM*, keys a
//     later release adds, the operator's own) is appended after them under
//     envPreservedHeader in the order it first appeared, with the value
//     systemd would have used (the last assignment), byte for byte, and with
//     the comment lines written directly above it.
//
// Rendering its own output again yields the same text (idempotent), so an
// unchanged install leaves the file untouched.
func renderEnvFile(existing string, defaults, optional [][2]string) string {
	cur := parseEnvFile(existing)
	seeded := map[string]bool{}
	for _, kv := range defaults {
		seeded[kv[0]] = true
	}
	for _, kv := range optional {
		seeded[kv[0]] = true
	}

	var b strings.Builder
	b.WriteString(envHeader)
	for _, kv := range defaults {
		v := kv[1]
		if c, ok := cur[kv[0]]; ok {
			v = c
		}
		fmt.Fprintf(&b, "%s=%s\n", kv[0], v)
	}
	b.WriteString("\n")
	for _, kv := range optional {
		// KOTO_CLAUDE_BIN is the one key whose existing value has ALREADY been
		// honored (or found stale and re-resolved) by installClaudeBin, so the
		// resolved value is written as-is rather than re-preferring the file.
		if c, ok := cur[kv[0]]; ok && kv[0] != claudeBinEnv {
			fmt.Fprintf(&b, "%s=%s\n", kv[0], c)
		} else if kv[1] != "" {
			fmt.Fprintf(&b, "%s=%s\n", kv[0], kv[1])
		} else {
			fmt.Fprintf(&b, "#%s=\n", kv[0])
		}
	}

	keys, notes := envPreserved(existing, seeded)
	if len(keys) > 0 {
		b.WriteString("\n" + envPreservedHeader + "\n")
		for _, k := range keys {
			for _, c := range notes[k] {
				b.WriteString(c + "\n")
			}
			fmt.Fprintf(&b, "%s=%s\n", k, cur[k])
		}
	}
	return b.String()
}

// envHeader is the fixed preamble renderEnvFile writes; its lines are never
// mistaken for an operator's comment when the file is rendered again.
const envHeader = "# koto service configuration — read by the systemd unit.\n" +
	"# Edit and `sudo systemctl restart koto` to apply.\n" +
	"# Re-running `koto install` preserves the values set here.\n\n"

// envPreserved lists, in first-appearance order, the keys assigned in raw
// that are not seeded, each with the comment block directly above its first
// assignment. Comments renderEnvFile generates itself (the header, the
// preserved-section marker, "#KEY=" placeholders of seeded keys) are not the
// operator's and are left out, so a re-render does not duplicate them.
func envPreserved(raw string, seeded map[string]bool) (keys []string, notes map[string][]string) {
	notes = map[string][]string{}
	generated := map[string]bool{envPreservedHeader: true}
	for _, l := range strings.Split(envHeader, "\n") {
		generated[l] = true
	}
	var block []string
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			block = nil
		case strings.HasPrefix(t, "#"):
			if k, _, ok := strings.Cut(strings.TrimPrefix(t, "#"), "="); ok && seeded[strings.TrimSpace(k)] {
				block = nil // a seeded key's placeholder ends any comment above
				continue
			}
			if !generated[t] {
				block = append(block, t)
			}
		default:
			k, _, ok := strings.Cut(t, "=")
			k = strings.TrimSpace(k)
			if ok && !seeded[k] {
				if _, seen := notes[k]; !seen {
					keys = append(keys, k)
					notes[k] = block
				}
			}
			block = nil
		}
	}
	return keys, notes
}

// renderUnit builds the service unit. Values are baked in literally rather
// than using systemd specifiers, so `systemctl cat koto` shows the operator
// exactly what will run. claude is the CLI path recorded in koto.env ("" for
// none); it decides how the unit scopes /home (installHomeScoping).
// unitSafeValue rejects a value that cannot appear inside one systemd unit
// directive or one EnvironmentFile assignment. Only control characters are
// refused: spaces, quotes and backslashes are legal in a path and are handled
// by the renderers' own quoting, whereas a newline, carriage return or NUL
// ENDS the line and starts something systemd will read as its own.
func unitSafeValue(v string) error {
	for _, r := range v {
		if r == '\n' || r == '\r' || r == 0 {
			return fmt.Errorf("value contains a control character (%q) — it would inject a systemd directive", r)
		}
	}
	return nil
}

func renderUnit(me *user.User, stateDir, claude string, web *webConfig) (string, error) {
	execArgs, err := webUnitArgs(web)
	if err != nil {
		return "", err
	}
	gid := me.Gid
	if g, err := user.LookupGroupId(me.Gid); err == nil {
		gid = g.Name
	}
	return fmt.Sprintf(`[Unit]
Description=koto daemon (agent microVM orchestrator, user %[1]s)
Documentation=https://github.com/jpzk/koto
Wants=network-online.target
After=network-online.target

[Service]
Type=exec
User=%[1]s
Group=%[3]s
EnvironmentFile=%[4]s
WorkingDirectory=%[5]s
# HOME must resolve $HOME/.claude to koto's OWN creds dir (there is a symlink
# in the state dir for exactly this). The container got that for free by
# mounting creds/ at /root/.claude; on the host, leaving HOME alone would send
# the proxy's default CRED_PATH — and the claude CLI it shells out to for
# token refresh — at the operator's PERSONAL ~/.claude, quietly undoing the
# trust model's dedicated-credentials property.
Environment=HOME=%[5]s
%[10]s
ExecStart=/usr/local/bin/koto daemon%[9]s

# Delegate gives this service its own writable cgroup subtree, which is what
# lets the daemon place each Firecracker process in a vms/<group> leaf with
# cpu.weight and memory.high (daemon/fccgroup.go). Without it the daemon
# degrades to cgroup=off — the fleet still runs, it just loses per-VM caps.
Delegate=yes
# Fleet-wide CPU ceiling. The container used podman --cpus for this; on the
# host it is the unit's own quota. 0%% of the setting means unset, so this is
# written only when KOTO_HOST_CPUS asks for it (see installCPUQuota).
%[6]s

# Filesystem scoping, replacing what the container's mount list used to give
# us — and rather more legible: the daemon can see its own state and nothing
# else of yours. ProtectHome is the one that matters, since the blast radius
# we care about is the rest of $HOME (~/.ssh, ~/.gnupg, other projects).
%[7]s
ProtectSystem=strict
ReadWritePaths=%[5]s
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectControlGroups=no
NoNewPrivileges=no
RestrictSUIDSGID=no

# Devices. The daemon opens exactly two nodes: /dev/kvm (the VM control
# interface) and /dev/urandom, both of which the jailer bind-mounts into every
# per-VM chroot (fcjail.go). "closed" keeps the standard pseudo devices
# (null/zero/full/random/urandom/tty) and denies everything else, so a
# compromised daemon cannot open /dev/net/tun, a raw block device or an input
# device. There is deliberately no /dev/vhost-vsock line: Firecracker
# implements vsock in userspace over unix sockets, so the kernel driver is
# never opened — verified against a running fleet before writing this.
DevicePolicy=closed
DeviceAllow=/dev/kvm rw

%[8]s

# Address families. gRPC/mTLS and the LLM upstream are AF_INET/AF_INET6; every
# local channel — the per-group proxy sockets, the Firecracker API socket, the
# per-VM vsock sockets, the jail's control pipe — is AF_UNIX; AF_NETLINK is
# what net.InterfaceAddrs() reads for the egress filter's own-address list
# (fcnet.go, audit M8). AF_PACKET is the one this is written to deny: raw
# frames on the host LAN from the process that terminates every guest's
# network.
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK

# Namespace types, as an allowlist. All seven are koto's own: the daemon's
# userns bootstrap (user), and the per-VM jail, which clones
# user|mnt|pid|net|ipc|uts|cgroup around every Firecracker process
# (fcjail.go). Dropping any one of these breaks a VM boot, and adding an
# eighth is not something koto has a use for (the one this denies today is
# time).
#
# It has ONE effect beyond the allowlist, and it is not optional: systemd
# cannot read the flags inside clone3's args struct, so setting this AT ALL
# makes it block clone3 with ENOSYS, expecting a glibc fallback to clone().
# Go's os/exec does not fall back, so clone-time cgroup placement
# (CLONE_INTO_CGROUP) fails here and every spawn would return "fork/exec:
# function not implemented" — which is precisely what took a fleet down on
# 2026-09-12. The daemon now probes for this and places VMs after fork
# instead; see fccgroup.go's header. Do not remove that fallback while this
# directive is set, and do not conclude the directive is broken: everything
# else about it works.
RestrictNamespaces=user mnt pid net ipc uts cgroup

# The rest of the standard set, none of which koto needs: no module loading,
# no kernel log, no clock or hostname changes, no personality switching (i.e.
# no 32-bit ABI as a confusion path), no realtime scheduling (the VMM is niced
# DOWN, never up — see fc.go), and only this machine's own syscall ABI.
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectClock=yes
ProtectHostname=yes
LockPersonality=yes
RestrictRealtime=yes
SystemCallArchitectures=native

# SIGTERM reaches the daemon directly now (no podman in between); it stops
# every microVM so each guest sync+umounts its workspace image. The daemon
# bounds that at ~12s, and the userns supervisor forwards the signal to the
# real daemon process.
KillSignal=SIGTERM
TimeoutStopSec=25
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
`, me.Username, me.Uid, gid, envFilePath, stateDir, installCPUQuota(), installHomeScoping(claude), installCapBounding(), execArgs, webUnitExampleComment), nil
}

// installHomeScoping renders the unit's view of /home. The default is
// ProtectHome=yes: the daemon sees nothing of the operator's home at all. That
// is also what broke OAuth token refresh on the host — the claude CLI the
// proxy execs is, on a native-installer host, ~/.local/bin/claude, and `yes`
// hides it (claudebin.go has the full story). When the recorded claude lives
// under a hidden directory, this switches to ProtectHome=tmpfs — the mode
// systemd documents as the one that lets BindReadOnlyPaths= punch specific
// directories through an otherwise empty /home — and binds exactly the
// directories the binary needs, read-only. Everything else in $HOME stays as
// invisible as under `yes`; a claude under /usr/local changes nothing.
func installHomeScoping(claude string) string {
	dirs := claudeBindDirs(claude, protectHomeHides)
	if len(dirs) == 0 {
		return "ProtectHome=yes"
	}
	var b strings.Builder
	b.WriteString("# tmpfs rather than yes: the claude CLI the proxy execs for OAuth token\n")
	b.WriteString("# refresh (KOTO_CLAUDE_BIN in koto.env) lives under the operator's home, and\n")
	b.WriteString("# tmpfs is the ProtectHome mode that lets the read-only binds below show\n")
	b.WriteString("# through an otherwise empty /home. Nothing else of $HOME is visible.\n")
	b.WriteString("ProtectHome=tmpfs\n")
	b.WriteString("BindReadOnlyPaths=" + strings.Join(dirs, " "))
	return b.String()
}

// installCapBounding renders the capability bounding set, and it has to look
// at the host to do it, because the two distros koto is tested on hand
// newuidmap its privilege in two different ways and the directive means
// something different in each.
//
// Be precise about what the bounding set does and does not buy, because the
// obvious reading is wrong: the daemon runs as an unprivileged user and holds
// no capabilities of its own, and the kernel RESETS cap_bset to the full set
// inside a newly created user namespace (kernel/user_namespace.c), so this
// constrains neither the daemon after its own userns bootstrap nor the jailed
// VMM. What it constrains is the privilege that binaries the service execs can
// acquire — which here is exactly newuidmap/newgidmap (userns.go), the one
// privilege source the daemon genuinely needs.
//
// On Fedora those are FILE-CAPABILITY binaries (mode 0755, cap_setuid=ep), so
// the exec'd helper raises cap_setuid alone and CAP_SETUID+CAP_SETGID is both
// sufficient and genuinely tight: every OTHER setcap binary on the host stops
// being usable as a privilege source.
//
// On Debian/Ubuntu they are SETUID-ROOT instead (mode 4755, no file caps), and
// there the bounding set is not a filter on a small file-cap set — it IS the
// helper's entire permitted set, since a setuid-root exec computes
// pP' = fP & bset with fP full. Clamped to those same two capabilities the
// helper cannot even open /proc/<pid>/uid_map (the target sits in an unmapped
// userns, so the file reads as owned by nobody — needs CAP_DAC_OVERRIDE) and
// then cannot write it (needs CAP_SYS_ADMIN). Measured 2026-09-12 on 24.04.5:
// with the tight set the DAEMON NEVER STARTS — `newuidmap: open of uid_map
// failed: Permission denied` on every restart, a crash-loop with no group able
// to boot, which is how this shipped unnoticed past a release test that
// predated the directive.
//
// So on a setuid-root host the set is widened to what the helper measurably
// needs. That is a weaker statement than the Fedora one and is not pretended
// otherwise — with a setuid-root helper the host has handed it full root and
// no bounding set can take that back — but it still denies the service the
// capabilities koto never wants raised by anything it execs (CAP_NET_ADMIN,
// CAP_NET_RAW, CAP_SYS_MODULE, CAP_SYS_BOOT, CAP_SYS_RAWIO and the rest).
func installCapBounding() string {
	caps := "CAP_SETUID CAP_SETGID"
	note := "# newuidmap/newgidmap carry file capabilities here, so this is the tight set:\n" +
		"# the helper raises cap_setuid alone and no other setcap binary on the host\n" +
		"# is usable as a privilege source. NoNewPrivileges must stay \"no\" for those\n" +
		"# file caps to be raised at all.\n"
	if newuidmapIsSetuid() {
		caps += " CAP_DAC_OVERRIDE CAP_SYS_ADMIN"
		note = "# newuidmap is SETUID-ROOT on this host (Debian/Ubuntu ship it that way),\n" +
			"# not a file-capability binary, so the bounding set is its entire permitted\n" +
			"# set rather than a filter over a small one. Clamped to CAP_SETUID+CAP_SETGID\n" +
			"# it cannot open /proc/<pid>/uid_map (unmapped userns, so the file reads as\n" +
			"# owned by nobody) or write it, and the daemon crash-loops at startup — see\n" +
			"# installCapBounding. These four are what it measurably needs; everything\n" +
			"# koto never wants raised (NET_ADMIN, NET_RAW, SYS_MODULE, SYS_BOOT, …) is\n" +
			"# still denied. NoNewPrivileges must stay \"no\" or the setuid bit is ignored.\n"
	}
	return "# Capability bounding set.\n" + note + "CapabilityBoundingSet=" + caps
}

// newuidmapIsSetuid reports whether the newuidmap on this host gets its
// privilege from the setuid bit rather than from file capabilities. A host
// with no newuidmap at all answers false and gets the tight set: the install
// preflight already refuses that host, and the tight set is the safer default
// to leave behind.
var newuidmapIsSetuid = func() bool {
	p, err := exec.LookPath("newuidmap")
	if err != nil {
		return false
	}
	fi, err := os.Stat(p)
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeSetuid != 0
}

// stateDirOf is the unit's WorkingDirectory and its one writable path. It is
// resolved at install time so the unit stays literal.
var stateDirOf = func() string { return envOr("KOTO_HOME", defaultStateDir) }

// installCPUQuota renders the fleet CPU ceiling as a systemd directive. The
// container used podman --cpus; the unit's CPUQuota is the same knob. Default
// is nproc-1 so the host stays responsive whatever the fleet does, and
// KOTO_HOST_CPUS=0 means unlimited (no directive at all).
func installCPUQuota() string {
	n := hostCPUs()
	if n == "" {
		return "# CPUQuota unset (KOTO_HOST_CPUS=0)"
	}
	cores, err := strconv.Atoi(n)
	if err != nil || cores < 1 {
		return "# CPUQuota unset (unparsable KOTO_HOST_CPUS)"
	}
	return fmt.Sprintf("CPUQuota=%d%%", cores*100)
}

// ---- privileged helpers ----------------------------------------------------

// sudoRun echoes and runs one privileged command.
func sudoRun(u *setupUI, args ...string) error {
	u.info("%s", u.dim("$ sudo "+strings.Join(args, " ")))
	cmd := exec.Command("sudo", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// sudoWriteIfChanged writes content to a root-owned path via `sudo tee`,
// skipping the write (and reporting false) when the file already matches.
func sudoWriteIfChanged(u *setupUI, path, content, mode string) (bool, error) {
	// Through sudo, so the comparison works on a root-only file: a plain
	// os.ReadFile fails with EACCES on koto.env and every run therefore counted
	// as "changed" and rewrote it (audit 2026-09-11 L4).
	if cur, ok, err := sudoReadFile(path); err == nil && ok && cur == content {
		// Same BYTES is not the same as same MODE (audit 2026-09-11 L17). The
		// 0600 here is the confidentiality invariant for a file that can hold
		// an API key, and it was applied only on the rewrite path — so a file
		// whose content already matched kept whatever permissions it had, and
		// re-running install never repaired them. An install is exactly when
		// an operator expects the promised mode to be established.
		if fi, serr := os.Lstat(path); serr == nil && fmt.Sprintf("%04o", fi.Mode().Perm()) != mode {
			u.info("%s", u.dim("$ sudo chmod "+mode+" "+path))
			if cerr := sudoRun(u, "chmod", mode, path); cerr != nil {
				return false, fmt.Errorf("chmod %s: %w", path, cerr)
			}
			return true, nil
		}
		u.info("%s unchanged", path)
		return false, nil
	}
	// install(1) reading stdin creates the file with the final mode in one
	// step; `tee` then `chmod` left koto.env — which can hold an API key —
	// world-readable for a moment under root's umask (audit L7).
	u.info("%s", u.dim("$ sudo install -m "+mode+" /dev/stdin "+path))
	cmd := exec.Command("sudo", "install", "-m", mode, "/dev/stdin", path)
	cmd.Stdin = strings.NewReader(content)
	cmd.Stdout = nil
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	return true, nil
}

// migrateState moves one item from the clone into the state dir, if the clone
// has it and the state dir does not.
//
// Rename first, which is instant — but it fails with EXDEV across btrfs
// SUBVOLUMES even on one filesystem, which is exactly the /home -> /var/lib
// case on a default Fedora layout. So fall back to a reflink copy, which is
// also instant and consumes no extra space on btrfs/xfs: a group tree can be
// tens of gigabytes, and a host that has been running koto for a while will
// not have room for a second copy of it. Plain copy is the last resort.
func migrateState(o installOpts, name string) error {
	src := filepath.Join(o.root, name)
	dst := filepath.Join(o.stateDir, name)
	if !exists(src) {
		return nil
	}
	// An empty groups/ is what seedStateDir just created; treat it as absent.
	if exists(dst) {
		if ents, err := os.ReadDir(dst); err != nil || len(ents) > 0 {
			return nil
		}
		if err := os.Remove(dst); err != nil {
			return nil // not empty after all, or not a dir — leave it alone
		}
	}
	if err := os.Rename(src, dst); err == nil {
		o.ui.info("moved %s into the state dir", name)
		return nil
	}
	// Cross-device: reflink if the filesystem supports it, else a real copy.
	o.ui.info("copying %s into the state dir (different subvolume)", name)
	cmd := exec.Command("cp", "-a", "--reflink=auto", src, dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("migrate %s: %v: %s", name, err, strings.TrimSpace(string(out)))
	}
	// Only remove the original once the copy is in place.
	if err := os.RemoveAll(src); err != nil {
		o.ui.warn("copied %s but could not remove the original at %s: %v", name, src, err)
	}
	return nil
}

// mergeClientsAllow unions the fingerprint lines of two allowlists, keyed by
// fingerprint so a name appearing twice doesn't accumulate duplicate lines.
// seedIdentityRegistries carries the clone's client registries into the state
// dir on a FIRST install and refuses to touch them on any later one. See the
// call site for why.
func seedIdentityRegistries(srcCreds, dstCreds string) error {
	if exists(filepath.Join(dstCreds, "clients.allow")) || exists(filepath.Join(dstCreds, "tokens.json")) {
		reportSkippedIdentities(srcCreds, dstCreds)
		return nil
	}
	if err := mergeClientsAllow(filepath.Join(srcCreds, "clients.allow"),
		filepath.Join(dstCreds, "clients.allow")); err != nil {
		return fmt.Errorf("clients.allow: %w", err)
	}
	if err := mergeTokens(filepath.Join(srcCreds, "tokens.json"),
		filepath.Join(dstCreds, "tokens.json")); err != nil {
		return fmt.Errorf("tokens.json: %w", err)
	}
	return nil
}

// reportSkippedIdentities names clone-side identities the installed registry
// does not have, without adding them. Silence here would be the worse failure
// mode of the two: an operator who genuinely minted an identity in the clone
// needs to know why it does not work, and one who revoked a device needs to
// know it stayed revoked.
func reportSkippedIdentities(srcCreds, dstCreds string) {
	var into map[string]json.RawMessage
	if b, err := os.ReadFile(filepath.Join(dstCreds, "tokens.json")); err == nil {
		_ = json.Unmarshal(b, &into)
	}
	b, err := os.ReadFile(filepath.Join(srcCreds, "tokens.json"))
	if err != nil {
		return
	}
	var from map[string]json.RawMessage
	if json.Unmarshal(b, &from) != nil {
		return
	}
	names := make([]string, 0, len(from))
	for name := range from {
		if _, ok := into[name]; !ok {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	fmt.Fprintf(os.Stderr, "  · the installed registry is authoritative; NOT importing %d clone identity/identities: %s\n",
		len(names), strings.Join(names, ", "))
	fmt.Fprintf(os.Stderr, "    (if one of these is wanted: koto pki client -creds %s <name>)\n", dstCreds)
}

func mergeClientsAllow(src, dst string) error {
	if !exists(src) {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, path := range []string{dst, src} { // dst first: installed entries keep their order
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
				continue
			}
			if fp := strings.ToLower(fields[0]); !seen[fp] {
				seen[fp] = true
				out = append(out, strings.TrimSpace(line))
				if path == src {
					fmt.Fprintf(os.Stderr, "  + client cert %s… from the clone's clients.allow\n", fp[:min(12, len(fp))])
				}
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return os.WriteFile(dst, []byte(strings.Join(out, "\n")+"\n"), 0o644)
}

// mergeTokens adds token entries the installed registry doesn't have yet.
// Existing names are left untouched: a working installed identity outranks
// whatever the clone happens to hold.
func mergeTokens(src, dst string) error {
	if !exists(src) {
		return nil
	}
	load := func(p string) (map[string]json.RawMessage, error) {
		m := map[string]json.RawMessage{}
		b, err := os.ReadFile(p)
		if err != nil {
			return m, nil // absent is empty, not an error
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, fmt.Errorf("%s is corrupt — fix it on disk first: %w", p, err)
		}
		return m, nil
	}
	from, err := load(src)
	if err != nil {
		return err
	}
	into, err := load(dst)
	if err != nil {
		return err
	}
	added := false
	for name, entry := range from {
		if _, ok := into[name]; !ok {
			into[name] = entry
			added = true
			// Out loud: an additive merge on upgrade resurrects an identity
			// the operator revoked in the installed registry but not in
			// the clone (audit L10). Naming it is the least this can do.
			fmt.Fprintf(os.Stderr, "  + client identity %q from the clone's tokens.json (revoke in %s if unwanted)\n", name, dst)
		}
	}
	if !added {
		return nil
	}
	b, err := json.MarshalIndent(into, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(dst, append(b, '\n'), 0o600)
}

// copyFile streams src to dst and keeps its holes (audit 2026-09-11 L34).
//
// It used to ReadFile the whole source and WriteFile it back, which for
// fcassets/rootfs.img — documented as ~2 GiB apparent and mostly holes — meant
// ~2 GiB of installer memory AND ~2 GiB of real blocks on the state disk for a
// file that occupies a fraction of that.
//
// Sparseness is preserved EXPLICITLY, by skipping runs of zeros rather than by
// hoping the runtime does it: io.Copy between two *os.File was measured on this
// host writing all 64 MiB of a fully sparse 64 MiB source (131072 blocks
// allocated), so `copy_file_range` is not something to rely on here. Block
// granularity, which is all a hole has anyway.
//
// The source is opened O_NONBLOCK and judged on the DESCRIPTOR, so a FIFO in
// the checkout is refused instead of blocking the installer forever at open(2)
// — which is what a plain os.Open does, before any mode check can run.
func copyFile(src, dst string) error {
	fd, err := syscall.Open(src, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	in := os.NewFile(uintptr(fd), src)
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("copy %s: not a regular file (%s)", src, info.Mode().Type())
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if err := copySparse(out, in, info.Size()); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// copySparse writes src to dst, seeking over all-zero blocks instead of writing
// them, and truncating to size so a trailing hole survives.
func copySparse(dst, src *os.File, size int64) error {
	const block = 64 << 10
	buf := make([]byte, block)
	zero := make([]byte, block)
	var at int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if bytes.Equal(buf[:n], zero[:n]) {
				if _, err := dst.Seek(int64(n), io.SeekCurrent); err != nil {
					return err
				}
			} else if _, err := dst.Write(buf[:n]); err != nil {
				return err
			}
			at += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	// A file that ends in a hole has nothing written past it, so the size has
	// to be set rather than implied.
	if at < size {
		at = size
	}
	return dst.Truncate(at)
}

// copySecretIfAbsent migrates a credential with a FIXED owner-only mode.
//
// copyFile preserves the source's permissions, which is right for the guest
// assets (the firecracker binary has to stay executable) and wrong for
// secrets: a clone whose creds/ was created under a loose umask, or copied off
// another machine, materialized a group- or world-readable CA key, client
// private key or bearer token in the installed state dir (audit M72). The
// destination mode is a property of what the file IS, not of where it came
// from.
//
// O_EXCL|O_NOFOLLOW rather than os.WriteFile: this runs against a path under a
// directory the installer just created, and "create it fresh or not at all" is
// both the containment and the already-present check.
func copySecretIfAbsent(src, dst string) error {
	if exists(dst) || !exists(src) {
		return nil
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(dst)
		return err
	}
	return f.Close()
}

// tightenSecretDir forces an owner-only mode on a credential directory that
// already exists. MkdirAll leaves an existing directory's mode alone, so a
// state dir seeded before this (or by hand) kept whatever it had — and the
// directory's mode is the last line of defense for every file in it.
func tightenSecretDir(dir string) {
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() && fi.Mode().Perm() != 0o700 {
		_ = os.Chmod(dir, 0o700)
	}
}

// installStatus reports the service state for the wizard's detect/verify.
func installStatus() (active bool, detail string) {
	if !installed() {
		return false, "not installed"
	}
	out, _ := exec.Command("systemctl", "is-active", "koto").Output()
	state := strings.TrimSpace(string(out))
	return state == "active", "service " + state
}

// installStopDaemon stops the running daemon before install changes anything.
//
// An install onto a live system used to replace the binary under the running
// service and restart it at the END — and it could not replace the guest
// assets at all, because every running VM boots from them. So the stop comes
// FIRST, with consent: it shuts down every running microVM (each gets the
// daemon's sync-and-unmount window), which is the operator's call to make.
// Declining leaves the system exactly as it was.
//
// `systemctl stop` succeeding is not the same sentence as "no daemon serves
// this state dir": a daemon started by hand has no unit to stop. So the stop is
// followed by the same /proc check uninstall uses, and install refuses while
// any daemon still serves the state dir it is about to change.
func installStopDaemon(o installOpts) error {
	u := o.ui
	if systemctlIsActive("koto") {
		u.warn("the koto service is running. Installing replaces its binary and the guest images,")
		u.warn("so it has to be stopped first: every running microVM is shut down (each gets its")
		u.warn("sync-and-unmount window), and the service is started again once install finishes.")
		if !u.yesno("Stop koto now?", true) {
			return fmt.Errorf("not stopped — nothing was changed. Re-run when the fleet can be stopped")
		}
		u.info("stopping the daemon — each guest gets up to 25s to unmount its workspace")
		if err := sudoRun(u, "systemctl", "stop", "koto"); err != nil {
			return fmt.Errorf("stop koto: %w — nothing was changed", err)
		}
		u.ok("service stopped")
	}
	if pid, cmd, found := runningKotoDaemon(o.stateDir); found {
		return fmt.Errorf("a koto daemon still serves %s (pid %d: %s) — stop it, then re-run; nothing was changed",
			o.stateDir, pid, cmd)
	}
	return nil
}

// installAsset puts src at dst unless dst already holds the same bytes, and
// reports whether it wrote. The write goes to dst.new and is renamed into
// place, so dst is never a half-copied image: an interrupted install leaves
// either the old asset or the new one.
func installAsset(src, dst string) (bool, error) {
	same, err := filesEqual(src, dst)
	if err != nil {
		return false, err
	}
	if same {
		return false, nil
	}
	tmp := dst + ".new"
	_ = os.Remove(tmp)
	if err := copyFile(src, tmp); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	return true, nil
}

// filesEqual compares two files byte for byte, stopping at the first
// difference. A missing dst is simply "not equal". Size is checked first, so
// the common "different build" case costs one stat each.
func filesEqual(a, b string) (bool, error) {
	fa, err := openRegular(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := openRegular(b)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer fb.Close()
	sa, err := fa.Stat()
	if err != nil {
		return false, err
	}
	sb, err := fb.Stat()
	if err != nil {
		return false, err
	}
	if sa.Size() != sb.Size() {
		return false, nil
	}
	const chunk = 1 << 20
	ba, bb := make([]byte, chunk), make([]byte, chunk)
	for {
		na, ea := io.ReadFull(fa, ba)
		nb, eb := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		if ea == io.EOF || ea == io.ErrUnexpectedEOF {
			return eb == io.EOF || eb == io.ErrUnexpectedEOF, nil
		}
		if ea != nil {
			return false, ea
		}
		if eb != nil {
			return false, eb
		}
	}
}

// openRegular opens path for reading only if it is a regular file, judging the
// DESCRIPTOR: opened O_NONBLOCK, so a FIFO is refused instead of blocking the
// installer at open(2) — the guard copyFile already has, which filesEqual runs
// before it and so needs too.
func openRegular(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s: not a regular file (%s)", path, fi.Mode().Type())
	}
	return f, nil
}

// leaveCloneRootfs says that a rootfs.img in the clone stays there. Only
// image=koto-default and the offline first boot of a group need one, and
// nothing signs the one in a clone.
func leaveCloneRootfs(o installOpts) {
	src := filepath.Join(o.root, "fcassets", "rootfs.img")
	if _, err := os.Lstat(src); err != nil {
		return
	}
	dst := filepath.Join(o.stateDir, "fcassets", "rootfs.img")
	has := "This host has none: groups with image=koto-default do not boot (move them: koto image apply fedora <group>), and the first group needs the network."
	if exists(dst) {
		has = "The one this host has stays as it is."
	}
	o.ui.warn("not installing fcassets/rootfs.img: it is not part of a signed release. %s If you built it yourself, copy it to %s by hand while the daemon is stopped.", has, dst)
}

// cloneStateItems are the clone paths that carry daemon state. creds/ is
// handled separately because it is a directory of individually named secrets.
var cloneStateItems = []string{"groups", "groups.json", "schedules.json", "goals.json", "metrics.jsonl"}

// warnUnmigratedCloneState names clone-side state and creds that a default
// install deliberately did not carry over, with the flag that would. Silence
// would strand a dev operator's groups without explanation.
func warnUnmigratedCloneState(o installOpts) {
	var left []string
	for _, n := range cloneStateItems {
		if exists(filepath.Join(o.root, n)) {
			left = append(left, n)
		}
	}
	if ents, err := os.ReadDir(filepath.Join(o.root, "creds")); err == nil && len(ents) > 0 {
		left = append(left, "creds/")
	}
	if len(left) == 0 {
		return
	}
	o.ui.warn("not importing %s from %s: clone state is not trusted. If this is your own dev checkout, re-run `koto install -migrate-clone` to move it into %s",
		strings.Join(left, ", "), o.root, o.stateDir)
}

// migrateCloneState is the opt-in (-migrate-clone) dev-checkout migration.
func migrateCloneState(o installOpts) error {
	// Migrate live state from a dev clone on first install. Without this an
	// install of an in-use clone silently starts empty and strands every
	// group workspace where it lay — the single most destructive-feeling
	// outcome of "upgrading", even though nothing is deleted.
	//
	// Never overwrites: each item moves only when the state dir has none.
	for _, f := range cloneStateItems {
		if err := migrateState(o, f); err != nil {
			return err
		}
	}

	// creds: MIGRATION ONLY. The wizard now runs after install and mints
	// straight into the state dir, so nothing here is the normal path — this
	// exists to carry an older install's clone-side creds across, and to pick
	// up a dev clone's identities on first install. Never overwrites.
	srcCreds := filepath.Join(o.root, "creds")
	dstCreds := filepath.Join(o.stateDir, "creds")
	tightenSecretDir(dstCreds)
	// anthropic-api-key belongs in this list: writeEnvFile reads it from the
	// STATE dir to fold into koto.env, so omitting it silently produced an
	// install with no credentials at all — the daemon starts and the API
	// answers, and every agent turn then fails on auth. Caught installing on
	// a clean machine; keep this list and writeEnvFile's reader in step.
	for _, f := range []string{"ca.crt", "ca.key", "server.crt", "server.key",
		"acl.json", ".credentials.json", "venice.key", "minimax.key", "anthropic-api-key"} {
		_ = copySecretIfAbsent(filepath.Join(srcCreds, f), filepath.Join(dstCreds, f))
	}
	// clients.allow and tokens.json are cumulative REGISTRIES, not one-shot
	// files: copy-if-absent left an upgrade's newly minted identities with a
	// cert in the state dir but no allowlist entry, so the client failed the
	// handshake with a bare "tls: bad certificate". Merge instead — additive
	// only, so an identity minted directly against the state dir is never
	// clobbered by a stale one in the clone.
	//
	// But ONLY on a first install (audit M32). Revoking a device is deleting
	// its line from clients.allow and its entry from tokens.json; an additive
	// merge on every upgrade put both back from a clone that predates the
	// revocation, and the `client-*`/`token-*` files are copied too, so
	// possession of the old certificate and token was enough to authenticate
	// again with the old roles. An install must not undo a security action.
	// Once the installed registries exist they are AUTHORITATIVE: the wizard
	// mints into the state dir (`koto pki client -creds <state>/creds`), so a
	// clone-side identity is legacy by construction. Skipped names are printed
	// with the command that would add them back deliberately.
	if err := seedIdentityRegistries(srcCreds, dstCreds); err != nil {
		return err
	}
	if entries, err := os.ReadDir(srcCreds); err == nil {
		for _, e := range entries {
			n := e.Name()
			if strings.HasPrefix(n, "client-") || strings.HasPrefix(n, "token-") {
				_ = copySecretIfAbsent(filepath.Join(srcCreds, n), filepath.Join(dstCreds, n))
			}
		}
	}
	return nil
}
