package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
)

const defaultAddr = "127.0.0.1:7414"

// bindPlan is the checked result of the -addr / -allow-remote / -tls-* flags.
type bindPlan struct {
	Addr   string
	Remote bool     // binds something other than loopback
	Ifaces []string // addresses the socket will be reachable on (remote only)
	TLS    *tls.Config
}

// checkAddr validates -addr. Loopback IP literals are always fine. Anything
// else (0.0.0.0, ::, an empty host, a LAN or tailnet IP) is refused unless
// allowRemote is set (operator decision 2026-12-14, contract v0). Hostnames
// stay refused either way: they could resolve to anything.
func checkAddr(addr string, allowRemote bool) (remote bool, err error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false, fmt.Errorf("-addr %q: %w", addr, err)
	}
	if port == "" {
		return false, fmt.Errorf("-addr %q: missing port", addr)
	}
	if host == "" {
		host = "0.0.0.0"
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false, fmt.Errorf("-addr %q: host must be an IP literal (e.g. 127.0.0.1:7414), not a hostname", addr)
	}
	if ip.IsLoopback() {
		return false, nil
	}
	if !allowRemote {
		return false, fmt.Errorf("-addr %s is not loopback: refusing to expose koto-web beyond this host. "+
			"Pass -allow-remote to bind it anyway (prefer 127.0.0.1 + tailscale serve)", addr)
	}
	return true, nil
}

// reachableOn names the interfaces a listener on host would answer on:
// every local address for an unspecified host, else the host itself.
// addrs is injectable for tests (nil means net.InterfaceAddrs).
func reachableOn(host string, addrs func() ([]net.Addr, error)) []string {
	ip := net.ParseIP(host)
	if host != "" && ip != nil && !ip.IsUnspecified() {
		return []string{host}
	}
	if addrs == nil {
		addrs = net.InterfaceAddrs
	}
	as, err := addrs()
	if err != nil {
		return []string{"all interfaces (listing failed: " + err.Error() + ")"}
	}
	var out []string
	for _, a := range as {
		s := a.String()
		if i := strings.IndexByte(s, '/'); i >= 0 {
			s = s[:i]
		}
		out = append(out, s)
	}
	return out
}

// loadTLS returns the server TLS config for -tls-cert/-tls-key. Both or
// neither must be given; neither means plain HTTP (nil config).
func loadTLS(certFile, keyFile string) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("-tls-cert and -tls-key must be given together")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

// planBind combines the flags into a bindPlan.
func planBind(addr string, allowRemote bool, certFile, keyFile string, addrs func() ([]net.Addr, error)) (*bindPlan, error) {
	remote, err := checkAddr(addr, allowRemote)
	if err != nil {
		return nil, err
	}
	tc, err := loadTLS(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	p := &bindPlan{Addr: addr, Remote: remote, TLS: tc}
	if remote {
		host, _, _ := net.SplitHostPort(addr)
		p.Ifaces = reachableOn(host, addrs)
	}
	return p, nil
}

// warnings are the loud startup notices for a plan, one line each.
func (p *bindPlan) warnings() []string {
	if !p.Remote {
		return nil
	}
	w := []string{
		"WARNING: -allow-remote: koto-web is reachable beyond loopback on " + strings.Join(p.Ifaces, ", ") +
			"; anyone who can reach it can try the login code. Prefer 127.0.0.1 + tailscale serve.",
	}
	if p.TLS == nil {
		w = append(w, "WARNING: remote bind without -tls-cert/-tls-key: the session cookie is Secure, so browsers "+
			"will not keep it over plain http on a non-localhost address. Login only works behind an https proxy "+
			"(e.g. tailscale serve).")
	}
	return w
}

// scheme is the URL scheme the bridge serves.
func (p *bindPlan) scheme() string {
	if p.TLS != nil {
		return "https"
	}
	return "http"
}
