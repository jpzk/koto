//go:build !js

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/shell"
)

// The native app against the real koto-web: the bridge's own handler, sessions
// file and https, in a process of its own (bridge/native_serve_test.go).

// testCert is a certificate for this device. The system trusts it, as far as
// this test binary can tell: SSL_CERT_FILE is read at the first https request.
// The app itself has no switch for that.
var testCert = sync.OnceValues(func() (dir string, err error) {
	if dir, err = os.MkdirTemp("", "koto-native"); err != nil {
		return "", err
	}
	for _, name := range []string{"good", "unknown"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", err
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, IsCA: true, BasicConstraintsValid: true,
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
		der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
		if err != nil {
			return "", err
		}
		k, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return "", err
		}
		for file, b := range map[string]*pem.Block{name + ".crt": {Type: "CERTIFICATE", Bytes: der}, name + ".key": {Type: "PRIVATE KEY", Bytes: k}} {
			if err := os.WriteFile(filepath.Join(dir, file), pem.EncodeToMemory(b), 0o600); err != nil {
				return "", err
			}
		}
	}
	return dir, os.Setenv("SSL_CERT_FILE", filepath.Join(dir, "good.crt"))
})

var bridgeBin = sync.OnceValues(func() (string, error) {
	dir, err := testCert()
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "bridge.test")
	cmd := exec.Command("go", "test", "-c", "-o", bin, ".")
	cmd.Dir = "bridge"
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", errors.New(err.Error() + ": " + string(out))
	}
	return bin, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if dir, err := testCert(); err == nil {
		os.RemoveAll(dir)
	}
	os.Exit(code)
}

// kotoWeb is a running koto-web.
type kotoWeb struct {
	t        *testing.T
	addr     string
	sessions string
	in       io.WriteCloser
	out      *bufio.Scanner
	cmd      *exec.Cmd
	code     string
}

func startWeb(t *testing.T) *kotoWeb {
	w := &kotoWeb{t: t, addr: "127.0.0.1:0", sessions: filepath.Join(t.TempDir(), "sessions")}
	w.start("good")
	return w
}

// start runs it, at the same address and with the same sessions as before.
func (w *kotoWeb) start(cert string) {
	w.t.Helper()
	bin, err := bridgeBin()
	if err != nil {
		w.t.Fatal(err)
	}
	dir, _ := testCert()
	w.cmd = exec.Command(bin, "-test.run", "^TestServeNative$", "-test.v")
	w.cmd.Env = append(os.Environ(), "KOTO_SERVE="+w.addr, "KOTO_SERVE_SESSIONS="+w.sessions,
		"KOTO_SERVE_CERT="+filepath.Join(dir, cert+".crt"), "KOTO_SERVE_KEY="+filepath.Join(dir, cert+".key"))
	w.in, _ = w.cmd.StdinPipe()
	out, _ := w.cmd.StdoutPipe()
	if err := w.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(w.stop)
	w.out = bufio.NewScanner(out)
	w.addr = w.next("serving ")
	w.code = w.next("code ")
}

func (w *kotoWeb) next(prefix string) string {
	w.t.Helper()
	for w.out.Scan() {
		if v, ok := strings.CutPrefix(w.out.Text(), prefix); ok {
			return v
		}
	}
	w.t.Fatalf("koto-web ended before %q", prefix)
	return ""
}

func (w *kotoWeb) newCode() string {
	io.WriteString(w.in, "code\n")
	w.code = w.next("code ")
	return w.code
}

func (w *kotoWeb) stop() {
	if w.cmd != nil {
		w.cmd.Process.Kill()
		w.cmd.Wait()
		w.cmd = nil
	}
}

func (w *kotoWeb) origin() string { return "https://" + w.addr }

// brokenStore is a platform without a protected store. It keeps what it was
// asked to keep for the test to look for.
type brokenStore struct {
	mu    sync.Mutex
	asked []string
}

func (b *brokenStore) Get() (string, error) { return "", errors.ErrUnsupported }
func (b *brokenStore) Remove() error        { return errors.ErrUnsupported }
func (b *brokenStore) Set(v string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = append(b.asked, v)
	return errors.ErrUnsupported
}

// openApp starts the app, as main does, without a window.
func openApp(t *testing.T, store ws.Cell) *page {
	l, err := linkFor(nil, store)
	if err != nil {
		t.Fatal(err)
	}
	x := &page{t: t, q: make(chan func(), 1024)}
	post := func(fn func()) { x.q <- fn }
	x.root = &root{link: l, store: shell.MemStore{}, zoom: shell.NewZoom(shell.MemStore{}), post: post}
	l.(pairer).OnEnd(func() { post(func() { x.root.run("") }) })
	x.root.run("")
	x.tt = ui.NewTester(x.root.View, 390, 844)
	x.tt.Frame()
	t.Cleanup(x.quit)
	return x
}

