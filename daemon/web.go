package main

// koto web, served by the daemon (docs/web.md). `koto daemon --web ADDR`
// runs koto-web (clients/mygo/bridge, its own binary and module) as a
// supervised child: started once the gRPC listener is up, restarted with
// backoff when it exits, stopped with the daemon. Everything about it is
// configured by daemon flags, so the systemd unit's ExecStart is the one
// place that says whether koto web runs and where it binds.
//
// Secrets handling, the reason this file is longer than a fork/exec:
//   - koto-web authenticates to the daemon as its own client identity "web"
//     (creds/client-web.{crt,key} + creds/token-web, minted here like any
//     `koto pki client`). The token reaches the child in its environment,
//     never on argv (argv is world-readable in /proc).
//   - koto-web prints its one-time login code, and with -pair-url a QR code
//     that encodes it, on stdout. Both are bearer secrets for the whole
//     fleet, so neither may reach the daemon log (journal, OTLP, TUI log
//     pane). The stdout filter below redacts the code line and swallows the
//     marker-framed QR block; `koto web pair` (web_cli.go) is the only way
//     to see one, delivered over a private unix socket to the caller's
//     terminal.

import (
	"bufio"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Default install locations of the optional web assets (Makefile koto-web /
// web-static, docs/web.md): the bridge binary and the static bundle.
const (
	webLibDir        = "/usr/local/lib/koto"
	webDefaultBin    = webLibDir + "/koto-web"
	webDefaultStatic = webLibDir + "/web"
	webClientName    = "web"
)

// webConfig is the --web* flag set. Zero value (Addr "") = no koto web.
type webConfig struct {
	Addr       string
	AllowHosts []string
	PairURL    string
	Shell      bool
	TLSCert    string
	TLSKey     string
	Static     string
	Bin        string
}

func (w *webConfig) enabled() bool { return w != nil && w.Addr != "" }

type webHostList struct{ l *[]string }

func (h webHostList) String() string {
	if h.l == nil {
		return ""
	}
	return strings.Join(*h.l, ",")
}
func (h webHostList) Set(v string) error { *h.l = append(*h.l, v); return nil }

// registerWebFlags declares the --web* flags on fs (the daemon's and the
// installer's flag sets share them, so the unit says what the daemon parses).
func registerWebFlags(fs *flag.FlagSet, w *webConfig) {
	fs.StringVar(&w.Addr, "web", "", "serve koto web (koto-web) on this IP:PORT, e.g. 127.0.0.1:7414 (unset: no koto web)")
	fs.Var(webHostList{&w.AllowHosts}, "web-allow-host", "extra Host header koto-web accepts, host or host:port (repeatable), e.g. the tailscale serve name")
	fs.StringVar(&w.PairURL, "web-pair-url", "", "URL browsers open koto web at (https://host.ts.net:8444/): `koto web pair` shows a QR code of it")
	fs.BoolVar(&w.Shell, "web-shell", false, "allow the shared terminal in koto web (a logged-in browser gets a shell in the guest VMs)")
	fs.StringVar(&w.TLSCert, "web-tls-cert", "", "PEM certificate koto-web serves https with (required for a non-loopback --web)")
	fs.StringVar(&w.TLSKey, "web-tls-key", "", "PEM key for --web-tls-cert")
	fs.StringVar(&w.Static, "web-static", "", "web client bundle directory (default "+webDefaultStatic+")")
	fs.StringVar(&w.Bin, "web-bin", "", "koto-web binary (default "+webDefaultBin+", else koto-web next to koto)")
}

// webArgSafe is the character rule for every value that lands in the unit's
// ExecStart and in the child's argv: printable ASCII without whitespace and
// without the characters systemd's ExecStart parser gives a meaning to
// (quotes, backslash, $ and % expansion, ; ), on top of unitSafeValue's
// control-character rule (audit M67). Nothing legitimate here needs them;
// refusing beats quoting a value two different parsers read.
func webArgSafe(flagName, v string) error {
	if err := unitSafeValue(v); err != nil {
		return fmt.Errorf("--%s: %v", flagName, err)
	}
	for _, r := range v {
		if r < 0x21 || r > 0x7e {
			return fmt.Errorf("--%s %q: control character, space or non-ASCII byte", flagName, v)
		}
		if strings.ContainsRune(`"'\$%;`+"`", r) {
			return fmt.Errorf("--%s %q: character %q is not allowed", flagName, v, r)
		}
	}
	return nil
}

// webAddrLoopback validates ADDR (IP literal + port, as koto-web demands)
// and says whether it is loopback.
func webAddrLoopback(addr string) (bool, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false, fmt.Errorf("--web %q: want IP:PORT (e.g. 127.0.0.1:7414): %v", addr, err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false, fmt.Errorf("--web %q: host must be an IP literal", addr)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || port != strconv.Itoa(n) {
		return false, fmt.Errorf("--web %q: port must be 1-65535", addr)
	}
	return ip.IsLoopback(), nil
}

// webHostOK: host or host:port, DNS-ish name or IP literal.
func webHostOK(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, r := range h {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '.' || r == '-' || r == ':' || r == '[' || r == ']' || r == '_'
		if !ok {
			return false
		}
	}
	if host, port, err := net.SplitHostPort(h); err == nil {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
		return host != ""
	}
	return !strings.ContainsAny(h, "[]") || net.ParseIP(strings.Trim(h, "[]")) != nil
}

// validate checks every value. It runs at daemon start AND in the installer,
// before anything is written to the unit.
func (w *webConfig) validate() error {
	if !w.enabled() {
		if len(w.AllowHosts) > 0 || w.PairURL != "" || w.Shell || w.TLSCert != "" || w.TLSKey != "" ||
			w.Static != "" || w.Bin != "" {
			return errors.New("--web-* flags given without --web ADDR")
		}
		return nil
	}
	if err := webArgSafe("web", w.Addr); err != nil {
		return err
	}
	loop, err := webAddrLoopback(w.Addr)
	if err != nil {
		return err
	}
	for _, h := range w.AllowHosts {
		if err := webArgSafe("web-allow-host", h); err != nil {
			return err
		}
		if !webHostOK(h) {
			return fmt.Errorf("--web-allow-host %q: want host or host:port", h)
		}
	}
	if w.PairURL != "" {
		if err := webArgSafe("web-pair-url", w.PairURL); err != nil {
			return err
		}
		u, err := url.Parse(w.PairURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Fragment != "" ||
			u.User != nil || u.RawQuery != "" || !webHostOK(u.Host) {
			return fmt.Errorf("--web-pair-url %q: want http(s)://host[:port]/path, no userinfo, query or fragment", w.PairURL)
		}
	}
	if (w.TLSCert == "") != (w.TLSKey == "") {
		return errors.New("--web-tls-cert and --web-tls-key go together")
	}
	if !loop && w.TLSCert == "" {
		return fmt.Errorf("--web %s is not loopback: it needs --web-tls-cert and --web-tls-key "+
			"(or bind 127.0.0.1 and put an https proxy such as tailscale serve in front)", w.Addr)
	}
	for _, p := range []struct{ name, v string }{
		{"web-tls-cert", w.TLSCert}, {"web-tls-key", w.TLSKey}, {"web-static", w.Static}, {"web-bin", w.Bin},
	} {
		if p.v == "" {
			continue
		}
		if err := webArgSafe(p.name, p.v); err != nil {
			return err
		}
		if !filepath.IsAbs(p.v) {
			return fmt.Errorf("--%s %q: want an absolute path", p.name, p.v)
		}
	}
	return nil
}

// daemonArgs renders the flags back, for the unit's ExecStart. Every value
// has passed validate (webArgSafe), so no quoting is needed or done.
func (w *webConfig) daemonArgs() []string {
	if !w.enabled() {
		return nil
	}
	a := []string{"--web", w.Addr}
	for _, h := range w.AllowHosts {
		a = append(a, "--web-allow-host", h)
	}
	if w.PairURL != "" {
		a = append(a, "--web-pair-url", w.PairURL)
	}
	if w.Shell {
		a = append(a, "--web-shell")
	}
	for _, p := range [][2]string{{"--web-tls-cert", w.TLSCert}, {"--web-tls-key", w.TLSKey},
		{"--web-static", w.Static}, {"--web-bin", w.Bin}} {
		if p[1] != "" {
			a = append(a, p[0], p[1])
		}
	}
	return a
}

// parseDaemonArgs parses `koto daemon` flags (only the --web* set exists).
func parseDaemonArgs(args []string) (*webConfig, error) {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	w := &webConfig{}
	registerWebFlags(fs, w)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return w, w.validate()
}

func daemonUsage() {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	registerWebFlags(fs, &webConfig{})
	fmt.Fprintln(os.Stderr, "usage: koto daemon [--web IP:PORT [--web-allow-host H]... [--web-pair-url URL] [--web-shell] [--web-tls-cert F --web-tls-key F] [--web-static DIR] [--web-bin PATH]]")
	fs.SetOutput(os.Stderr)
	fs.PrintDefaults()
}

// ---- resolution of defaults ----------------------------------------------

func (w *webConfig) bin() string {
	if w.Bin != "" {
		return w.Bin
	}
	if exists(webDefaultBin) {
		return webDefaultBin
	}
	if self, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(self), "koto-web"); exists(p) {
			return p
		}
	}
	return webDefaultBin
}

func (w *webConfig) static() string {
	if w.Static != "" {
		return w.Static
	}
	return webDefaultStatic
}

// childArgs is koto-web's argv (after argv[0]). No secrets: the token goes
// in the environment (webChildEnv).
func (w *webConfig) childArgs(stateDir string) []string {
	a := []string{"-addr", w.Addr, "-static", w.static(),
		"-creds", filepath.Join(stateDir, "creds"),
		"-session-file", filepath.Join(stateDir, "web", "sessions.json")}
	if loop, _ := webAddrLoopback(w.Addr); !loop {
		a = append(a, "-allow-remote")
	}
	if w.TLSCert != "" {
		a = append(a, "-tls-cert", w.TLSCert, "-tls-key", w.TLSKey)
	}
	for _, h := range w.AllowHosts {
		a = append(a, "-allow-host", h)
	}
	if w.PairURL != "" {
		a = append(a, "-pair-url", w.PairURL)
	}
	if w.Shell {
		a = append(a, "-shell")
	}
	return a
}

// ---- the "web" client identity --------------------------------------------

// webEnsureCreds makes sure creds/ holds a usable identity for koto-web and
// returns its token. Reused when the cert chains to the CA, is outside the
// renewal window, is in clients.allow and the token file matches the hash
// in tokens.json; minted (pkiClient, role admin: koto web is a full operator
// client, like the TUI) otherwise. A re-mint drops the old certificate's
// clients.allow line so a replaced identity does not stay valid.
func webEnsureCreds(credsDir string) (string, error) {
	if why := webCredsProblem(credsDir); why == "" {
		b, err := os.ReadFile(filepath.Join(credsDir, "token-"+webClientName))
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	} else if why != "absent" {
		emitLogf("web", "info", "koto-web client identity: %s, minting a new one", why)
	}
	old := webAllowLines(credsDir)
	tok, err := pkiClient(credsDir, webClientName, []string{"admin"})
	if err != nil {
		return "", fmt.Errorf("mint client %q: %w", webClientName, err)
	}
	if len(old) > 0 {
		if err := webDropAllow(credsDir, old); err != nil {
			emitLogf("web", "error", "clients.allow: drop replaced %s cert: %v", webClientName, err)
		}
	}
	emitLogf("web", "info", "koto-web client identity %q minted in %s", webClientName, credsDir)
	return tok, nil
}

func webCredsProblem(credsDir string) string {
	crtPath := filepath.Join(credsDir, "client-"+webClientName+".crt")
	if _, err := os.Stat(crtPath); err != nil {
		return "absent"
	}
	cert, err := pkiReadCert(crtPath)
	if err != nil {
		return "certificate unreadable"
	}
	if _, err := pkiReadKey(filepath.Join(credsDir, "client-"+webClientName+".key")); err != nil {
		return "key unreadable"
	}
	ca, err := pkiReadCert(filepath.Join(credsDir, "ca.crt"))
	if err != nil {
		return "ca.crt unreadable"
	}
	if cert.CheckSignatureFrom(ca) != nil {
		return "certificate does not chain to this CA"
	}
	if time.Now().Add(pkiRenewWindow).After(cert.NotAfter) {
		return "certificate expires within the renewal window"
	}
	if !webCertAllowed(credsDir, cert) {
		return "certificate not in clients.allow"
	}
	tok, err := os.ReadFile(filepath.Join(credsDir, "token-"+webClientName))
	if err != nil || len(strings.TrimSpace(string(tok))) == 0 {
		return "token file missing"
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(string(tok))))
	var toks map[string]json.RawMessage
	b, err := os.ReadFile(filepath.Join(credsDir, "tokens.json"))
	if err != nil || json.Unmarshal(b, &toks) != nil {
		return "tokens.json unreadable"
	}
	var ent struct {
		Hash string `json:"hash"`
	}
	if json.Unmarshal(toks[webClientName], &ent) != nil || ent.Hash != hex.EncodeToString(sum[:]) {
		return "token not registered in tokens.json"
	}
	return ""
}

func webCertAllowed(credsDir string, cert *x509.Certificate) bool {
	fp := sha256.Sum256(cert.Raw)
	b, err := os.ReadFile(filepath.Join(credsDir, "clients.allow"))
	if err != nil {
		return false
	}
	want := hex.EncodeToString(fp[:])
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 1 && strings.EqualFold(f[0], want) {
			return true
		}
	}
	return false
}

