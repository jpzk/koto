package main

import (
	"fmt"
	"strings"
)

// The installer side of koto web (web.go): the --web* flags become part of
// the unit's ExecStart, so `systemctl cat koto` shows whether koto web runs
// and where it binds.

// webUnitExampleArgs is the commented-out example a default unit carries
// above its ExecStart: koto web stays off until the operator opts in, but
// the switch is right there in `systemctl cat koto`. HOST is a placeholder
// the operator replaces with their tailnet name (a test keeps the example
// itself valid flags).
const webUnitExampleArgs = "--web 127.0.0.1:7414 --web-allow-host HOST.ts.net --web-pair-url https://HOST.ts.net:8444/"

const webUnitExampleComment = `# koto web (the browser UI). To enable: replace the ExecStart below with this one,
# set your tailnet host, then: systemctl daemon-reload && systemctl restart koto
#ExecStart=/usr/local/bin/koto daemon ` + webUnitExampleArgs

// webUnitArgs renders the ExecStart suffix (" --web ADDR ..."), or "" with
// koto web off. Every value passes webConfig.validate (no control
// characters, no whitespace, nothing ExecStart expands or unquotes, audit
// M67) and webUnitPathsVisible (files the unit's sandbox can actually see).
func webUnitArgs(w *webConfig) (string, error) {
	if w == nil {
		return "", nil
	}
	if err := w.validate(); err != nil {
		return "", err
	}
	if !w.enabled() {
		return "", nil
	}
	if err := webUnitPathsVisible(w); err != nil {
		return "", err
	}
	return " " + strings.Join(w.daemonArgs(), " "), nil
}

// webUnitPathsVisible refuses file flags the unit's own sandbox would hide:
// ProtectHome hides /home, /root and /run/user, and PrivateTmp gives the
// service its own empty /tmp and /var/tmp. koto-web would fail to start on
// every boot with a "no such file" the operator never sees at install time.
func webUnitPathsVisible(w *webConfig) error {
	for _, p := range []struct{ name, v string }{
		{"web-tls-cert", w.TLSCert}, {"web-tls-key", w.TLSKey}, {"web-static", w.Static}, {"web-bin", w.Bin},
	} {
		if p.v == "" {
			continue
		}
		for _, hidden := range []string{"/home", "/root", "/run/user", "/tmp", "/var/tmp"} {
			if p.v == hidden || strings.HasPrefix(p.v, hidden+"/") {
				return fmt.Errorf("--%s %s: the service cannot see %s (ProtectHome/PrivateTmp); "+
					"put it under %s or /etc/koto", p.name, p.v, hidden, webLibDir)
			}
		}
	}
	return nil
}

// webFromUnit recovers the --web* flags from an installed unit's ExecStart,
// so an upgrade (`koto install` again, `koto update`) keeps koto web as the
// operator configured it instead of silently switching it off. nil when the
// unit has none (or cannot be parsed: then the operator passes them again).
func webFromUnit(unit string) *webConfig {
	for _, line := range strings.Split(unit, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart=/usr/local/bin/koto daemon")
		if !ok {
			continue
		}
		args := strings.Fields(rest)
		if len(args) == 0 {
			return nil
		}
		w, err := parseDaemonArgs(args)
		if err != nil || !w.enabled() {
			return nil
		}
		return w
	}
	return nil
}

// installWebOpt: the parsed install flags, or nil when none were given (keep
// the installed unit's).
func installWebOpt(w *webConfig) *webConfig {
	if w.enabled() {
		return w
	}
	return nil
}