// quit ends the app without a logout.
func (x *page) quit() {
	if x.root.stop != nil {
		x.root.stop()
		x.root.stop = nil
	}
	if l, ok := x.root.link.(*nativeLink); ok {
		l.mu.Lock()
		stop := l.stop
		l.stop = nil
		l.mu.Unlock()
		if stop != nil {
			stop()
		}
	}
}

func (x *page) login() {
	x.t.Helper()
	x.until("the login screen", 5*time.Second, func() bool { return x.root.login != nil })
	x.tt.Frame()
}

// enter fills the two fields and logs in. No code: the address is a whole
// pairing link.
func (x *page) enter(address, code string) {
	x.t.Helper()
	x.login()
	for _, f := range [][2]string{{"Address", address}, {"Pairing code", code}} {
		if f[1] == "" {
			continue
		}
		label, ok := x.tt.Find(f[0])
		if !ok {
			x.t.Fatalf("no %q in %q", f[0], x.tt.Texts())
		}
		x.tt.ClickAt(label.X+60, label.Y+label.H+shell.TouchTarget/2+4) // the field under it
		x.tt.Key(ui.Ctrl, ui.KeyA)
		x.typed = append(x.typed, f[1])
		x.tt.SetClipboard(f[1])
		x.tt.Command("paste")
		x.tt.Frame()
	}
	if err := x.tt.Click("Log in"); err != nil {
		x.t.Fatal(err)
	}
}

// connected waits for the daemon's group behind koto-web on the screen.
func (x *page) connected() {
	x.t.Helper()
	x.until("the app over koto-web", 15*time.Second, func() bool { return x.root.app != nil && x.shows("demo") })
}

// halves says which halves of a login are there. The logs of CI are public: no
// test prints a cookie, a secret or a code.
func halves(cookie, secret string) string {
	return fmt.Sprintf("cookie %v, secret %v", cookie != "", secret != "")
}

func stored(t *testing.T, c *cell) (r struct{ Origin, Cookie, Secret string }) {
	t.Helper()
	v, _ := c.Get()
	if err := json.Unmarshal([]byte(v), &r); err != nil {
		t.Fatalf("the store has no record: %v", err)
	}
	return r
}

// Pair with a pasted link, start again, koto-web away and back, log out.
func TestNativePairRestartLogout(t *testing.T) {
	web, store := startWeb(t), &cell{}
	x := openApp(t, store)
	x.enter(web.origin()+"/#pair="+web.code, "")
	x.connected()
	first := stored(t, store)
	if first.Origin != web.origin() || first.Cookie == "" || first.Secret == "" {
		t.Fatalf("stored origin %q, %s; want both halves", first.Origin, halves(first.Cookie, first.Secret))
	}

	x.quit()
	x = openApp(t, store)
	x.connected() // no login screen in between: enter was not called

	x.tt.SetSize(1100, 720) // the connection's state is always in sight there
	web.stop()              // away while the app runs
	x.until("the notice", 15*time.Second, func() bool { return x.shows("reconnecting") })
	web.start("good")
	x.until("the reconnect", 15*time.Second, func() bool { return x.shows("bridge connected") })
	x.until("the chat", 15*time.Second, func() bool { return x.shows("Both checks passed.") })
	web.stop()
	x.quit()
	x = openApp(t, store) // and at a start
	x.until("the retrying screen", 5*time.Second, func() bool { return x.shows(retrying) })
	if stored(t, store) != first || x.root.login != nil {
		t.Fatal("the login is gone because koto-web is away")
	}
	web.start("good")
	x.connected()

	if err := x.root.link.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	x.login()
	if r := stored(t, store); r.Cookie != "" || r.Secret != "" || r.Origin != web.origin() {
		t.Errorf("after the logout the store has origin %q, %s", r.Origin, halves(r.Cookie, r.Secret))
	}
	// koto-web does not know the old halves any more either.
	b, _ := json.Marshal(map[string]string{"origin": first.Origin, "cookie": first.Cookie, "secret": first.Secret})
	x = openApp(t, &cell{v: string(b)})
	x.login()
}

