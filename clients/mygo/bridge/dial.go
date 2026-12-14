package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	"koto-protocol/pb"
)

// dialConfig mirrors how koto-tui reaches the daemon (tui/daemon.go): mTLS
// with a client cert from the creds dir, TLS 1.3, bearer token as per-RPC
// metadata (only over TLS), HTTP/2 keepalive for the long-lived streams.
// Nothing from here is ever sent to the browser.
type dialConfig struct {
	Endpoint   string // host:port of the daemon gRPC API
	CA         string
	Cert       string
	Key        string
	ServerName string
	Token      string
}

// dialConfigFromEnv applies the koto-tui env vars, with creds defaulting to
// files inside credsDir.
func dialConfigFromEnv(credsDir string) dialConfig {
	return dialConfig{
		Endpoint:   envOr("KOTO_ENDPOINT", "127.0.0.1:8443"),
		CA:         envOr("KOTO_CA", filepath.Join(credsDir, "ca.crt")),
		Cert:       envOr("KOTO_CERT", filepath.Join(credsDir, "client.crt")),
		Key:        envOr("KOTO_KEY", filepath.Join(credsDir, "client.key")),
		ServerName: os.Getenv("KOTO_SERVER_NAME"),
		Token:      os.Getenv("KOTO_TOKEN"),
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

type tokenCreds struct{ token string }

func (t tokenCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + t.token}, nil
}
func (tokenCreds) RequireTransportSecurity() bool { return true }

func (c dialConfig) tlsConfig() (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(c.Cert, c.Key)
	if err != nil {
		return nil, fmt.Errorf("client cert: %w", err)
	}
	caPEM, err := os.ReadFile(c.CA)
	if err != nil {
		return nil, fmt.Errorf("ca: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("ca %s: no certificates parsed", c.CA)
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		MinVersion:   tls.VersionTLS13,
	}
	if c.ServerName != "" {
		cfg.ServerName = c.ServerName
	}
	return cfg, nil
}

// dial builds the gRPC client. grpc.NewClient is lazy: it does not touch the
// network until the first RPC.
func dial(c dialConfig) (pb.KotoClient, *grpc.ClientConn, error) {
	tcfg, err := c.tlsConfig()
	if err != nil {
		return nil, nil, err
	}
	cc, err := grpc.NewClient(c.Endpoint,
		grpc.WithTransportCredentials(credentials.NewTLS(tcfg)),
		grpc.WithPerRPCCredentials(tokenCreds{c.Token}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("grpc client %s: %w", c.Endpoint, err)
	}
	return pb.NewKotoClient(cc), cc, nil
}
