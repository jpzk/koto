package main

import (
	"fmt"
	"os"
)

// kotoVersion is stamped by the build (-ldflags "-X main.kotoVersion=...");
// "dev" means an unstamped `go build`/`go run` from the clone.
var kotoVersion = "dev"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: koto daemon|ctl|spawn|setup|claude-login|openai-login|venice-login|minimax-login|image|budget|audit|install|update|uninstall|tui|pki|web|voice|version")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "daemon":
		daemonMain()
	case "fcjail":
		// Internal: the re-exec'd Firecracker jailer shim. Runs in fresh
		// namespaces created by fcJailCommand, sets up the chroot, drops
		// privilege, and execs Firecracker. Never returns on success.
		fcjailMain()
	case "voicejail":
		// Internal: the same for the speech helper (voicejail.go).
		voicejailMain()
	case "ctl":
		// Host-side CLI client for the daemon's gRPC API — the surface
		// coding agents drive. Same binary, dials the running daemon; auth
		// and authorization are the mTLS + bearer token + role ACL every
		// other client goes through.
		ctlCliMain(os.Args[2:])
	case "setup":
		// First-run wizard: host checks, image + guest-asset builds, PKI,
		// credentials, install, smoke test. Safe to re-run — every step
		// detects whether it is already satisfied.
		setupMain(os.Args[2:])
	case "claude-login":
		// Connect or refresh the LLM credentials the proxy injects. Split
		// out of the wizard because the answer to a mid-flight 401 should
		// not be a step that restarts the daemon and stops every microVM.
		claudeLoginMain(os.Args[2:])
	case "openai-login":
		// Same, for groups on provider "openai" (Codex): device-code
		// ChatGPT login or an API key, held host-side.
		openaiLoginMain(os.Args[2:])
	case "venice-login":
		// Venice API key, checked with Venice before it is stored.
		providerLoginMain(providerVenice, os.Args[2:])
	case "minimax-login":
		// MiniMax key (M Plan subscription key or API key), checked first.
		providerLoginMain(providerMinimax, os.Args[2:])
	case "uninstall":
		// The inverse of install, and only of install: stops the service and
		// removes the unit and binaries, keeping every byte of state unless
		// --purge says otherwise.
		uninstallMain(os.Args[2:])
	case "update":
		// Check for a newer release and install it through the embedded,
		// signature-verifying installer (update.go).
		updateMain(os.Args[2:])
	case "install":
		// Install (or upgrade) koto as a systemd service backed by a state
		// directory, so it survives a reboot and outlives this clone.
		installMain(os.Args[2:])
	case "tui":
		// Attach the terminal UI to an installed daemon (the `make tui`
		// counterpart for a non-clone install).
		tuiMain(os.Args[2:])
	case "userns-check":
		// Verify this host can give the jailer what it needs (ns-root over a
		// subuid range) without a container. Also the integration test's
		// entry point.
		usernsProbeMain()
	case "spawn":
		// Shorthand for `koto ctl spawn` (koto spawn <group> --image <name>);
		// with --image it defaults to the admin client tui (spawnCliIdentity).
		ctlSpawn(os.Args[2:], true)
	case "image":
		// OCI image catalog (docs/images.md): add/ls/inspect/rm/gc/update/
		// apply/rollback over the admin-only Image rpc.
		imageCliMain(os.Args[2:])
	case "budget":
		// Operator budget: windows, spend, caps and prices per (provider,
		// auth). A gRPC client like ctl; the verb is admin-only.
		budgetCliMain(os.Args[2:])
	case "pki":
		// Private CA / server cert / client identities, in Go — the
		// openssl-free counterpart of the Makefile's pki-* targets.
		pkiCliMain(os.Args[2:])
	case "audit":
		// Offline verification of the security audit spool (audit.go).
		auditCliMain(os.Args[2:])
	case "web":
		// koto web (the browser client) served by the daemon (web.go):
		// `koto web pair` shows a pairing QR in this terminal.
		// `koto web logout-all` ends every browser login.
		webCliMain(os.Args[2:])
	case "voice":
		// Get or delete the speech helper and model of koto web's voice
		// messages (voice_install.go).
		voiceMain(os.Args[2:])
	case "version":
		fmt.Println(kotoVersion)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", os.Args[1])
		os.Exit(2)
	}
}
