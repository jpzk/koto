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
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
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
	_ = cli // consumed by the WS layer (ws.go, ledger item 4)

	auth := newAuthStore(nil)
	printCode := func(c string) {
		fmt.Fprintf(os.Stdout, "koto-web login code (single use, expires in %s): %s\n", codeTTL, c)
	}
	printCode(auth.rotate())
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			printCode(auth.rotate())
		}
	}()

	srv := newServer(auth, *static, nil)
	hs := &http.Server{
		Addr:              *addr,
		Handler:           srv.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	log.Printf("koto-web listening on http://%s (static %s)", *addr, *static)
	log.Fatal(hs.ListenAndServe())
}
