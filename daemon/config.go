package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"koto/ociimage"
)

// ---- config --------------------------------------------------------------

// isClear reports whether a configReq RawMessage value should clear the
// corresponding key. Matches Python's `if v in (None, "", [])`.
func isClear(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false // absent — handled by caller, not "clear"
	}
	s := strings.TrimSpace(string(raw))
	return s == "null" || s == `""` || s == "[]"
}

func applyConfig(cfg map[string]any, key string, raw json.RawMessage) {
	if len(raw) == 0 {
		return // absent
	}
	if isClear(raw) {
		delete(cfg, key)
		// Clearing the egress profile means clearing it, not clearing one of
		// its two spellings. `network()` falls back to the legacy `internet`
		// key, so deleting only `network` on a pre-migration config left
		// `internet:"full"` resolving to wan — an operator revoking egress
		// with `-network=` kept public WAN access, and the config read back
		// would say so while the VM did not (audit M91).
		if key == "network" || key == "internet" {
			delete(cfg, "network")
			delete(cfg, "internet")
		}
		return
	}
	if key == "provider" {
		// Only the providers in knownProviders (providers.go) are supported.
		// Anything else is silently rejected so a typo doesn't silently swap
		// providers — the next /config call will still show the previous value.
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		if p, ok := normProvider(s); ok {
			cfg[key] = p
		}
		return
	}
	if key == "network" {
		// Egress profile: none|wan|lan|full (see fcnet.go for the destination
		// classes). Frame filter + guest env apply on the next spawn
		// (/restart). The proxy-side L7 gate takes the stricter of the booted
		// profile and this value: lowering to "none" denies proxy egress on
		// the very next request, raising waits for /restart (audit H1).
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		s = strings.ToLower(strings.TrimSpace(s))
		switch s {
		case fcNetNone, fcNetWAN, fcNetLAN, fcNetFull:
			cfg[key] = s
			// Same reason as the clear above: leave no legacy spelling behind
			// that a later read could resolve through.
			delete(cfg, "internet")
		}
		return
	}
	if key == "internet" {
		// Legacy key (pre-rename, none|full). Old clients (Android proto tag
		// 9, old TUIs) still send it: map to the network profile and migrate
		// the config forward — full→wan (the secure reading: public internet
		// without the host LAN; LAN is an explicit network=lan/full opt-in),
		// none→none. The stored key is always "network"; "internet" never
		// lands on disk again.
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		delete(cfg, "internet")
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "full":
			cfg["network"] = fcNetWAN
		case "none":
			cfg["network"] = fcNetNone
		}
		return
	}
	if key == "size" {
		// Machine preset: small|medium|large (see fcSizePresets). Applies on
		// the next spawn (/restart). Unknown values are silently rejected,
		// preserving the prior value — same shape as the internet branch.
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		s = strings.ToLower(strings.TrimSpace(s))
		if _, ok := fcSizePresets[s]; ok {
			cfg[key] = s
		}
		return
	}
	if key == "root" {
		// Passwordless sudo + writable-persistent root overlay inside the
		// guest: yes|no. Applies on the next spawn (/restart) — fc-agent
		// applies it at boot (groupRoot → init "root" → enableRoot). The
		// microVM's KVM boundary contains root-in-guest, so this doesn't widen
		// the host blast radius. Unknown values are silently rejected, same
		// shape as the internet branch.
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		s = strings.ToLower(strings.TrimSpace(s))
		switch s {
		case "yes", "no":
			cfg[key] = s
		}
		return
	}
	if key == "kvm" {
		// Nested virtualization: yes|no. Applies on the next spawn (/restart):
		// fcVMConfig masks VMX/SVM out of the guest's CPUID unless this is
		// yes (see groupKVM). Unknown values are silently rejected, same shape
		// as root.
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		s = strings.ToLower(strings.TrimSpace(s))
		switch s {
		case "yes", "no":
			cfg[key] = s
		}
		return
	}
	if key == "autostart" {
		// Boot this group's VM with the daemon: yes|no. Read once at daemon
		// startup (autostartGroups), so unlike the other spawn-time knobs a
		// /restart of the group does nothing — it applies on the next daemon
		// start. Unknown values are silently rejected, same shape as root.
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		s = strings.ToLower(strings.TrimSpace(s))
		switch s {
		case "yes", "no":
			cfg[key] = s
		}
		return
	}
	if key == "ports" {
		// Accept either a JSON array of ints or a comma-separated string so
		// `/config ports=8080,3000` (TUI tokenization splits on whitespace,
		// not commas) works without quoting. Range-check to [1024, 65535] —
		// privileged ports (<1024) can't be bound by rootless containers,
		// and we don't want to publish e.g. port 0.
		var ints []int
		if err := json.Unmarshal(raw, &ints); err != nil {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return
			}
			for _, tok := range strings.Split(s, ",") {
				tok = strings.TrimSpace(tok)
				if tok == "" {
					continue
				}
				n, err := strconv.Atoi(tok)
				if err != nil {
					return
				}
				ints = append(ints, n)
			}
		}
		seen := map[int]bool{}
		out := []int{}
		for _, p := range ints {
			if p < 1024 || p > 65535 || seen[p] {
				continue
			}
			// Bounded in COUNT, not just in range (audit 2026-09-11 L129).
			// Every entry becomes a host listener with its own accept loop and
			// a guest-side bridge, and the whole list is serialised into the
			// guest's init request — so a caller authorized to configure a
			// group could hand it 64,000 of them and spend the daemon's
			// descriptors and goroutines (and quite possibly stop that VM from
			// booting at all) with one valid config write. Publishing a few
			// services is what this is for; there is no legitimate list this
			// long.
			if len(out) >= configMaxPorts {
				break
			}
			seen[p] = true
			out = append(out, p)
		}
		cfg[key] = out
		return
	}
	if key == "model" || key == "effort" {
		// Free-form strings that render in every client's status bar, fleet
		// table and /config echo, settable by main on any peer through the
		// ctl plane — an OSC escape stored here reached the operator's
		// terminal on every view (audit M9b). Identifier charset, bounded.
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return
		}
		s = strings.TrimSpace(s)
		if s == "" || len(s) > configMaxIdent || !configIdentRE.MatchString(s) {
			return
		}
		cfg[key] = s
		return
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return
	}
	cfg[key] = v
}

