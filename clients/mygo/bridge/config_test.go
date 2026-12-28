package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	"koto-protocol/pb"
)

// cfgFake is a daemon with one configuration. Like the real one it drops the
// keys in deaf without an error. It records the calls that change something.
type cfgFake struct {
	fakeAPI
	cfg          map[string]any
	deaf         string
	cfgErr       error
	restartErr   error
	provErr      error
	sets         []*pb.ConfigReq
	restarts     []*pb.GroupReq
	restartCtxOK bool
	order        []string
}

func (f *cfgFake) Config(_ context.Context, r *pb.ConfigReq, _ ...grpc.CallOption) (*pb.ConfigResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfgErr != nil {
		return nil, f.cfgErr
	}
	changed := false
	for key, v := range map[string]*string{"provider": r.Provider, "model": r.Model, "effort": r.Effort, "network": r.Network,
		"size": r.Size, "root": r.Root, "autostart": r.Autostart, "kvm": r.Kvm, "ports": r.Ports, "allow": r.Allow} {
		if v == nil {
			continue
		}
		changed = true
		if key == f.deaf {
			continue
		}
		switch f.cfg[key] = *v; {
		case key == "ports" && *v == "":
			delete(f.cfg, key)
		case key == "ports":
			var ps []any
			for range strings.Split(*v, ",") {
				ps = append(ps, 8080.0+float64(len(ps)))
			}
			f.cfg[key] = ps
		case key == "effort" && *v == "":
			f.cfg[key] = "(default)"
		}
	}
	if r.Image != nil || r.Mode != nil || r.Mcp != nil || r.Internet != nil {
		return nil, errors.New("a key nobody may set here")
	}
	if changed {
		f.sets, f.order = append(f.sets, r), append(f.order, "config")
	}
	s, err := structpb.NewStruct(f.cfg)
	return &pb.ConfigResp{Ok: true, Config: s}, err
}

func (f *cfgFake) Restart(ctx context.Context, r *pb.GroupReq, _ ...grpc.CallOption) (*pb.SpawnResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts, f.order, f.restartCtxOK = append(f.restarts, r), append(f.order, "restart"), ctx.Err() == nil
	return &pb.SpawnResp{Ok: f.restartErr == nil}, f.restartErr
}

func (f *cfgFake) Models(_ context.Context, r *pb.ModelsReq, _ ...grpc.CallOption) (*pb.ModelsResp, error) {
	return &pb.ModelsResp{Ok: true, Models: []*pb.ModelInfo{{Id: r.Provider + "-1", DisplayName: "One"}, {Id: "bad id"}, {Id: "b/2:free"}}}, nil
}

func (f *cfgFake) Providers(context.Context, *pb.ProvidersReq, ...grpc.CallOption) (*pb.ProvidersResp, error) {
	return &pb.ProvidersResp{Ok: true, Providers: []*pb.ProviderStatus{{Name: "claudesdk", Configured: true},
		{Name: "venice"}, {Name: "minimax", Configured: true}, {Name: "later", Configured: true}}}, f.provErr
}

func demoConfig() *cfgFake {
	return &cfgFake{cfg: map[string]any{"provider": "claudesdk", "model": "claude-sonnet-5", "effort": "(default)", "network": "wan",
		"size": "small", "root": "no", "autostart": "no", "kvm": "no", "allow": "(none)", "image": "x", "io": "1MiB/s"}}
}

// ask runs one frame to its end and returns its ack.
func ask(t *testing.T, api daemonAPI, op string, f inFrame) map[string]any {
	t.Helper()
	c, frames := recConn(api)
	c.configFrame(op, f)
	for _, fr := range frames() {
		if fr["t"] == "config_ack" {
			return fr
		}
	}
	t.Fatalf("no config_ack in %v", frames())
	return nil
}

func TestConfigGet(t *testing.T) {
	api := demoConfig()
	ack := ask(t, api, "get", inFrame{Group: "demo"})
	want := map[string]any{"provider": "claudesdk", "model": "claude-sonnet-5", "effort": "", "network": "wan", "size": "small",
		"root": "no", "autostart": "no", "kvm": "no", "allow": "", "ports": ""}
	if got, _ := ack["config"].(map[string]any); ack["ok"] != true || !maps.Equal(got, want) {
		t.Errorf("ack %v\nwant config %v", ack, want)
	}
	if p, _ := ack["providers"].([]any); !slices.Equal(p, []any{"claudesdk", "minimax"}) {
		t.Errorf("providers %v", ack["providers"])
	}
	if len(api.sets)+len(api.restarts) != 0 {
		t.Errorf("a read changed something: %v %v", api.sets, api.restarts)
	}
	api.provErr = status.Error(codes.Unimplemented, "old daemon")
	if ack := ask(t, api, "get", inFrame{Group: "demo"}); ack["ok"] != true || ack["providers"] != nil {
		t.Errorf("without Providers: %v", ack)
	}
}