// webAllowLines are the clients.allow fingerprints currently named "web".
func webAllowLines(credsDir string) map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(filepath.Join(credsDir, "clients.allow"))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[1] == webClientName {
			out[strings.ToLower(f[0])] = true
		}
	}
	return out
}

func webDropAllow(credsDir string, drop map[string]bool) error {
	unlock, err := pkiLockCreds(credsDir)
	if err != nil {
		return err
	}
	defer unlock()
	p := filepath.Join(credsDir, "clients.allow")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	var keep []string
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[1] == webClientName && drop[strings.ToLower(f[0])] {
			continue
		}
		keep = append(keep, line)
	}
	tmpf, err := os.CreateTemp(credsDir, ".clients.allow.*")
	if err != nil {
		return err
	}
	tmp := tmpf.Name()
	tmpf.Close()
	if err := pkiWriteFile(tmp, []byte(strings.Join(keep, "\n")+"\n"), 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

// ---- output filter ---------------------------------------------------------

// Marker strings koto-web frames its secrets with (bridge/main.go printCode).
const (
	webMarkCode    = "koto-web login code"
	webMarkQRBegin = "koto-web pairing QR begin"
	webMarkQREnd   = "koto-web pairing QR end"
	// Not a secret: the answer to `koto web logout-all` (bridge/live.go).
	webMarkLogout = "koto-web sessions logged out"
	webQRMaxLines = 200 // a version-40 QR is 185 rows at 2 per line: ~97
)

// webFilter turns koto-web's output into daemon log lines with the login
// code and the pairing QR removed. QR blocks and code lines are offered to a
// waiting `koto web pair` (deliver) instead; with no taker they are dropped.
// One filter per stream: the QR state machine must never see the other
// stream's lines spliced into a block.
type webFilter struct {
	log     func(string)
	deliver func(kind string, payload []string) bool // kind "qr", "code" or "logout"
	inQR    bool
	qr      []string
}

func (f *webFilter) line(s string) {
	if f.inQR {
		if strings.Contains(s, webMarkQREnd) {
			f.inQR = false
			rows := f.qr
			f.qr = nil
			if f.deliver != nil && f.deliver("qr", rows) {
				f.log("pairing QR handed to `koto web pair`")
			} else {
				f.log("pairing QR printed: <redacted> (`koto web pair` shows one)")
			}
			return
		}
		if len(f.qr) >= webQRMaxLines {
			// No end marker: whatever this is, it followed a begin marker,
			// so it stays out of the log. Drop the block and resync.
			f.inQR = false
			f.qr = nil
			f.log("pairing QR block without end marker: <redacted>")
			return
		}
		f.qr = append(f.qr, s)
		return
	}
	switch {
	case strings.Contains(s, webMarkQRBegin):
		f.inQR = true
		f.qr = nil
	case strings.Contains(s, webMarkCode):
		code := ""
		if i := strings.LastIndex(s, ": "); i >= 0 {
			code = strings.TrimSpace(s[i+2:])
		}
		if code != "" && f.deliver != nil && f.deliver("code", []string{code}) {
			f.log(webMarkCode + ": <redacted>, handed to `koto web pair --code`")
		} else {
			f.log(webMarkCode + ": <redacted>")
		}
	case strings.Contains(s, webMarkLogout+": "):
		_, n, _ := strings.Cut(s, webMarkLogout+": ")
		if f.deliver != nil {
			f.deliver("logout", []string{strings.TrimSpace(n)})
		}
		f.log(s)
	default:
		f.log(s)
	}
}

// run reads r line by line. Lines past 64 KiB are cut (never split into a
// second record), and a read error drains the rest so the child never blocks
// on a full pipe.
func (f *webFilter) run(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			f.line(strings.TrimRight(string(line), "\r\n"))
			for err == bufio.ErrBufferFull { // discard the rest of the long line
				_, err = br.ReadSlice('\n')
			}
			if err != nil && err != bufio.ErrBufferFull {
				break
			}
			continue
		}
		if len(line) > 0 {
			f.line(strings.TrimRight(string(line), "\r\n"))
		}
		if err != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, r)
}

