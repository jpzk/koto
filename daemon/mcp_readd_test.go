package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// `mcp add` on an existing name keeps the stored credential, but only for the
// server it was given for: another one never receives it.
func TestMcpReAddKeepsACredentialToItsServer(t *testing.T) {
	mcpHarness(t)
	t.Setenv("KOTO_MCP_GATEWAY", "")
	const secret = "Bearer SENTINEL-of-server-one"
	server := func(got *atomic.Value) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got.Store(r.Header.Get("Authorization"))
			w.WriteHeader(500)
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	call := func() {
		r := httptest.NewRequest("POST", "/mcp/docs", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		r.Header.Set("Content-Type", "application/json")
		mcpGateway().Handler("tg").ServeHTTP(httptest.NewRecorder(), r)
	}
	var one, two atomic.Value
	first, second := server(&one), server(&two)
	mcpOp(t, mcpAdminReq{Op: "add", Conn: "docs", URL: first + "/mcp", Tools: []string{"search"}, AuthName: "Authorization", AuthValue: secret})
	mcpOp(t, mcpAdminReq{Op: "allow", Conn: "docs", Group: "tg"})
	mcpOp(t, mcpAdminReq{Op: "grant", Conn: "docs", Group: "tg", Tool: "search"})

	_, err := mcpAdmin(mcpAdminReq{Op: "add", Conn: "docs", URL: second + "/mcp", Tools: []string{"search"}})
	if err == nil {
		t.Error("another server was accepted with the stored credential")
	} else if !strings.Contains(err.Error(), "--auth-file") || strings.Contains(err.Error(), secret) {
		t.Errorf("the message has to say what to do and show no secret: %v", err)
	}
	call()
	if got, _ := two.Load().(string); got != "" {
		t.Fatalf("the second server got %q", got)
	}
	if err == nil {
		return
	}
	// The connection still works as it was, and another path of the same server
	// needs no new credential.
	if got, _ := one.Load().(string); got != secret {
		t.Fatalf("the first server got %q after the refused add", got)
	}
	one.Store("")
	mcpOp(t, mcpAdminReq{Op: "add", Conn: "docs", URL: first + "/mcp/v2", Tools: []string{"search"}})
	call()
	if got, _ := one.Load().(string); got != secret {
		t.Fatalf("the same server got %q after a new path", got)
	}
	// With its own credential the new server is fine, and gets only that.
	mcpOp(t, mcpAdminReq{Op: "add", Conn: "docs", URL: second + "/mcp", Tools: []string{"search"}, AuthName: "Authorization", AuthValue: "Bearer two"})
	call()
	if got, _ := two.Load().(string); got != "Bearer two" {
		t.Fatalf("the second server got %q", got)
	}
}

func TestMcpOrigin(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"https://a.example/x", "https://A.example:443/y?k=v", true},
		{"https://a.example/x", "http://a.example/x", false},
		{"https://a.example/x", "https://a.example:8443/x", false},
		{"https://a.example/x", "https://a.example.evil/x", false},
	} {
		if got := mcpOrigin(c.a) == mcpOrigin(c.b); got != c.same {
			t.Errorf("%s and %s: same server = %v", c.a, c.b, got)
		}
	}
	if s := mcpOrigin("https://a.example/x?key=SECRET"); strings.Contains(s, "SECRET") {
		t.Error(s)
	}
}