// What the bridge cannot read is left out, so the client locks it.
func TestReadConfigUnknown(t *testing.T) {
	got := readConfig(map[string]any{"provider": "later", "model": "bad model", "effort": "turbo", "network": 7.0, "size": "",
		"allow": "!invalid (deny-all)", "ports": []any{8080.5}})
	if len(got) != 0 {
		t.Errorf("read %v, want nothing", got)
	}
	if got := readConfig(map[string]any{"ports": []any{8080.0, 3000.0}, "allow": "a.com,b.com"}); got["ports"] != "8080,3000" || got["allow"] != "a.com,b.com" {
		t.Errorf("read %v", got)
	}
}

// A request with anything wrong in it changes nothing, not even its good keys.
func TestConfigSetRefusals(t *testing.T) {
	for _, c := range []struct {
		name, group string
		set         map[string]string
		want        string
	}{
		{"nothing", "demo", nil, "nothing to change"},
		{"group missing", "", map[string]string{"root": "yes"}, "invalid group"},
		{"group path", "../x", map[string]string{"root": "yes"}, "invalid group"},
		{"mcp", "demo", map[string]string{"mcp": "all"}, "cannot be changed here"},
		{"mode", "demo", map[string]string{"mode": "yolo"}, "cannot be changed here"},
		{"image", "demo", map[string]string{"image": "x"}, "cannot be changed here"},
		{"internet", "demo", map[string]string{"internet": "full"}, "cannot be changed here"},
		{"unknown key", "demo", map[string]string{"x": "y"}, "cannot be changed here"},
		{"one bad among good", "demo", map[string]string{"model": "m", "network": "all"}, "network"},
		{"network empty", "demo", map[string]string{"network": ""}, "network"},
		{"provider", "demo", map[string]string{"provider": "later"}, "provider"},
		{"effort", "demo", map[string]string{"effort": "default"}, "effort"},
		{"size", "demo", map[string]string{"size": "Large"}, "size"},
		{"root", "demo", map[string]string{"root": "true"}, "root"},
		{"kvm", "demo", map[string]string{"kvm": "1"}, "kvm"},
		{"autostart", "demo", map[string]string{"autostart": "on"}, "autostart"},
		{"model escape", "demo", map[string]string{"model": "a\x1b[31m"}, "model"},
		{"model long", "demo", map[string]string{"model": strings.Repeat("a", 129)}, "model"},
		{"port low", "demo", map[string]string{"ports": "80"}, "1024"},
		{"port high", "demo", map[string]string{"ports": "65536"}, "1024"},
		{"port word", "demo", map[string]string{"ports": "8080,web"}, "1024"},
		{"port twice", "demo", map[string]string{"ports": "8080 8080"}, "twice"},
		{"ports many", "demo", map[string]string{"ports": manyPorts(33)}, "at most 32"},
		{"allow long", "demo", map[string]string{"allow": strings.Repeat("a", maxAllowLen+1)}, "too long"},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := demoConfig()
			ack := ask(t, api, "set", inFrame{Group: c.group, Set: c.set})
			if msg, _ := ack["error"].(string); ack["ok"] != false || ack["saved"] != nil || !strings.Contains(msg, c.want) {
				t.Errorf("ack %v, want a refusal with %q", ack, c.want)
			}
			if len(api.sets)+len(api.restarts) != 0 {
				t.Errorf("reached the daemon: %v %v", api.sets, api.restarts)
			}
		})
	}
}

func manyPorts(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(" 80" + string(rune('1'+i/10)) + string(rune('0'+i%10)))
	}
	return b.String()
}