// ---- supervisor -----------------------------------------------------------

type webSupervisor struct {
	cfg      *webConfig
	stateDir string
	endpoint string // daemon gRPC host:port koto-web dials
	srvName  string // TLS server name for it ("" = the endpoint's host)

	mu      sync.Mutex
	cmd     *exec.Cmd
	stopped bool
	stopCh  chan struct{}
	done    chan struct{}
	voice   *voiceServer // nil: koto-web gets no voice socket
	pairMu  sync.Mutex   // one `koto web pair` at a time
	waiter  chan webPayload
	waitFor string

	// test seams
	backoffMin, backoffMax, stableAfter, killAfter time.Duration
}

type webPayload struct {
	kind string
	rows []string
}

var webSup *webSupervisor

func newWebSupervisor(cfg *webConfig, stateDir, endpoint, srvName string) *webSupervisor {
	return &webSupervisor{cfg: cfg, stateDir: stateDir, endpoint: endpoint, srvName: srvName,
		stopCh: make(chan struct{}), done: make(chan struct{}),
		backoffMin: time.Second, backoffMax: time.Minute, stableAfter: time.Minute, killAfter: 3 * time.Second}
}

// webEndpoint is what koto-web dials: the gRPC listen address, with an
// unspecified bind (0.0.0.0 / ::) replaced by loopback.
func webEndpoint(bindAddr, port string) string {
	if ip := net.ParseIP(bindAddr); ip != nil && ip.IsUnspecified() {
		if ip.To4() != nil {
			bindAddr = "127.0.0.1"
		} else {
			bindAddr = "::1"
		}
	}
	return net.JoinHostPort(bindAddr, port)
}

