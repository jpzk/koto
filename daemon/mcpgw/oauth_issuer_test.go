package mcpgw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"koto/mcpreg"
)

// A client secret that was registered at one authorization server is sent to no
// other. The MCP server only says which one it uses; the operator says which one
// the client belongs to.
func TestOnboardSendsAClientSecretOnlyToItsIssuer(t *testing.T) {
	const id, secret = "operator-client", "SENTINEL-registered-elsewhere"
	var tokenCalls atomic.Int32
	var got atomic.Value
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.WriteHeader(401)
		case "/.well-known/oauth-protected-resource/mcp":
			jsonOut(w, 200, map[string]any{"resource": s.URL + "/mcp", "authorization_servers": []string{s.URL}})
		case "/.well-known/oauth-authorization-server":
			jsonOut(w, 200, map[string]any{"issuer": s.URL, "token_endpoint": s.URL + "/token"})
		case "/token":
			tokenCalls.Add(1)
			_, p, _ := r.BasicAuth()
			got.Store(p)
			jsonOut(w, 200, map[string]any{"access_token": "x", "token_type": "Bearer", "expires_in": 60})
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	onboard := func(issuer string) (*mcpreg.OAuth, error) {
		return Onboard(context.Background(), HTTPClient(5*time.Second), s.URL+"/mcp", OnboardReq{
			Grant: mcpreg.GrantClientCredentials, ClientID: id, ClientSecret: secret, Issuer: issuer})
	}
	for _, issuer := range []string{"", "https://as.example.com", s.URL + "/other"} {
		_, err := onboard(issuer)
		if err == nil {
			t.Errorf("issuer %q: accepted for a client of another authorization server", issuer)
			continue
		}
		if !strings.Contains(err.Error(), s.URL) || strings.Contains(err.Error(), secret) {
			t.Errorf("issuer %q: the message has to name the server's issuer and no secret: %v", issuer, err)
		}
	}
	if n := tokenCalls.Load(); n != 0 {
		t.Fatalf("the token endpoint was asked %d times", n)
	}
	// The right issuer works, with or without a slash at the end.
	for _, issuer := range []string{s.URL, s.URL + "/"} {
		if o, err := onboard(issuer); err != nil || o.ClientSecret != secret || got.Load() != secret {
			t.Fatalf("issuer %q: refused or not used: %v", issuer, err)
		}
	}
}
