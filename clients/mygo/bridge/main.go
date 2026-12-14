// Command koto-web is the loopback HTTP + WebSocket bridge between the MyGo
// web UI and the koto daemon gRPC API. Contract: goal/mygo-plan/contract.md.
// It binds 127.0.0.1 only; remote access goes through `tailscale serve`.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
)

const defaultAddr = "127.0.0.1:7414"

// checkAddr refuses anything that is not an explicit loopback IP literal:
// 0.0.0.0, ::, empty host, hostnames (which could resolve anywhere) and
// non-loopback IPs are all rejected.
func checkAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("-addr %q: %w", addr, err)
	}
	if port == "" {
		return fmt.Errorf("-addr %q: missing port", addr)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("-addr must be a loopback IP (e.g. 127.0.0.1:7414); refusing " + addr)
	}
	return nil
}

func main() {
	addr := flag.String("addr", defaultAddr, "listen address, loopback IP only")
	static := flag.String("static", "dist/web", "directory with the built web UI")
	creds := flag.String("creds", "/koto-creds", "mTLS creds dir (ca.crt, client.crt, client.key); KOTO_CA/KOTO_CERT/KOTO_KEY override")
	flag.Parse()
	if err := checkAddr(*addr); err != nil {
		log.Fatal(err)
	}
	cli, cc, err := dial(dialConfigFromEnv(*creds))
	if err != nil {
		log.Fatal(err)
	}
	defer cc.Close()
	_ = cli
	_ = static
	fmt.Fprintln(os.Stderr, "koto-web: skeleton, HTTP layer not wired yet")
}
