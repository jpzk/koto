package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func getHarnessActivation(t *testing.T, g string) (int, harnessActivation) {
	t.Helper()
	rec := httptest.NewRecorder()
	(&handler{group: g}).ServeHTTP(rec, httptest.NewRequest("GET", proxyHarnessPath, nil))
	var a harnessActivation
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
			t.Fatalf("body %q: %v", rec.Body.String(), err)
		}
	}
	return rec.Code, a
}

// The shell shims' activation endpoint answers from the host's config.json at
// request time: a config_set (the path ctl and TUI /config share) that the
// guest was never told about is visible on the very next GET — provider
// switch claudesdk → openai and a model/effort change alike.
func TestProxyHarnessActivationFollowsConfigSet(t *testing.T) {
	fcHarness(t)
	harnessClaudeCred(t)
	dir := filepath.Join(vol("tg"), ".cs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"),
		[]byte(`{"provider":"claudesdk","model":"claude-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, a := getHarnessActivation(t, "tg"); code != 200 ||
		a != (harnessActivation{Provider: "claudesdk", Model: "claude-old"}) {
		t.Fatalf("before: %d %+v", code, a)
	}

	if r := configCmd(configReq{Group: "tg", Provider: json.RawMessage(`"openai"`),
		Model: json.RawMessage(`"gpt-new"`), Effort: json.RawMessage(`"high"`)}); !r.OK {
		t.Fatalf("config_set: %+v", r)
	}
	if code, a := getHarnessActivation(t, "tg"); code != 200 ||
		a != (harnessActivation{Provider: "openai", Model: "gpt-new", Effort: "high"}) {
		t.Fatalf("after provider switch: %d %+v", code, a)
	}

	if r := configCmd(configReq{Group: "tg", Model: json.RawMessage(`"gpt-newer"`)}); !r.OK {
		t.Fatalf("config_set model: %+v", r)
	}
	if _, a := getHarnessActivation(t, "tg"); a.Provider != "openai" || a.Model != "gpt-newer" {
		t.Fatalf("after model change: %+v", a)
	}
}

// Not an LLM path: GET only, never relayed, and no credential involved — a
// POST is refused outright rather than falling through to the LLM legs.
func TestProxyHarnessActivationGETOnly(t *testing.T) {
	fcHarness(t)
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, httptest.NewRequest("POST", proxyHarnessPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, httptest.NewRequest("GET", proxyHarnessPath, nil))
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v", rec.Header())
	}
}

// harnessClaudeCred points the claudesdk credential lookups (the ones
// authHeaders uses) at an empty temp dir; returns the OAuth file and the key
// file paths. HERE is left alone (fcHarness owns it).
func harnessClaudeCred(t *testing.T) (oauth, key string) {
	t.Helper()
	oc, ok, oe := credPath, apiKeyPath, envAPIKey
	t.Cleanup(func() { credPath, apiKeyPath, envAPIKey = oc, ok, oe })
	dir := t.TempDir()
	credPath = filepath.Join(dir, ".claude", ".credentials.json")
	apiKeyPath = filepath.Join(dir, "creds", "anthropic-api-key")
	envAPIKey = ""
	t.Setenv("KOTO_UPSTREAM", "")
	return credPath, apiKeyPath
}

// A claudesdk activation names the KIND of credential the proxy would inject
// (the shell's `pi` refuses on a subscription), from the same lookup the
// proxy uses, re-read per request; it never carries the credential, and
// other providers get no cred field.
func TestProxyHarnessActivationCredKind(t *testing.T) {
	fcHarness(t)
	oauth, key := harnessClaudeCred(t)
	dir := filepath.Join(vol("tg"), ".cs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := func(p string) {
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"provider":"`+p+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg("claudesdk")
	provWrite(t, oauth, `{"claudeAiOauth":{"accessToken":"sk-ant-oat-SECRET","expiresAt":1}}`)
	rec := httptest.NewRecorder()
	(&handler{group: "tg"}).ServeHTTP(rec, httptest.NewRequest("GET", proxyHarnessPath, nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"cred":"subscription"`) ||
		strings.Contains(rec.Body.String(), "SECRET") {
		t.Fatalf("subscription: %d %s", rec.Code, rec.Body.String())
	}
	// An API key takes precedence in authHeaders, so here too — live.
	provWrite(t, key, "sk-ant-api-SECRET\n")
	if _, a := getHarnessActivation(t, "tg"); a.Cred != credKindAPIKey {
		t.Fatalf("api key: %+v", a)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if _, a := getHarnessActivation(t, "tg"); a.Cred != credKindSubscription {
		t.Fatalf("key removed: %+v", a)
	}
	cfg("minimax")
	if _, a := getHarnessActivation(t, "tg"); a.Provider != "minimax" || a.Cred != "" {
		t.Fatalf("minimax: %+v", a)
	}
}
