package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckAddr(t *testing.T) {
	remoteAddrs := []string{"0.0.0.0:7414", ":7414", "[::]:7414", "192.168.1.5:7414", "100.64.0.1:7414"}
	// Without -allow-remote: everything non-loopback is refused, with a
	// message that names the flag.
	for _, a := range remoteAddrs {
		_, err := checkAddr(a, false)
		if err == nil {
			t.Errorf("checkAddr(%q,false) accepted", a)
		} else if !strings.Contains(err.Error(), "-allow-remote") {
			t.Errorf("checkAddr(%q,false) error does not name -allow-remote: %v", a, err)
		}
	}
	// With it: accepted and flagged remote.
	for _, a := range remoteAddrs {
		remote, err := checkAddr(a, true)
		if err != nil || !remote {
			t.Errorf("checkAddr(%q,true) = %v, %v; want remote, nil", a, remote, err)
		}
	}
	// Loopback: fine either way, never remote.
	for _, a := range []string{"127.0.0.1:7414", "[::1]:7414"} {
		for _, allow := range []bool{false, true} {
			if remote, err := checkAddr(a, allow); err != nil || remote {
				t.Errorf("checkAddr(%q,%v) = %v, %v", a, allow, remote, err)
			}
		}
	}
	// Malformed or hostnames: refused even with the flag.
	for _, a := range []string{"localhost:7414", "example.com:7414", "127.0.0.1", "0.0.0.0:"} {
		if _, err := checkAddr(a, true); err == nil {
			t.Errorf("checkAddr(%q,true) accepted", a)
		}
	}
}

func fakeAddrs() ([]net.Addr, error) {
	return []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("192.168.1.5"), Mask: net.CIDRMask(24, 32)},
	}, nil
}

func TestPlanBindWarnings(t *testing.T) {
	p, err := planBind("127.0.0.1:7414", false, "", "", fakeAddrs)
	if err != nil || p.Remote || len(p.warnings()) != 0 || p.scheme() != "http" {
		t.Fatalf("loopback plan: %+v %v", p, err)
	}
	p, err = planBind("0.0.0.0:7414", true, "", "", fakeAddrs)
	if err != nil || !p.Remote {
		t.Fatalf("remote plan: %+v %v", p, err)
	}
	w := strings.Join(p.warnings(), "\n")
	for _, want := range []string{"WARNING", "192.168.1.5", "127.0.0.1", "https proxy", "tailscale serve"} {
		if !strings.Contains(w, want) {
			t.Errorf("warnings miss %q:\n%s", want, w)
		}
	}
	p, err = planBind("192.168.1.5:7414", true, "", "", fakeAddrs)
	if err != nil || len(p.Ifaces) != 1 || p.Ifaces[0] != "192.168.1.5" {
		t.Fatalf("specific ip plan: %+v %v", p, err)
	}
	if _, err := planBind("127.0.0.1:7414", false, "c.pem", "", nil); err == nil {
		t.Error("cert without key accepted")
	}
}

// selfSigned writes a cert+key for 127.0.0.1 and returns their paths.
func selfSigned(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "koto-web test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cf, kf := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if err := os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(c)
	return cf, kf, pool
}

// TestTLSServe runs the real handler over -tls-cert/-tls-key and logs in:
// the Secure session cookie is issued over https and then accepted.
func TestTLSServe(t *testing.T) {
	cf, kf, pool := selfSigned(t)
	p, err := planBind("127.0.0.1:0", false, cf, kf, nil)
	if err != nil || p.TLS == nil || p.scheme() != "https" {
		t.Fatalf("plan: %+v %v", p, err)
	}
	if p.TLS.MinVersion < tls.VersionTLS12 {
		t.Error("TLS min version below 1.2")
	}
	s, _, code := testServer(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: s.handler(), TLSConfig: p.TLS, ReadHeaderTimeout: 5 * time.Second}
	go hs.ServeTLS(ln, "", "")
	defer hs.Close()
	base := "https://" + ln.Addr().String()
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}

	req, _ := http.NewRequest(http.MethodPost, base+"/auth", strings.NewReader(`{"code":"`+code+`"}`))
	req.Header.Set("Origin", base)
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || resp.TLS == nil {
		t.Fatalf("auth over tls: %d tls=%v", resp.StatusCode, resp.TLS != nil)
	}
	var ck *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			ck = c
		}
	}
	if ck == nil || !ck.Secure || !ck.HttpOnly {
		t.Fatalf("cookie: %+v", ck)
	}
	// Authenticated GET /file reaches the handler (404 until ReadFile), unauth is 401.
	for _, withCookie := range []bool{false, true} {
		r, _ := http.NewRequest(http.MethodGet, base+"/file?group=g&path=a.txt", nil)
		if withCookie {
			r.AddCookie(ck)
		}
		resp, err := cl.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if want := map[bool]int{false: 401, true: 501}[withCookie]; resp.StatusCode != want {
			t.Errorf("cookie=%v: /file %d want %d", withCookie, resp.StatusCode, want)
		}
	}
	// Plain http to the TLS port is not served.
	if r, err := http.Get("http://" + ln.Addr().String() + "/"); err == nil {
		r.Body.Close()
		if r.StatusCode == 200 {
			t.Error("plain http served on tls listener")
		}
	}
}
