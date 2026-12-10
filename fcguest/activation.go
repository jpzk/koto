package main

// activation.go — the shell shims ask the host what is activated NOW.
//
// fc-agent's /run/koto/harness.json is a cache: it is rewritten whenever the
// host hands the guest its config.json (init, every turn, every shell attach),
// but a provider/model/effort change made while the group is idle (koto ctl
// config_set, TUI /config) pushes nothing to the guest. A shim launched after
// such a change would wire, and check the provider against, the OLD values.
//
// So at launch the shim asks the group's proxy (daemon/proxy_harness.go) over
// the in-guest bridge, which reads the host's config.json at request time —
// the same read that decides where the shim's LLM requests are routed. The
// cache still supplies what only the guest knows (the bridge env, MCP grant
// names), and stands in for the activation only when the proxy cannot answer
// (a daemon that predates the endpoint), with a warning on stderr.
//
// A raw HTTP/1.0 GET over loopback, not net/http: fc-agent is the guest's init
// and this is its only HTTP client; pulling in net/http for one fixed request
// would grow every VM's agent binary by megabytes. No proxy env is consulted
// (HTTP_PROXY must never redirect this), and the reply is size- and
// time-bounded.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// activationPath must match daemon/proxy_harness.go proxyHarnessPath.
const activationPath = "/_koto/harness"

var (
	// activationAddr is the in-guest proxy bridge (tests point it elsewhere).
	activationAddr    = net.JoinHostPort("127.0.0.1", strconv.Itoa(guestProxyTCP))
	activationTimeout = 3 * time.Second
)

// activationMax bounds the reply (it is three short strings).
const activationMax = 8 << 10

// harnessActivation is the group's current provider/model/effort as the host
// sees it. Model/effort "" = the harness's default, as in config.json.
type harnessActivation struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	// Cred: for claudesdk, the kind of credential the proxy injects
	// (daemon anthropicCredKind; credSubscription = a Claude OAuth login).
	// "" from a daemon that predates the field: unknown, pi is not refused.
	Cred string `json:"cred,omitempty"`
}

// credSubscription is daemon/provider_status.go credKindSubscription.
const credSubscription = "subscription"

// fetchActivation asks the group's proxy for the current activation.
func fetchActivation() (harnessActivation, error) {
	var a harnessActivation
	c, err := net.DialTimeout("tcp", activationAddr, activationTimeout)
	if err != nil {
		return a, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(activationTimeout))
	if _, err := io.WriteString(c, "GET "+activationPath+" HTTP/1.0\r\nHost: koto\r\nAccept: application/json\r\n\r\n"); err != nil {
		return a, err
	}
	raw, err := io.ReadAll(io.LimitReader(c, activationMax+1))
	if err != nil {
		return a, err
	}
	if len(raw) > activationMax {
		return a, fmt.Errorf("reply larger than %d bytes", activationMax)
	}
	body, err := activationBody(raw)
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return a, fmt.Errorf("unreadable reply: %v", err)
	}
	if a.Provider == "" {
		return a, fmt.Errorf("reply names no provider")
	}
	return a, nil
}

// activationBody checks an HTTP/1.x reply for status 200 and returns its body
// (honouring Content-Length when present; the server closes after an HTTP/1.0
// reply, so the rest of the stream is the body otherwise). Chunked encoding is
// refused — a Go server never chunks a reply to an HTTP/1.0 request.
func activationBody(raw []byte) ([]byte, error) {
	head, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok {
		return nil, fmt.Errorf("truncated reply")
	}
	sc := bufio.NewScanner(bytes.NewReader(head))
	if !sc.Scan() {
		return nil, fmt.Errorf("empty reply")
	}
	status := strings.Fields(sc.Text())
	if len(status) < 2 || !strings.HasPrefix(status[0], "HTTP/1.") {
		return nil, fmt.Errorf("not an HTTP reply")
	}
	if status[1] != "200" {
		return nil, fmt.Errorf("proxy answered %s", strings.Join(status[1:], " "))
	}
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), ":")
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "transfer-encoding":
			if !strings.EqualFold(v, "identity") {
				return nil, fmt.Errorf("unsupported transfer-encoding %q", v)
			}
		case "content-length":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > len(body) {
				return nil, fmt.Errorf("bad content-length %q", v)
			}
			body = body[:n]
		}
	}
	return body, nil
}

// withActivation is st with the activation's provider/model/effort.
func (st harnessState) withActivation(a harnessActivation) harnessState {
	st.Provider, st.Model, st.Effort, st.Cred = a.Provider, a.Model, a.Effort, a.Cred
	return st
}

// resolveHarnessState is what a shim wires: the cached state (bridge env, MCP
// grant names) carrying the host's CURRENT activation. src says where the
// activation came from ("host" or "cache").
func resolveHarnessState(stderr io.Writer) (st harnessState, src string, err error) {
	st, err = readHarnessState()
	if err != nil {
		return st, "", err
	}
	a, aerr := fetchActivation()
	if aerr != nil {
		fmt.Fprintf(stderr, "koto: could not ask the koto proxy for this group's current provider (%v); "+
			"using the one fc-agent last recorded (%q)\n", aerr, st.Provider)
		return st, "cache", nil
	}
	return st.withActivation(a), "host", nil
}