func TestNativeWrongCode(t *testing.T) {
	web, store := startWeb(t), &cell{}
	x := openApp(t, store)
	wrong := "000000"
	if web.code == wrong {
		wrong = "000001"
	}
	x.enter(web.origin(), wrong)
	x.until("the refusal", 5*time.Second, func() bool { return x.shows("ode") && !x.root.login.Busy() && x.shows("wrong") })
	if v, _ := store.Get(); x.root.app != nil || strings.Contains(v, "cookie") || strings.Contains(v, "secret") {
		t.Fatalf("app %v, store has a cookie %v, a secret %v", x.root.app != nil, strings.Contains(v, "cookie"), strings.Contains(v, "secret"))
	}
	x.enter(web.origin(), web.newCode()) // the right one still works
	x.connected()
}

// A login without the cookie is none: the app does not open, and an older
// server's login stays as it was.
func TestNativeAnswerWithoutCookie(t *testing.T) {
	half := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"secret":"half"}`)
	}))
	defer half.Close()
	web, store := startWeb(t), &cell{}
	x := openApp(t, store)
	x.enter(half.URL, "a3f9c1")
	x.until("the refusal", 5*time.Second, func() bool { return x.shows("no cookie") })
	if x.root.app != nil || stored(t, store).Origin != "" {
		t.Error("half a login opened the app or was stored")
	}

	x.enter(web.origin(), web.code)
	x.connected()
	before := stored(t, store)
	if err := x.root.link.(pairer).Pair(context.Background(), half.URL, "a3f9c1"); err == nil {
		t.Error("half a login over an older one went through")
	}
	if stored(t, store) != before {
		t.Error("the older login changed")
	}
}

// What now answers at the paired address sends the app elsewhere. Nothing of
// the login gets there, not even to another port of the same host.
func TestNativeRedirectGetsNoLogin(t *testing.T) {
	web, store := startWeb(t), &cell{}
	x := openApp(t, store)
	x.enter(web.origin(), web.code)
	x.connected()
	x.quit()
	web.stop()
	login := stored(t, store)

	var mu sync.Mutex
	var there []string
	asked := map[string]bool{}
	serve := func(addr string, h http.HandlerFunc) string {
		dir, _ := testCert()
		c, err := tls.LoadX509KeyPair(filepath.Join(dir, "good.crt"), filepath.Join(dir, "good.key"))
		if err != nil {
			t.Fatal(err)
		}
		ln, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{c}})
		if err != nil {
			t.Fatal(err)
		}
		s := &http.Server{Handler: h}
		go s.Serve(ln)
		t.Cleanup(func() { s.Close() })
		return ln.Addr().String()
	}
	other := serve("127.0.0.1:0", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		there = append(there, fmt.Sprintf("%s %s with %s, code %v", r.Method, r.URL.Path, halves(r.Header.Get("Cookie"), r.Header.Get("X-Koto-Secret")), len(b) > 0))
		w.WriteHeader(400) // koto-web's yes to a login
	})
	serve(web.addr, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path] = true
		mu.Unlock()
		_, port, _ := net.SplitHostPort(other)
		http.Redirect(w, r, "https://localhost:"+port+r.URL.Path, http.StatusTemporaryRedirect)
	})

	l := x.root.link.(*nativeLink)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if in, err := l.LoggedIn(ctx); in || err == nil {
		t.Errorf("logged in: %v, %v; want no answer", in, err)
	}
	if err := l.Logout(ctx); err == nil {
		t.Error("the logout went through")
	}
	if err := l.Login(ctx, "a3f9c1"); err == nil {
		t.Error("the login went through")
	}
	site, dial, err := l.vault.Site(login.Origin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := site.ReadFile(ctx, "demo", "/workspace/a.txt"); err == nil {
		t.Error("a file came back")
	}
	if _, err := dial(ctx); err == nil {
		t.Error("the socket opened")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/file", "/logout", "/auth", "/ws"} {
		if !asked[p] {
			t.Errorf("%s was not tried, asked %v", p, asked)
		}
	}
	if len(there) != 0 {
		t.Errorf("the other host was asked %q", there)
	}
	if stored(t, store) != login {
		t.Error("the login is gone")
	}
	// Nor does the login go to another address the user enters.
	if s, _, err := l.vault.Site("https://" + other); err != nil || s.Secrets.Load() != "" {
		t.Errorf("another origin has the secret (%v)", err)
	}
}

// https with a certificate the system knows, or nothing.
func TestNativeRefusesPlainHTTPAndUnknownCerts(t *testing.T) {
	store := &cell{}
	x := openApp(t, store)
	x.enter("http://koto.example:8444", "a3f9c1")
	x.until("the refusal", 5*time.Second, func() bool { return x.shows("must start with https://") })
	l := x.root.link.(*nativeLink)
	for _, o := range []string{"http://koto.example", "http://192.0.2.1:80", "http://localhost.koto.example", "ws://localhost", "https://a@b", "https://koto.example/x", "koto.example", ""} {
		if err := l.Pair(context.Background(), o, "a3f9c1"); err == nil || strings.Contains(err.Error(), "dial") {
			t.Errorf("%q: %v, want it refused before any connection", o, err)
		}
	}
	if err := l.Pair(context.Background(), "http://127.0.0.1:1", "a3f9c1"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("http on this device: %v, want it tried", err)
	}

	web := &kotoWeb{t: t, addr: "127.0.0.1:0", sessions: filepath.Join(t.TempDir(), "sessions")}
	web.start("unknown")
	var unknown x509.UnknownAuthorityError
	if err := l.Pair(context.Background(), web.origin(), web.code); !errors.As(err, &unknown) {
		t.Errorf("unknown certificate: %v", err)
	}
	if v, _ := store.Get(); strings.Contains(v, "secret") {
		t.Error("the store has a secret")
	}
}

// The mock needs its flag; nothing else leads to it.
func TestMockOnlyWithItsFlag(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	for _, args := range [][]string{nil, {}, {"-mock=false"}} {
		if l, err := linkFor(args, &cell{}); err != nil {
			t.Errorf("%q: %v", args, err)
		} else if _, ok := l.(*nativeLink); !ok {
			t.Errorf("%q gives %T", args, l)
		}
	}
	for _, args := range [][]string{{"mock"}, {"-demo"}, {"--", "-mock"}} {
		if l, err := linkFor(args, &cell{}); err == nil {
			t.Errorf("%q gives %T, want an error", args, l)
		}
	}
	if l, err := linkFor([]string{"-mock"}, &cell{}); err != nil {
		t.Error(err)
	} else if _, ok := l.(mockLink); !ok {
		t.Errorf("-mock gives %T", l)
	}
	x := openApp(t, &cell{}) // the plain start asks for a server
	x.login()
	if x.root.app != nil || !x.shows("Address") {
		t.Errorf("screen %q", x.tt.Texts())
	}
}

// The login is in the store or in memory: a whole run leaves neither half, nor
// the code, in a file or in what the app prints.
func TestNativeLoginOnlyInStoreOrMemory(t *testing.T) {
	bridgeBin() // it needs the real directories
	web := startWeb(t)
	dir := t.TempDir()
	for _, k := range []string{"HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(k, dir)
	}
	t.Chdir(dir)
	printed, err := os.Create(filepath.Join(dir, "printed"))
	if err != nil {
		t.Fatal(err)
	}
	defer printed.Close()
	out, errOut := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = printed, printed
	log.SetOutput(printed)
	defer func() { os.Stdout, os.Stderr = out, errOut; log.SetOutput(errOut) }()

	var secrets []string
	run := func(store ws.Cell, kept bool, records func() []string) {
		t.Helper()
		x := openApp(t, store)
		x.login()
		if x.shows("no protected store") == kept {
			t.Errorf("kept %v, screen %q", kept, x.tt.Texts())
		}
		code := web.newCode()
		x.enter(web.origin(), code)
		x.connected()
		secrets = append(secrets, code)
		for _, r := range records() {
			var h struct{ Cookie, Secret string }
			if json.Unmarshal([]byte(r), &h); h.Secret != "" {
				secrets = append(secrets, h.Cookie, h.Secret)
			}
		}
		x.quit()
	}
	good := &cell{}
	run(good, true, func() []string { return []string{good.v} })
	bad := &brokenStore{}
	run(bad, false, func() []string { bad.mu.Lock(); defer bad.mu.Unlock(); return bad.asked })
	if len(secrets) != 6 {
		t.Fatalf("%d values to look for, want 6", len(secrets))
	}
	// In memory means: gone with the app.
	openApp(t, bad).login()

	files := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(path)
		for i, s := range secrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s has the %s of the login", path, []string{"code", "cookie", "secret"}[i%3])
			}
		}
		return err
	})
	if err != nil || files == 0 {
		t.Fatalf("looked at %d files: %v", files, err)
	}
}

// A store that cannot be read now, a locked one, keeps what it has.
func TestLockedStoreIsNotOverwritten(t *testing.T) {
	c := &lockedStore{cell: cell{v: "x"}}
	if origin, in := ws.NewVault(c).Paired(); origin != "" || in || c.v != "x" {
		t.Errorf("paired %q %v, store %q", origin, in, c.v)
	}
}

type lockedStore struct{ cell }

func (*lockedStore) Get() (string, error) { return "", errors.New("locked") }
