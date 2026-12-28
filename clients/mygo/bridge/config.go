package main

// A group's configuration: "config_get", "config_models" and "config_set",
// answered with one "config_ack" each. The fields and their values are the
// TUI's edit-group dialog (tui/groupopts.go, tui/editgroup.go).
//
// The daemon drops a value it does not know without a word, so configSet
// refuses a request with any bad key or value before the first RPC, and
// compares what the daemon answers with what was asked for. Keys the TUI's
// dialog does not edit (image, mode, mcp, internet) are refused.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"

	"koto-protocol/pb"
)

// configAPI is what the configuration needs beyond daemonAPI.
type configAPI interface {
	Config(ctx context.Context, in *pb.ConfigReq, opts ...grpc.CallOption) (*pb.ConfigResp, error)
	Restart(ctx context.Context, in *pb.GroupReq, opts ...grpc.CallOption) (*pb.SpawnResp, error)
	Models(ctx context.Context, in *pb.ModelsReq, opts ...grpc.CallOption) (*pb.ModelsResp, error)
	Providers(ctx context.Context, in *pb.ProvidersReq, opts ...grpc.CallOption) (*pb.ProvidersResp, error)
}

// restartTimeout bounds a restart: the VM stops and boots.
const restartTimeout = 3 * time.Minute

type modelOut struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// configAck answers a config_* frame. Config has one string per key, "" for
// the default; a key the bridge could not read is left out, and the client
// must not offer to change it.
type configAck struct {
	T        string            `json:"t"`  // "config_ack"
	Op       string            `json:"op"` // "get", "models" or "set"
	Group    string            `json:"group"`
	Provider string            `json:"provider,omitempty"` // models: whose
	OK       bool              `json:"ok"`
	Error    string            `json:"error,omitempty"`
	Config   map[string]string `json:"config,omitempty"`
	// Providers are the ones with a login on the daemon's host; absent if
	// the daemon did not say.
	Providers []string   `json:"providers,omitempty"`
	Models    []modelOut `json:"models,omitempty"`
	// Saved and Restarted say how far a set got, also when it failed.
	Saved     bool `json:"saved,omitempty"`
	Restarted bool `json:"restarted,omitempty"`
}

// configValues are the keys with a fixed set of values. "" is the default of
// effort; the others always have a value.
var configValues = map[string][]string{
	"provider":  {"claudesdk", "venice", "openai", "minimax"},
	"effort":    {"", "low", "medium", "high", "xhigh", "max"},
	"network":   {"none", "wan", "lan", "full"},
	"size":      {"small", "medium", "large", "xlarge"},
	"root":      {"no", "yes"},
	"autostart": {"no", "yes"},
	"kvm":       {"no", "yes"},
}

// modelRE is the daemon's rule (daemon/config.go configIdentRE).
var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

const (
	maxPorts    = 32       // daemon configMaxPorts
	maxAllowLen = 16 << 10 // more than its 256 entries need
	maxModels   = 500
)

// checkConfigValue says whether v may be sent as key.
func checkConfigValue(key, v string) error {
	if vals, ok := configValues[key]; ok {
		if !slices.Contains(vals, v) {
			return fmt.Errorf("%s: %q is not one of its values", key, v)
		}
		return nil
	}
	switch key {
	case "model":
		if v != "" && !modelRE.MatchString(v) {
			return errors.New("model: use A-Z a-z 0-9 . _ : / @ + -, at most 128, starting with a letter or digit")
		}
	case "ports":
		_, err := canonPorts(v)
		return err
	case "allow": // the daemon checks every entry and refuses the list aloud
		if len(v) > maxAllowLen {
			return errors.New("allow: the list is too long")
		}
	default:
		return fmt.Errorf("%q cannot be changed here", key)
	}
	return nil
}

// canonPorts is a list like "8080, 3000" as "8080,3000".
func canonPorts(s string) (string, error) {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(p)
		switch {
		case err != nil || n < 1024 || n > 65535:
			return "", fmt.Errorf("ports: %q is not a number from 1024 to 65535", p)
		case slices.Contains(out, strconv.Itoa(n)):
			return "", fmt.Errorf("ports: %d is there twice", n)
		}
		out = append(out, strconv.Itoa(n))
	}
	if len(out) > maxPorts {
		return "", fmt.Errorf("ports: at most %d", maxPorts)
	}
	return strings.Join(out, ","), nil
}

// readConfig is the daemon's effective configuration in the bridge's
// spelling. What it cannot read is left out.
func readConfig(cfg map[string]any) map[string]string {
	out := map[string]string{}
	for key, vals := range configValues {
		v, ok := cfg[key].(string)
		if key == "effort" && (cfg[key] == nil || v == "(default)") {
			v, ok = "", true
		}
		if ok && slices.Contains(vals, v) {
			out[key] = v
		}
	}
	if v, ok := cfg["model"].(string); ok && checkConfigValue("model", v) == nil {
		out["model"] = v
	}
	// "!invalid (deny-all)" is a stored list that no longer parses.
	if v, ok := cfg["allow"].(string); ok && !strings.HasPrefix(v, "!") {
		if out["allow"] = v; v == "(none)" {
			out["allow"] = ""
		}
	}
	if v, there := cfg["ports"]; !there || v == nil {
		out["ports"] = ""
	} else if list, ok := v.([]any); ok {
		var ps []string
		for _, x := range list {
			if n, ok := x.(float64); ok && n == math.Trunc(n) {
				ps = append(ps, strconv.Itoa(int(n)))
			}
		}
		if s, err := canonPorts(strings.Join(ps, ",")); err == nil && len(ps) == len(list) {
			out["ports"] = s
		}
	}
	return out
}

