package main

import (
	"bufio"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// `koto web pair`: show a fresh koto web pairing QR code (or, with --code,
// the login code) in THIS terminal. It asks the running daemon over its
// private unix socket (<state>/run/web-pair.sock, web.go servePair), which
// rotates koto-web's one-time code and hands back what koto-web printed.
// The code is never written to a file or the daemon log on the way.

func webCliUsage() {
	fmt.Fprintln(os.Stderr, `usage: koto web pair [--code] [--state DIR]
       koto web logout-all [--state DIR]

pair: rotates koto web's one-time login code and prints a pairing QR code here:
scan it with a phone and the browser opens koto web logged in. Any earlier
code stops working. Needs a daemon started with --web and --web-pair-url.

logout-all: logs every browser out of koto web at once; open pages, guest shells
and videos end too, and an unused login code dies. For a lost device.

Run both as the daemon's user (they are admin actions).

  --code       (pair) print the login code instead of a QR code
  --state DIR  daemon state dir (default $KOTO_HOME, else /var/lib/koto)`)
}

func webCliMain(args []string) {
	if len(args) > 0 && args[0] == "logout-all" {
		webLogoutAllMain(args[1:])
		return
	}
	if len(args) == 0 || args[0] != "pair" {
		webCliUsage()
		os.Exit(2)
	}
	fs := flag.NewFlagSet("web pair", flag.ExitOnError)
	fs.Usage = webCliUsage
	code := fs.Bool("code", false, "print the login code instead of a QR code")
	state := fs.String("state", "", "daemon state dir")
	_ = fs.Parse(args[1:])
	dir := webCliStateDir(*state)
	kind := "qr"
	if *code {
		kind = "code"
	}
	rows, err := webPairRequest(webPairSockPath(dir), kind, 15*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "koto web pair: %v\n", err)
		os.Exit(1)
	}
	for _, r := range rows {
		fmt.Println(r)
	}
	if kind == "qr" {
		fmt.Println("scan with the phone: opens koto web logged in (single use, 10 min)")
	} else {
		fmt.Println("single use, 10 min")
	}
}

func webCliStateDir(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if h := os.Getenv("KOTO_HOME"); h != "" {
		return h
	}
	if _, err := os.Stat(filepath.Join("run", "web-pair.sock")); err == nil {
		if wd, err := os.Getwd(); err == nil {
			return wd
		}
	}
	return defaultStateDir
}

func webPairRequest(sock, kind string, timeout time.Duration) ([]string, error) {
	c, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		if os.IsNotExist(err) || strings.Contains(err.Error(), "no such file") {
			return nil, fmt.Errorf("%s: no daemon serving koto web here (start it with --web; or pass --state)", sock)
		}
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	if _, err := fmt.Fprintf(c, "%s\n", kind); err != nil {
		return nil, err
	}
	br := bufio.NewReader(c)
	head, err := br.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("no answer from the daemon: %v", err)
	}
	head = strings.TrimRight(head, "\n")
	if strings.HasPrefix(head, "ERR ") {
		return nil, fmt.Errorf("%s", strings.TrimPrefix(head, "ERR "))
	}
	if head != "OK "+kind {
		return nil, fmt.Errorf("unexpected answer from the daemon")
	}
	var rows []string
	for {
		l, err := br.ReadString('\n')
		if l != "" {
			rows = append(rows, strings.TrimRight(l, "\n"))
		}
		if err != nil {
			break
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("empty answer from the daemon")
	}
	return rows, nil
}

// `koto web logout-all`: every koto web login ends now, on every device. Same
// socket and same gates as pair; the answer is how many sessions there were.
func webLogoutAllMain(args []string) {
	fs := flag.NewFlagSet("web logout-all", flag.ExitOnError)
	fs.Usage = webCliUsage
	state := fs.String("state", "", "daemon state dir")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		webCliUsage()
		os.Exit(2)
	}
	rows, err := webPairRequest(webPairSockPath(webCliStateDir(*state)), "logout", 15*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "koto web logout-all: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("%s koto web sessions logged out\n", rows[0])
}