// webServerName picks a name the daemon's server.crt is valid for when the
// endpoint IP is not among its IP SANs (a custom -san set): koto-daemon if
// present, else the first DNS SAN.
func webServerName(crtPath, endpoint string) string {
	cert, err := pkiReadCert(crtPath)
	if err != nil {
		return ""
	}
	host, _, _ := net.SplitHostPort(endpoint)
	if ip := net.ParseIP(host); ip != nil {
		for _, s := range cert.IPAddresses {
			if s.Equal(ip) {
				return ""
			}
		}
	}
	for _, d := range cert.DNSNames {
		if d == "koto-daemon" {
			return d
		}
	}
	if len(cert.DNSNames) > 0 {
		return cert.DNSNames[0]
	}
	return ""
}

func (s *webSupervisor) env(token string) []string {
	creds := filepath.Join(s.stateDir, "creds")
	e := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + filepath.Join(s.stateDir, "web"),
		"LANG=C.UTF-8",
		"KOTO_ENDPOINT=" + s.endpoint,
		"KOTO_CA=" + filepath.Join(creds, "ca.crt"),
		"KOTO_CERT=" + filepath.Join(creds, "client-"+webClientName+".crt"),
		"KOTO_KEY=" + filepath.Join(creds, "client-"+webClientName+".key"),
		"KOTO_TOKEN=" + token,
	}
	if s.srvName != "" {
		e = append(e, "KOTO_SERVER_NAME="+s.srvName)
	}
	return e
}