// configIdentRE is the charset for model/effort: what model ids across both
// providers actually use (claude-sonnet-5, qwen/qwen3-235b, kimi-k2.5,
// gpt-4.1:free) and nothing a terminal interprets.
var configIdentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]*$`)

const configMaxIdent = 128

// configMaxPorts bounds the published-port list (audit 2026-09-11 L129). Each
// entry costs a host listener plus an accept loop and a guest-side bridge.
const configMaxPorts = 32

// ---- the one config.json writer -------------------------------------------
//
// config.json is read-modify-written WHOLE by three callers — configCmd here,
// and seedSpawnConfig / ensureProviderConfig in groups.go — each of which
// parsed the file, changed a couple of keys, and wrote the rest back. With no
// lock between read and write, the last writer's stale copy of every OTHER key
// wins: an operator lowering `network` to none, or clearing `root`, could be
// undone seconds later by a spawn seeding `provider` from a snapshot taken
// before the change. Posture is admin-only (M7) precisely so it cannot be
// lowered by a lesser principal; restoring it through a stale rewrite is the
// same outcome by another route.
//
// os.WriteFile also truncates in place, so a concurrent reader could see
// half a document. groupNetwork/groupRoot fail CLOSED on a parse error, so
// that window was not an escalation, but a config read that silently answers
// "default" because it caught a write mid-flight is not something to leave in.
var cfgMuMap sync.Map // group -> *sync.Mutex

func cfgMu(g string) *sync.Mutex {
	m, _ := cfgMuMap.LoadOrStore(g, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func groupConfigPath(g string) string {
	return filepath.Join(vol(g), ".cs", "config.json")
}

// updateGroupConfig is the only way config.json changes. It holds the group's
// config lock across read, mutate and commit, and commits by rename so a
// reader sees either the old document or the new one. mutate sees the parsed
// document and edits it in place; the returned map is the committed state.
func updateGroupConfig(g string, mutate func(map[string]any)) (map[string]any, error) {
	mu := cfgMu(g)
	mu.Lock()
	defer mu.Unlock()
	// Republish the live egress policy from the file we just committed (or
	// failed to touch), still under the lock: two concurrent writers can then
	// never leave the enforced policy different from config.json, which a
	// publish after Unlock allowed (the later commit could publish first).
	defer publishAllowLocked(g)
	return updateGroupConfigLocked(g, mutate)
}

func updateGroupConfigLocked(g string, mutate func(map[string]any)) (map[string]any, error) {
	p := groupConfigPath(g)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	oldB, err := readGroupConfigFile(p)
	if err != nil {
		// Never rewrite a file we could not read or parse: the rewrite would
		// start from {} and silently drop every key in it — including an
		// egress allowlist, which would turn a corrupt (deny-all) list into
		// no list at all. Fail closed; the operator fixes the file by hand.
		return nil, err
	}
	if len(oldB) > 0 {
		_ = json.Unmarshal(oldB, &cfg) // validated by readGroupConfigFile
	}
	mutate(cfg)
	newB, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	if bytes.Equal(oldB, newB) {
		return cfg, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".config.json.*")
	if err != nil {
		return cfg, err
	}
	name := tmp.Name()
	if _, err := tmp.Write(newB); err != nil {
		tmp.Close()
		os.Remove(name)
		return cfg, err
	}
	if err := tmp.Chmod(0o600); err != nil { // keep the atomic rewrite owner-only too (M113)
		tmp.Close()
		os.Remove(name)
		return cfg, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return cfg, err
	}
	if err := os.Rename(name, p); err != nil {
		os.Remove(name)
		return cfg, err
	}
	return cfg, nil
}

func configCmd(req configReq) configResp {
	// mcp is not a config key on ANY path (operator gRPC included): MCP access
	// lives in the admin-only registry (mcp_admin.go), so a config grant —
	// even config_posture — can never become an upstream tool grant.
	if len(req.Mcp) > 0 {
		return configResp{BaseResp: errResp("mcp is not a config key — MCP access is managed with koto ctl mcp (operator-only)")}
	}
	// A group must EXIST before it can be configured (audit 2026-09-11 L87).
	// updateGroupConfig's first act is MkdirAll under the caller's group path,
	// so a syntactically valid name was enough to create persistent state —
	// a directory, a .cs subdirectory and a config.json — for a name that is
	// in no registry, boots no VM and is listed nowhere, leaving no way to
	// find or remove it except by hand. An ACL grant says the caller may
	// configure that target; it does not say the target is a group.
	//
	// Same split ensure() draws (M14): creating a group is spawn's job, and
	// spawn is the path that is quota-checked.
	if !validGroupName(req.Group) {
		return configResp{BaseResp: errResp("invalid group name")}
	}
	if _, known := readGroups()[req.Group]; !known {
		return configResp{BaseResp: errResp("no such group: " + req.Group + " (spawn it first)")}
	}
	// image= is validated against the catalog BEFORE the write, so a raw ref
	// or unknown name is refused with a readable error instead of being
	// silently dropped like the other keys' bad values.
	pin, setImage, err := imagePinFromRaw(req.Image)
	if err != nil {
		return configResp{BaseResp: errResp(err.Error())}
	}
	// allow= gets the same treatment: an egress allowlist with a typo must be
	// refused loudly, never dropped while the previous list stays in force.
	allowList, setAllow, err := allowFromRaw(req.Allow)
	if err != nil {
		return configResp{BaseResp: errResp(err.Error())}
	}
	// mode= is per SESSION and lives in the host session registry, never in
	// config.json (session_modes.go). Validate it — and a provider switch that
	// would strand a restricted session on a harness that cannot honour it —
	// before anything is written, so a refused request changes nothing.
	newProvider := groupProviderName(req.Group)
	if len(req.Provider) > 0 {
		var p string
		if json.Unmarshal(req.Provider, &p) == nil {
			if np, ok := normProvider(p); ok {
				newProvider = np
			} else if strings.TrimSpace(p) == "" {
				newProvider = defaultProvider()
			}
		}
	}
	var setMode bool
	var modeVal, modeSess string
	if len(req.Mode) > 0 {
		var m string
		if err := json.Unmarshal(req.Mode, &m); err != nil {
			return configResp{BaseResp: errResp("mode: must be a string")}
		}
		s, err := normalizeSession(req.Session)
		if err != nil {
			return configResp{BaseResp: errResp("session: " + err.Error())}
		}
		mv, ok := normMode(m)
		if !ok {
			return configResp{BaseResp: errResp(fmt.Sprintf("invalid mode %q (yolo, plan or confirm)", m))}
		}
		if !harnessSupportsMode(newProvider, mv) {
			merr := modeUnsupportedErr(newProvider, mv)
			if len(req.Provider) == 0 {
				// The running harness is the one that refuses: the operator
				// asked for a tighter posture than it can enforce, so the
				// in-flight turn does not get to finish under yolo — it is
				// cancelled and its job ends with this same error
				// (mode_live.go). Nothing is stored.
				applyModeChange(req.Group, s, mv, merr)
			}
			return configResp{BaseResp: errResp(merr.Error())}
		}
		if mv != modeYolo && isReservedSession(s) && goalIsJudgeSession(req.Group, s) {
			return configResp{BaseResp: errResp("goal judge sessions always run yolo — the judge never asks (set the mode on the goal's work session)")}
		}
		setMode, modeVal, modeSess = true, mv, s
	}
	if len(req.Provider) > 0 && !harnessSupportsMode(newProvider, modePlan) {
		for s, m := range listSessionModes(req.Group) {
			if setMode && s == modeSess && modeVal == modeYolo {
				continue
			}
			return configResp{BaseResp: errResp(fmt.Sprintf(
				"session %s is in mode %s, which %s does not support yet — set it to yolo first",
				sessionMarkerName(s), m, harnessName(newProvider)))}
		}
	}
	cfg, err := updateGroupConfig(req.Group, func(cfg map[string]any) {
		applyConfig(cfg, "model", req.Model)
		applyConfig(cfg, "effort", req.Effort)
		applyConfig(cfg, "ports", req.Ports)
		applyConfig(cfg, "provider", req.Provider)
		// Legacy key first, explicit "network" second — a request carrying
		// both resolves in favor of the new key.
		applyConfig(cfg, "internet", req.Internet)
		applyConfig(cfg, "network", req.Network)
		applyConfig(cfg, "size", req.Size)
		applyConfig(cfg, "root", req.Root)
		applyConfig(cfg, "autostart", req.Autostart)
		applyConfig(cfg, "kvm", req.KVM)
		if setImage {
			setGroupImage(req.Group, cfg, pin)
		}
		if setAllow {
			setAllowConfig(cfg, allowList)
		}
	})
	if err != nil {
		return configResp{BaseResp: errResp("write config: " + err.Error())}
	}
	eff := effectiveConfig(req.Group, cfg)
	if setMode {
		mv, err := setSessionMode(req.Group, modeSess, modeVal, newProvider)
		if err != nil {
			return configResp{BaseResp: errResp(err.Error())}
		}
		eff["mode"] = mv
		eff["mode_session"] = sessionMarkerName(modeSess)
		// Immediate effect (mode_live.go): an in-flight turn still running
		// the old mode is cut and re-run under this one before we answer.
		eff["mode_apply"] = applyModeChange(req.Group, modeSess, mv, nil).apply()
	}
	if setAllow {
		// The gateway filter is host-side: swap the running VM's allow set
		// in place (no restart). Tell the caller which happened.
		eff["allow_apply"] = allowApplyStatus(req.Group)
	}
	return configResp{BaseResp: baseResp{OK: true}, Config: eff}
}

// imageDefaultDisplay is what koto config shows for a group with no image=:
// it boots the catalog default, so name that, never koto-default.
const imageDefaultDisplay = "(default: " + ociimage.FedoraName + ")"

// effectiveConfig resolves every knob to the value the group actually runs
// with — defaults filled in — so clients can show the full configuration, not
// only the keys a user happened to set. Disk still holds only explicit keys
// (this is display-only, computed after the write); resolution goes through
// the same accessors the runtime uses, so each default has a single source of
// truth. The legacy "internet" key is folded into "network".
func effectiveConfig(g string, cfg map[string]any) map[string]any {
	eff := map[string]any{}
	for k, v := range cfg {
		eff[k] = v
	}
	delete(eff, "internet") // superseded by network (groupNetwork folds it in)
	eff["provider"] = groupProviderName(g)
	eff["model"] = groupModelName(g)
	eff["network"] = groupNetwork(g)
	if groupRoot(g) {
		eff["root"] = "yes"
	} else {
		eff["root"] = "no"
	}
	if groupKVM(g) {
		eff["kvm"] = "yes"
	} else {
		eff["kvm"] = "no"
	}
	if groupAutostart(g) {
		eff["autostart"] = "yes"
	} else {
		eff["autostart"] = "no"
	}
	size := "small"
	if s, ok := cfg["size"].(string); ok {
		if k := strings.ToLower(strings.TrimSpace(s)); fcSizePresets[k].memMiB != 0 {
			size = k
		}
	}
	eff["size"] = size
	bwBytes, ioOps := fcResolveIO(g)
	eff["io"] = fmt.Sprintf("%dMiB/s / %dops", bwBytes>>20, ioOps)
	if _, ok := eff["effort"]; !ok {
		eff["effort"] = "(default)"
	}
	// No image= boots the catalog default (fedora); say so rather than naming
	// koto-default, which is now only the explicit legacy opt-out.
	// allow: canonical comma form of what the gateway enforces; "(none)" =
	// no narrowing, the profile alone decides.
	if a := groupConfig(cfg).allowDisplay(); len(a) > 0 {
		eff[cfgAllow] = strings.Join(a, ",")
	} else {
		eff[cfgAllow] = "(none)"
	}
	if v, _ := eff["image"].(string); v == "" {
		eff["image"] = imageDefaultDisplay
	}
	return eff
}

// errConfigCorrupt marks a config.json that exists but cannot be read or does
// not parse as a JSON object. Writers refuse to clobber it and the egress
// allowlist reader enforces it as deny-all (fail closed).
var errConfigCorrupt = errors.New("config.json is unreadable or malformed; fix or remove it by hand")

// readGroupConfigFile returns the raw config.json. A missing file is (nil,
// nil) — a fresh group. Any other read error, or content that is not a JSON
// object, is errConfigCorrupt.
func readGroupConfigFile(p string) ([]byte, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %v", errConfigCorrupt, err)
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil, fmt.Errorf("%w: %v", errConfigCorrupt, err)
	}
	if obj == nil { // "null" parses into a nil map without error
		return nil, fmt.Errorf("%w: not a JSON object", errConfigCorrupt)
	}
	return b, nil
}

// loadGroupConfigStrict is loadGroupConfig that reports a corrupt file
// instead of answering "empty config". Use it wherever "empty" would widen
// a policy.
func loadGroupConfigStrict(g string) (groupConfig, error) {
	b, err := readGroupConfigFile(groupConfigPath(g))
	if err != nil || b == nil {
		return nil, err
	}
	var cfg map[string]any
	_ = json.Unmarshal(b, &cfg)
	return cfg, nil
}