// configReq is the request that sets exactly the keys in set.
func configReq(group string, set map[string]string) *pb.ConfigReq {
	r := &pb.ConfigReq{Group: group}
	for key, to := range map[string]**string{
		"provider": &r.Provider, "model": &r.Model, "effort": &r.Effort, "network": &r.Network, "size": &r.Size,
		"root": &r.Root, "autostart": &r.Autostart, "kvm": &r.Kvm, "ports": &r.Ports, "allow": &r.Allow,
	} {
		if v, ok := set[key]; ok {
			*to = &v
		}
	}
	return r
}

// configFrame answers one config_* frame.
func (c *conn) configFrame(op string, f inFrame) {
	ack := configAck{T: "config_ack", Op: op, Group: f.Group, Provider: f.Provider}
	err := func() error {
		if !nameRE.MatchString(f.Group) {
			return errors.New("invalid group name")
		}
		api, ok := c.h.api.(configAPI)
		if !ok {
			return errors.New("not supported by this daemon")
		}
		switch op {
		case "get":
			return c.configGet(api, &ack)
		case "models":
			return c.configModels(api, &ack)
		}
		return c.configSet(api, &ack, f.Set, f.Restart)
	}()
	if ack.OK = err == nil; err != nil {
		ack.Error = err.Error()
	}
	_ = c.send(ack)
	if ack.Saved || ack.Restarted {
		c.list()
	}
}

func (c *conn) configGet(api configAPI, ack *configAck) error {
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := api.Config(ctx, configReq(ack.Group, nil)) // sets nothing
	if err := callErr("config", r, err); err != nil {
		return err
	}
	ack.Config = readConfig(r.GetConfig().AsMap())
	// Without it the client offers every provider, as the TUI does.
	if p, err := api.Providers(ctx, &pb.ProvidersReq{}); callErr("providers", p, err) == nil {
		for _, s := range p.GetProviders() {
			if s.GetConfigured() && slices.Contains(configValues["provider"], s.GetName()) {
				ack.Providers = append(ack.Providers, s.GetName())
			}
		}
	}
	return nil
}

func (c *conn) configModels(api configAPI, ack *configAck) error {
	if err := checkConfigValue("provider", ack.Provider); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
	defer cancel()
	r, err := api.Models(ctx, &pb.ModelsReq{Provider: ack.Provider})
	if err := callErr("models", r, err); err != nil {
		return err
	}
	for _, m := range r.GetModels() {
		if len(ack.Models) < maxModels && modelRE.MatchString(m.GetId()) {
			ack.Models = append(ack.Models, modelOut{ID: m.GetId(), Name: m.GetDisplayName()})
		}
	}
	return nil
}

// configSet saves set and then, if asked, restarts the VM, so that it boots
// with the new values. An empty set with restart is a restart that failed
// before.
func (c *conn) configSet(api configAPI, ack *configAck, set map[string]string, restart bool) error {
	keys := slices.Sorted(maps.Keys(set))
	if len(keys) == 0 && !restart {
		return errors.New("nothing to change")
	}
	for _, k := range keys {
		if err := checkConfigValue(k, set[k]); err != nil {
			return err
		}
	}
	if v, ok := set["ports"]; ok { // as the daemon stores them
		set = maps.Clone(set)
		set["ports"], _ = canonPorts(v)
	}
	if _, busy := c.h.configuring.LoadOrStore(ack.Group, true); busy {
		return errors.New("the configuration of " + ack.Group + " is being changed")
	}
	defer c.h.configuring.Delete(ack.Group)
	if len(keys) > 0 {
		ctx, cancel := context.WithTimeout(c.ctx, rpcTimeout)
		defer cancel()
		r, err := api.Config(ctx, configReq(ack.Group, set))
		if err := callErr("config", r, err); err != nil {
			return err
		}
		ack.Saved = true
		ack.Config = readConfig(r.GetConfig().AsMap())
		for _, k := range keys {
			if k == "allow" || k == "model" && set[k] == "" {
				continue // the daemon's own spelling, or its default's name
			}
			if got, ok := ack.Config[k]; !ok || got != set[k] {
				return fmt.Errorf("the daemon did not take %s", k)
			}
		}
	}
	if restart {
		// A browser that goes away must not leave the VM stopped halfway.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), restartTimeout)
		defer cancel()
		r, err := api.Restart(ctx, &pb.GroupReq{Group: ack.Group})
		if err := callErr("restart", r, err); err != nil {
			if ack.Saved {
				return fmt.Errorf("saved, but the restart failed: %w", err)
			}
			return err
		}
		ack.Restarted = true
	}
	return nil
}