// start launches the supervision loop. Returns at once.
func (s *webSupervisor) start() {
	go s.loop()
}

func (s *webSupervisor) loop() {
	defer close(s.done)
	backoff := s.backoffMin
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}
		began := time.Now()
		err := s.runOnce()
		select {
		case <-s.stopCh:
			return
		default:
		}
		if shuttingDown.Load() {
			return
		}
		if time.Since(began) >= s.stableAfter {
			backoff = s.backoffMin
		}
		emitLogf("web", "error", "koto-web exited (%v); restarting in %s", err, backoff)
		select {
		case <-s.stopCh:
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > s.backoffMax {
			backoff = s.backoffMax
		}
	}
}

// voiceArgs tells koto-web about the voice socket (voice.go), only when voice
// messages are installed: a koto-web that does not know the flag stops at it.
func (s *webSupervisor) voiceArgs() []string {
	if s.voice == nil || s.voice.installed() != nil {
		return nil
	}
	return []string{"-voice-socket", s.voice.sock}
}

func (s *webSupervisor) runOnce() error {
	webDir := filepath.Join(s.stateDir, "web")
	if err := os.MkdirAll(webDir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(webDir, 0o700) // MkdirAll keeps an existing dir's mode
	token, err := webEnsureCreds(filepath.Join(s.stateDir, "creds"))
	if err != nil {
		return err
	}
	bin := s.cfg.bin()
	cmd := exec.Command(bin, append(s.cfg.childArgs(s.stateDir), s.voiceArgs()...)...)
	cmd.Dir = webDir
	cmd.Env = s.env(token)
	// Dies with the daemon even on a SIGKILL'd daemon (no orphaned listener
	// holding the port across a restart).
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	outR, outW, err := os.Pipe()
	if err != nil {
		return err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return err
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		return errors.New("stopped")
	}
	err = cmd.Start()
	if err == nil {
		s.cmd = cmd
	}
	s.mu.Unlock()
	outW.Close()
	errW.Close()
	if err != nil {
		outR.Close()
		errR.Close()
		return err
	}
	emitLogf("web", "info", "koto-web started pid=%d on %s (%s)", cmd.Process.Pid, s.cfg.Addr, bin)
	logf := func(l string) { emitLogf("web", "info", "%s", l) }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); (&webFilter{log: logf, deliver: s.offer}).run(outR); outR.Close() }()
	// stderr gets the same redaction (a code line is a code line wherever it
	// shows up) but never hands anything out: only stdout carries the
	// framed blocks koto-web writes.
	go func() { defer wg.Done(); (&webFilter{log: logf}).run(errR); errR.Close() }()
	wg.Wait()
	err = cmd.Wait()
	s.mu.Lock()
	s.cmd = nil
	s.mu.Unlock()
	if err == nil {
		err = errors.New("exit status 0")
	}
	return err
}

