package shell

import (
	"strings"
	"testing"
)

func TestParsePairLink(t *testing.T) {
	long := strings.Repeat(strings.Repeat("a", 60)+".", 4) + "example"
	for in, want := range map[string]PairLink{
		"https://koto.example/#pair=a3f9c1":              {"https://koto.example", "a3f9c1"},
		"https://koto.example:8444/#pair=000000":         {"https://koto.example:8444", "000000"},
		"https://koto.example:443/#pair=a3f9c1":          {"https://koto.example", "a3f9c1"},
		"HTTPS://Koto.Example/#pair=a3f9c1":              {"https://koto.example", "a3f9c1"},
		"https://100.64.0.7:8444/#pair=a3f9c1":           {"https://100.64.0.7:8444", "a3f9c1"},
		"https://[fd7a:0::1]:8444/#pair=a3f9c1":          {"https://[fd7a::1]:8444", "a3f9c1"},
		"http://127.0.0.1:7414/#pair=a3f9c1":             {"http://127.0.0.1:7414", "a3f9c1"},
		"http://localhost:7414/#pair=a3f9c1":             {"http://localhost:7414", "a3f9c1"},
		"http://localhost:80/#pair=a3f9c1":               {"http://localhost", "a3f9c1"},
		"http://[::1]:7414/#pair=a3f9c1":                 {"http://[::1]:7414", "a3f9c1"},
		"https://xn--bnk-7cd.example/#pair=a3f9c1":       {"https://xn--bnk-7cd.example", "a3f9c1"},
		"https://b\u0430nk.example/#pair=a3f9c1":         {"https://xn--bnk-6cd.example", "a3f9c1"},
		"https://" + long + ":8444/#pair=a3f9c1":         {"https://" + long + ":8444", "a3f9c1"},
		"https://" + long + "." + long + "/#pair=a3f9c1": {},
		"https://koto.example/#pair=" + long + long:      {},
		"":                                     {},
		"a3f9c1":                               {},
		"koto.example/#pair=a3f9c1":            {},
		"//koto.example/#pair=a3f9c1":          {},
		"http://koto.example/#pair=a3f9c1":     {}, // not https
		"http://192.168.1.2:7414/#pair=a3f9c1": {},
		"http://127.0.0.1.evil.example/#pair=a3f9c1":      {},
		"http://localhost.evil.example/#pair=a3f9c1":      {},
		"http://localhost:7414@evil.example/#pair=a3f9c1": {},
		"ftp://koto.example/#pair=a3f9c1":                 {},
		"javascript:alert(1)//x/#pair=a3f9c1":             {},
		"javascript://koto.example/#pair=a3f9c1":          {},
		"https://user@koto.example/#pair=a3f9c1":          {}, // userinfo
		"https://user:pw@koto.example/#pair=a3f9c1":       {},
		"https://koto.example@evil.example/#pair=a3f9c1":  {},
		"https://koto.example#pair=a3f9c1":                {}, // other paths
		"https://koto.example/app/#pair=a3f9c1":           {},
		"https://koto.example//#pair=a3f9c1":              {},
		"https://koto.example/./#pair=a3f9c1":             {},
		"https://koto.example/?next=x#pair=a3f9c1":        {},
		"https://koto.example/?/#pair=a3f9c1":             {},
		"https://koto.example\\x/#pair=a3f9c1":            {},
		"https://koto.example/#pair=":                     {}, // codes
		"https://koto.example/#pair=a3f9c":                {},
		"https://koto.example/#pair=a3f9c12":              {},
		"https://koto.example/#pair=a3f9cg":               {},
		"https://koto.example/#pair=A3F9C1":               {},
		"https://koto.example/#pair=a3f 9c1":              {},
		"https://koto.example/#pair=a3f9c1&x=1":           {},
		"https://koto.example/#pair=a3f9c1\n":             {},
		"https://koto.example/#x=1&pair=a3f9c1":           {},
		"https://koto.example/#/#pair=a3f9c1":             {},
		"https://koto.example/#pair=a3f9c1/#pair=a3f9c1":  {},
		"https:///#pair=a3f9c1":                           {}, // hosts and ports
		"https://koto.example:/#pair=a3f9c1":              {},
		"https://koto.example:0/#pair=a3f9c1":             {},
		"https://koto.example:0443/#pair=a3f9c1":          {},
		"https://koto.example:65536/#pair=a3f9c1":         {},
		"https://koto.example:+443/#pair=a3f9c1":          {},
		"https://koto.example./#pair=a3f9c1":              {},
		"https://koto..example/#pair=a3f9c1":              {},
		"https://koto example/#pair=a3f9c1":               {},
		" https://koto.example/#pair=a3f9c1":              {},
		"https://koto%2eexample/#pair=a3f9c1":             {},
		"https://koto\u202e.example/#pair=a3f9c1":         {},
		"http://0x7f.1/#pair=a3f9c1":                      {},
		"http://2130706433/#pair=a3f9c1":                  {},
		"http://127.1/#pair=a3f9c1":                       {},
		"http://[::ffff:127.0.0.1]/#pair=a3f9c1":          {},
		"https://[fe80::1%25eth0]/#pair=a3f9c1":           {},
		"https://[::1/#pair=a3f9c1":                       {},
		"https://::1/#pair=a3f9c1":                        {},
	} {
		got, err := ParsePairLink(in)
		if got != want || (err == nil) != (want != PairLink{}) {
			t.Errorf("%q: %+v, %v; want %+v", in, got, err, want)
		}
	}
}

func TestParseTypedAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://koto.example:8444":     "https://koto.example:8444",
		" https://koto.example/ ":       "https://koto.example",
		"koto.example:8444":             "https://koto.example:8444",
		"Koto.Example":                  "https://koto.example",
		"http://127.0.0.1:7414":         "http://127.0.0.1:7414",
		"http://koto.example":           "",
		"":                              "",
		"https://":                      "",
		"me@koto.example":               "",
		"https://koto.example/x":        "",
		"https://koto.example//":        "",
		"koto.example/#pair=a3f9c1":     "",
		"koto.example?x":                "",
		"javascript:alert(1)":           "",
		"ftp://koto.example":            "",
		strings.Repeat("a.", 400) + "b": "",
	} {
		if got, err := parseTyped(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v; want %q", in, got, err, want)
		}
	}
}