// A save carries exactly the changed keys; the restart comes after it.
func TestConfigSet(t *testing.T) {
	api := demoConfig()
	ack := ask(t, api, "set", inFrame{Group: "demo", Set: map[string]string{"network": "none", "ports": "8080, 8081", "model": ""}, Restart: true})
	if ack["ok"] != true || ack["saved"] != true || ack["restarted"] != true {
		t.Errorf("ack %v", ack)
	}
	if !slices.Equal(api.order, []string{"config", "restart"}) || api.restarts[0].Group != "demo" {
		t.Fatalf("calls %v %v", api.order, api.restarts)
	}
	r := api.sets[0]
	if r.Group != "demo" || r.GetNetwork() != "none" || r.Ports == nil || r.Model == nil || *r.Model != "" ||
		r.Provider != nil || r.Effort != nil || r.Size != nil || r.Root != nil || r.Autostart != nil || r.Kvm != nil || r.Allow != nil {
		t.Errorf("request %v", r)
	}

	api = demoConfig()
	if ack := ask(t, api, "set", inFrame{Group: "demo", Set: map[string]string{"effort": "high"}}); ack["ok"] != true || ack["restarted"] != nil || len(api.restarts) != 0 {
		t.Errorf("no restart asked: %v, %v", ack, api.restarts)
	}
	if ack := ask(t, api, "set", inFrame{Group: "demo", Set: map[string]string{"effort": ""}}); ack["ok"] != true || api.sets[1].Effort == nil {
		t.Errorf("effort back to its default: %v, %v", ack, api.sets)
	}
	if ack := ask(t, api, "set", inFrame{Group: "demo", Restart: true}); ack["ok"] != true || len(api.sets) != 2 || len(api.restarts) != 1 {
		t.Errorf("a restart alone: %v, %v", ack, api.order)
	}
}

func TestConfigSetFails(t *testing.T) {
	set := map[string]string{"root": "yes"}
	run := func(f func(*cfgFake)) (map[string]any, *cfgFake, string) {
		api := demoConfig()
		f(api)
		ack := ask(t, api, "set", inFrame{Group: "demo", Set: set, Restart: true})
		msg, _ := ack["error"].(string)
		return ack, api, msg
	}
	if ack, api, msg := run(func(f *cfgFake) { f.cfgErr = status.Error(codes.PermissionDenied, "roles agent may not") }); ack["ok"] != false || ack["saved"] != nil || !strings.Contains(msg, "may not call config") || len(api.restarts) != 0 {
		t.Errorf("no grant: %v, restarts %v", ack, api.restarts)
	}
	// The daemon drops a value it does not know without an error.
	if ack, api, msg := run(func(f *cfgFake) { f.deaf = "root" }); ack["ok"] != false || !strings.Contains(msg, "did not take root") || len(api.restarts) != 0 {
		t.Errorf("value dropped: %v, restarts %v", ack, api.restarts)
	}
	if ack, _, msg := run(func(f *cfgFake) { f.restartErr = errors.New("no space") }); ack["ok"] != false || ack["saved"] != true || ack["restarted"] != nil || !strings.Contains(msg, "saved, but the restart failed: no space") {
		t.Errorf("restart failed: %v", ack)
	}
	// The browser is gone before the restart: the VM still comes back up.
	api := demoConfig()
	c, _ := recConn(api)
	ctx, cancel := context.WithCancel(context.Background())
	c.ctx = ctx
	cancel()
	c.configFrame("set", inFrame{Group: "demo", Restart: true})
	if !api.restartCtxOK {
		t.Error("the restart ended with the socket")
	}
	c, frames := recConn(api)
	c.h.configuring.Store("demo", true)
	c.configFrame("set", inFrame{Group: "demo", Set: set})
	if fr := frames(); len(fr) != 1 || fr[0]["ok"] != false || len(api.sets) != 0 {
		t.Errorf("two at once: %v", fr)
	}
}

func TestConfigModels(t *testing.T) {
	ack := ask(t, demoConfig(), "models", inFrame{Group: "demo", Provider: "venice"})
	ms, _ := ack["models"].([]any)
	if ack["ok"] != true || ack["provider"] != "venice" || len(ms) != 2 || ms[0].(map[string]any)["id"] != "venice-1" || ms[0].(map[string]any)["name"] != "One" {
		t.Errorf("ack %v", ack)
	}
	if ack := ask(t, demoConfig(), "models", inFrame{Group: "demo", Provider: "nope"}); ack["ok"] != false {
		t.Errorf("unknown provider: %v", ack)
	}
}

// The frames reach the verbs over the socket's own dispatch.
func TestConfigDispatch(t *testing.T) {
	api := demoConfig()
	c, frames := recConn(api)
	c.handle([]byte(`{"t":"config_set","group":"demo","set":{"effort":"low"},"restart":true}`))
	done := func() bool {
		return slices.ContainsFunc(frames(), func(f map[string]any) bool { return f["t"] == "config_ack" && f["op"] == "set" && f["ok"] == true })
	}
	for end := time.Now().Add(5 * time.Second); !done() && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	if !done() {
		t.Fatalf("no ack in %v", frames())
	}
	if len(api.sets) != 1 || api.sets[0].GetEffort() != "low" || len(api.restarts) != 1 {
		t.Errorf("sets %v restarts %v", api.sets, api.restarts)
	}
}