// stop ends supervision: SIGTERM, then SIGKILL after killAfter. Bounded, so
// it fits inside the daemon's 12s shutdown budget.
func (s *webSupervisor) stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.stopCh)
	cmd := s.cmd
	s.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-s.done:
		case <-time.After(s.killAfter):
			_ = cmd.Process.Kill()
			select {
			case <-s.done:
			case <-time.After(time.Second):
			}
		}
	} else {
		select {
		case <-s.done:
		case <-time.After(time.Second):
		}
	}
	emitLogf("web", "info", "koto-web stopped")
}

func (s *webSupervisor) pid() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// offer hands a QR / code to a waiting pair request of that kind.
func (s *webSupervisor) offer(kind string, rows []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiter == nil || s.waitFor != kind {
		return false
	}
	select {
	case s.waiter <- webPayload{kind: kind, rows: rows}:
		s.waiter = nil
		return true
	default:
		return false
	}
}

// pair asks the running koto-web for something and waits for the line it
// prints. It rotates the code (SIGHUP) and returns the new QR rows (kind
// "qr") or the code (kind "code"), or drops every login session (SIGUSR1, kind
// "logout") and returns how many there were.
func (s *webSupervisor) pair(kind string, timeout time.Duration) ([]string, error) {
	if kind == "qr" && s.cfg.PairURL == "" {
		return nil, errors.New("the daemon runs koto web without --web-pair-url, so there is no QR to show (use `koto web pair --code`)")
	}
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	ch := make(chan webPayload, 1)
	s.mu.Lock()
	cmd := s.cmd
	if cmd == nil || cmd.Process == nil {
		s.mu.Unlock()
		return nil, errors.New("koto-web is not running (see the daemon log)")
	}
	s.waiter, s.waitFor = ch, kind
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.waiter = nil; s.mu.Unlock() }()
	sig := syscall.SIGHUP
	if kind == "logout" {
		sig = syscall.SIGUSR1
	}
	if err := cmd.Process.Signal(sig); err != nil {
		return nil, fmt.Errorf("signal koto-web: %v", err)
	}
	select {
	case p := <-ch:
		return p.rows, nil
	case <-time.After(timeout):
		if kind == "logout" {
			return nil, errors.New("koto-web did not confirm the logout: sessions may still be valid (see the daemon log)")
		}
		return nil, errors.New("koto-web did not print a new code in time")
	}
}

