// Command koto-web is the HTTP + WebSocket bridge between the MyGo web UI
// and the koto daemon gRPC API. Contract: goal/mygo-plan/contract.md.
// It binds 127.0.0.1:7414 by default; remote access goes through
// `tailscale serve`. Non-loopback binds (0.0.0.0, LAN, tailnet IPs) need an
// explicit -allow-remote and log a loud warning.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	addr := flag.String("addr", defaultAddr, "listen address (IP literal); non-loopback needs -allow-remote")
	allowRemote := flag.Bool("allow-remote", false, "allow a non-loopback -addr such as 0.0.0.0:7414 (exposes the login page to that network)")
	tlsCert := flag.String("tls-cert", "", "PEM certificate: serve https directly (needed for the Secure cookie on a remote bind without an https proxy)")
	tlsKey := flag.String("tls-key", "", "PEM private key for -tls-cert")
	static := flag.String("static", "dist/web", "directory with the built web UI")
	creds := flag.String("creds", "/koto-creds", "mTLS creds dir (ca.crt, client.crt, client.key); KOTO_CA/KOTO_CERT/KOTO_KEY override")
	noAuth := flag.Bool("no-auth", false, "skip the one-time-code login: anyone who reaches koto-web is logged in (development only; Origin==Host and the Host allowlist still apply)")
	voiceSock := flag.String("voice-socket", os.Getenv("KOTO_VOICE_SOCKET"), "the koto daemon's unix socket for voice messages (absolute path; default $KOTO_VOICE_SOCKET); unset: no voice messages")
	voiceFake := flag.Bool("voice-fake", false, "answer every voice message with a made-up text, without an engine (development only)")
	shellOn := flag.Bool("shell", false, "allow the shared terminal (sh_* frames): a logged-in browser gets a shell in the guest VMs, as the TUI's /shell")
	sessFile := flag.String("session-file", "", "keep login sessions in this file (0600, SHA-256 hashes only) so a restart does not log browsers out")
	pairURL := flag.String("pair-url", "", "the URL browsers open koto-web at, e.g. https://host.ts.net:8444/: the login code is also printed as a QR code of <pair-url>#pair=<code>, which logs the scanning browser in")
	watchStatic := flag.Bool("watch-static", false, "poll the -static dir and tell connected UIs to reload when a new build lands there (development: no bridge restart, so no logout)")
	sessionTTL := flag.Duration("session-ttl", defaultSessionTTL, "how long a login lasts without use, as the cookie's Max-Age too; every use by the logged-in browser starts it anew")
	var allowHosts stringList
	flag.Var(&allowHosts, "allow-host", "extra allowed Host header, host or host:port (repeatable), e.g. the tailnet name tailscale serve forwards; loopback names on the listen port are always allowed")
	flag.Parse()
	if *pairURL != "" {
		if u, err := url.Parse(*pairURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Fragment != "" {
			log.Fatalf("-pair-url %q: want an http(s) URL with a host and no fragment", *pairURL)
		}
	}
	plan, err := planBind(*addr, *allowRemote, *tlsCert, *tlsKey, nil)
	if err != nil {
		log.Fatal(err)
	}
	for _, w := range plan.warnings() {
		log.Print(w)
	}
	cli, cc, err := dial(dialConfigFromEnv(*creds))
	if err != nil {
		log.Fatal(err)
	}
	defer cc.Close()

	if *sessionTTL <= 0 {
		log.Fatal("-session-ttl must be > 0")
	}
	auth := newAuthStore(nil)
	auth.ttl = *sessionTTL
	if *sessFile != "" {
		if err := auth.loadSessions(*sessFile); err != nil {
			log.Fatalf("-session-file: %v", err)
		}
	}
	go auth.pruneLoop(pruneEvery, nil)
	printCode := func(c string) {
		if err := printPairing(os.Stdout, c, *pairURL, isTerminal(os.Stdout)); err != nil {
			log.Printf("koto-web: pairing QR: %v", err)
		}
	}
	printCode(auth.rotate())
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	go func() {
		for range usr1 {
			logoutAll(auth, func(l string) { fmt.Println(l) })
		}
	}()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			printCode(auth.rotate())
		}
	}()

	var hub *reloadHub
	if *watchStatic {
		hub = newReloadHub()
		go hub.watch(*static, time.Second, nil, func(rev string) { log.Printf("koto-web: new web build %s, clients told to reload", rev) })
	}
	if *shellOn {
		log.Print("koto-web: -shell on: logged-in browsers can open a shell in the guest VMs")
	}
	srv := newServer(auth, *static, newWSHandlerOpts(cli, hub, *shellOn, true))
	srv.files, srv.videos, srv.sender, srv.telemetry = cli, cli, cli, cli
	switch {
	case *voiceSock != "" && *voiceFake:
		log.Fatal("-voice-socket and -voice-fake exclude each other")
	case *voiceFake:
		srv.voice = fakeVoice{}
		log.Print("koto-web: WARNING -voice-fake: voice messages get a made-up text")
	case *voiceSock != "":
		if !filepath.IsAbs(*voiceSock) {
			log.Fatalf("-voice-socket %q: want an absolute path", *voiceSock)
		}
		srv.voice = voiceSocket{*voiceSock}
	}
	if *noAuth {
		srv.noAuth = true
		log.Print("koto-web: WARNING -no-auth: no login, anyone who reaches this address controls koto")
	}
	// A specific non-loopback bind IP (with -allow-remote) is reachable by
	// that literal, so allow it; 0.0.0.0 / :: is not a usable Host.
	extra := append([]string(nil), allowHosts...)
	if ip, _, err := net.SplitHostPort(plan.Addr); err == nil {
		if p := net.ParseIP(ip); p != nil && !p.IsLoopback() && !p.IsUnspecified() {
			extra = append(extra, plan.Addr)
		}
	}
	if srv.hosts, err = newHostAllow(plan.Addr, extra); err != nil {
		log.Fatal(err)
	}
	log.Printf("koto-web allowed hosts: loopback on the listen port + %v", extra)
	hs := &http.Server{
		Addr:              plan.Addr,
		Handler:           srv.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute, // a kept-alive connection between requests
		MaxHeaderBytes:    64 << 10,
		TLSConfig:         plan.TLS,
	}
	log.Printf("koto-web listening on %s://%s (static %s)", plan.scheme(), plan.Addr, *static)
	if plan.TLS != nil {
		log.Fatal(hs.ListenAndServeTLS("", ""))
	}
	log.Fatal(hs.ListenAndServe())
}
