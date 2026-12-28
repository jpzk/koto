package shell

import (
	"strings"
	"testing"
)

// Only http and https open, whatever a link says and however it is written.
func TestOnlyWebAddressesOpen(t *testing.T) {
	for _, u := range []string{
		"javascript:alert(1)", "JavaScript:alert(1)", "java\tscript:alert(1)", " javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>", "file:///etc/passwd", "blob:https://x.io/1", "vbscript:x",
		"intent://x.io#Intent;scheme=https;end", "ftp://x.io/a", "ws://x.io", "view-source:https://x.io", "about:blank",
		"tel:112", "mailto:a@b.io", "//x.io/a", "/etc/passwd", "https:x.io", "https:/x.io", "https:///x.io", "https://",
		"https://?a", "https://.x.io", "https://a..b", "https://x.io:80a", "https://x.io:1234567", "https://x io",
		`https://good.io\@evil.io`, `https://good.io\.evil.io`, "https://%65vil.io", "https://a<b.io", "https://[::1", "https://[x]", "https://a](b",
		"https://x.io/" + strings.Repeat("a", maxURL),
	} {
		if CanOpen(u) {
			t.Errorf("CanOpen(%q)", u)
		}
		if strings.Contains(u, "\\") {
			continue // markdown drops the backslash: another address, which asks
		}
		for _, md := range []string{"[bank](" + u + ")", "[bank](<" + u + ">)", "<" + u + ">"} {
			for _, in := range ParseInline(md) {
				if in.Link != nil {
					t.Errorf("%q is a link to %q", md, in.Link.Target)
				}
			}
		}
	}
	for _, u := range []string{"https://x.io", "HTTPS://X.io/a", "http://x.io:8080/?a=b#c", "https://[::1]:80/", "https://10.0.0.1/",
		"https://localhost:3000", "https://a_b.x.io", "https://de.wikipedia.org/wiki/Köln", "https://bücher.example/", "https://a:b@x.io/"} {
		if !CanOpen(u) {
			t.Errorf("CanOpen(%q) = false", u)
		}
	}
}

func TestLinkReasons(t *testing.T) {
	const (
		host  = "The text shows "
		user  = "It has a name or password"
		alike = "The host has letters"
		hid   = "It has hidden"
		http  = httpReason
	)
	for _, c := range []struct {
		label, target string
		want          []string // prefixes, in order
	}{
		// Opens at once.
		{"the docs", "https://koto.dev/docs", nil},
		{"https://koto.dev/docs", "https://koto.dev/docs", nil},
		{"koto.dev", "https://koto.dev/docs", nil},
		{"KOTO.dev/x", "https://www.koto.dev/docs", nil},
		{"www.koto.dev", "https://koto.dev", nil},
		{"koto.dev.", "https://koto.dev/", nil},
		{"see (koto.dev:443)", "https://koto.dev/", nil},
		{"proxy.go:12", "https://github.com/a/b/proxy.go", nil},
		{"config.yaml, v1.2.3, e.g. 3.14 and Next.js", "https://github.com/a", nil},
		{"wait...what", "https://github.com/a", nil},
		{"👩‍💻 the docs ❤️", "https://koto.dev", nil},
		{"Köln", "https://de.wikipedia.org/wiki/Köln", nil},
		// The text shows another host.
		{"bank.com", "https://evil.example", []string{host + "bank.com, the link goes to evil.example."}},
		{"https://bank.com/login", "https://evil.example/login", []string{host}},
		{"HTTPS://BANK.COM", "https://evil.example", []string{host}},
		{"http://localhost:3000", "https://evil.example", []string{host + "localhost,"}},
		{"your bank (bank.com)", "https://evil.example", []string{host}},
		{"Log in at www.bank.com now", "https://evil.example", []string{host}},
		{"→bank.com←", "https://evil.example", []string{host}},
		{"//bank.com/a", "https://evil.example", []string{host}},
		{"login:bank.com", "https://evil.example", []string{host}},
		{"me@bank.com", "https://evil.example", []string{host}},
		{"https://evil.example@bank.com/", "https://evil.example", []string{host + "bank.com"}},
		{"10.0.0.1", "https://10.0.0.2", []string{host}},
		{"bank.com", "https://bank.com.evil.example", []string{host}},
		{"bank.com", "https://notbank.com", []string{host}},
		{"evil.example or bank.com", "https://evil.example", []string{host}},
		{"ba\u200bnk.c\u00adom", "https://evil.example", []string{host + "bank.com"}},
		{"bank\u3002com", "https://evil.example", []string{host}},
		{"ｂａｎｋ．ｃｏｍ", "https://evil.example", []string{host + "bank.com"}},
		{"bank\u2024com", "https://evil.example", []string{host}},
		{"b\u0430nk.com", "https://bank.com", []string{host}}, // a Cyrillic a
		{"README.md", "https://github.com/a", []string{host}}, // .md is a domain
		// It hides something else.
		{"docs", "https://bank.com@evil.example/", []string{user}},
		{"docs", "https://bank.com:443@evil.example/", []string{user}},
		{"docs", "https://xn--bnk-7cd.com/", []string{alike}},
		{"docs", "https://a.xn--bnk-7cd.com/", []string{alike}},
		{"docs", "https://b\u0430nk.com/", []string{alike}},
		{"docs", "https://x.io/\u202egnp.exe", []string{hid}},
		{"docs", "https://x.io/\x01a", []string{hid}},
		{"docs", "https://x.io/a\u200bb", []string{hid}},
		{"\u202emoc.knab", "https://x.io/", []string{host, hid}},
		{"docs", "http://x.io", []string{http}},
		{"bank.com", "http://a:b@xn--evil.example/\u202e", []string{host, user, alike, hid, http}},
	} {
		got := linkReasons(c.target, c.label)
		ok := len(got) == len(c.want)
		for i := range c.want {
			ok = ok && strings.HasPrefix(got[i], c.want[i])
		}
		if !ok {
			t.Errorf("linkReasons(%q, %q) = %q, want %q", c.target, c.label, got, c.want)
		}
	}
}

// What the dialog shows has nothing hidden, and names the real host.
func TestPlainAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://koto.dev/a?b=c#d":             "https://koto.dev/a?b=c#d",
		"https://b\u0430nk.com/Köln":           "https://b%D0%B0nk.com/Köln",
		"https://x.io/\u202egnp.exe":           "https://x.io/%E2%80%AEgnp.exe",
		"https://b\u0430d:pw@x.io/a\x01\u200b": "https://b%D0%B0d:pw@x.io/a%01%E2%80%8B",
		"b\u0430nk.com":                        "b%D0%B0nk.com",
	} {
		if got := plainAddress(in); got != want {
			t.Errorf("plainAddress(%q) = %q, want %q", in, got, want)
		}
	}
}
