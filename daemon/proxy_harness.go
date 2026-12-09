package main

// proxy_harness.go — the group's CURRENT harness activation, for the shared
// terminal's shims.
//
// `claude` / `codex` / `pi` in a group's tmux shell are fc-agent shims
// (fcguest/shellharness.go). Which one may run, and with which model and
// effort, must follow whatever provider/model/effort is activated for the
// group right now. The guest only learns the host's config.json when the host
// tells it — at init, on every turn (MsgReq) and on every shell attach — and a
// config change (koto ctl config_set, TUI /config, both configCmd →
// updateGroupConfig) pushes nothing to a running guest. A shim started in an
// idle, already-attached shell after such a change would therefore wire the
// OLD provider/model from fc-agent's cached /run/koto/harness.json.
//
// So the shim asks here at launch: GET proxyHarnessPath on the in-guest proxy
// bridge (127.0.0.1:18888 → this group's handler). The answer is read from the
// host's config.json at request time — the same loadGroupConfig read that
// groupProvider does for every LLM request this proxy routes — so the shim's
// provider check is made against the very provider its requests will be
// routed by. Pull, not push: no host→guest message, no daemon state to keep in
// step with VM lifecycle, and a guest that was asleep or booting cannot miss
// an update.
//
// Read-only and own-group only (h.group is fixed by the listener the request
// arrived on). It carries only provider/model/effort — values every turn
// already hands the guest in config.json — never a credential, base URL or
// MCP detail. Not an LLM path: answered before the allowlist gate, the
// in-flight limit and any credential, and never relayed upstream.

import (
	"encoding/json"
	"net/http"
)

// proxyHarnessPath is the activation endpoint (fcguest shellharness.go
// activationPath must match). The "/_koto/" prefix is no upstream API's.
const proxyHarnessPath = "/_koto/harness"

// harnessActivation is the group's current provider/model/effort. Model and
// effort are the RAW config values ("" = the harness's default), exactly what
// a turn's config.json carries; provider is resolved as groupProvider does.
type harnessActivation struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

// currentHarnessActivation reads g's config.json once (one snapshot, so a
// concurrent config_set cannot mix one write's provider with another's model).
func currentHarnessActivation(g string) harnessActivation {
	if g == "" {
		return harnessActivation{Provider: defaultProvider()}
	}
	c := loadGroupConfig(g)
	return harnessActivation{Provider: c.provider(), Model: c.str("model"), Effort: c.str("effort")}
}

// serveHarnessActivation answers proxyHarnessPath. GET only.
func (h *handler) serveHarnessActivation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "koto proxy: GET only", http.StatusMethodNotAllowed)
		return
	}
	b, err := json.Marshal(currentHarnessActivation(h.group))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}