// ---- pair socket -----------------------------------------------------------

func webPairSockPath(stateDir string) string { return filepath.Join(stateDir, "run", "web-pair.sock") }

// servePair listens on <state>/run/web-pair.sock (mode 0600 in a 0700 dir)
// for `koto web pair` and `koto web logout-all`. Admin-only: the peer must be the daemon's own uid
// (SO_PEERCRED): the account that owns creds/ and so already holds the
// admin token; the file modes are the first gate, this is the second.
func (s *webSupervisor) servePair() error {
	p := webPairSockPath(s.stateDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	_ = os.Remove(p)
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", p)
	syscall.Umask(old)
	if err != nil {
		return err
	}
	_ = os.Chmod(p, 0o600)
	go func() {
		<-s.stopCh
		l.Close()
		_ = os.Remove(p)
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.handlePair(c.(*net.UnixConn))
		}
	}()
	return nil
}

func webPeerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if cerr != nil {
		return -1, cerr
	}
	return int(cred.Uid), nil
}

func (s *webSupervisor) handlePair(c *net.UnixConn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	uid, err := webPeerUID(c)
	if err != nil || uid != os.Getuid() {
		emitLogf("web", "error", "koto web: refused peer uid %d (not the daemon's)", uid)
		audit(auditEvent{Verb: "web_pair", Group: auditDaemonGroup, Outcome: AuditRefused,
			Args: map[string]string{"uid": strconv.Itoa(uid)}})
		fmt.Fprintf(c, "ERR permission denied: run as the daemon's user\n")
		return
	}
	req, err := bufio.NewReader(io.LimitReader(c, 64)).ReadString('\n')
	if err != nil {
		fmt.Fprintf(c, "ERR bad request\n")
		return
	}
	kind := strings.TrimSpace(req)
	if kind != "qr" && kind != "code" && kind != "logout" {
		fmt.Fprintf(c, "ERR bad request\n")
		return
	}
	verb, args := "web_pair", map[string]string{"kind": kind}
	if kind == "logout" {
		verb, args = "web_logout_all", nil
	}
	rows, err := s.pair(kind, 10*time.Second)
	audit(auditEvent{Verb: verb, Group: auditDaemonGroup, Outcome: map[bool]string{true: AuditAllowed, false: AuditError}[err == nil],
		Args: args})
	if err != nil {
		fmt.Fprintf(c, "ERR %v\n", err)
		return
	}
	if kind != "logout" {
		emitLogf("web", "info", "koto web pair: new %s delivered to the caller's terminal", kind)
	}
	w := bufio.NewWriter(c)
	fmt.Fprintf(w, "OK %s\n", kind)
	for _, r := range rows {
		fmt.Fprintf(w, "%s\n", r)
	}
	_ = w.Flush()
}
