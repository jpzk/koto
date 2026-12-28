//go:build !js

package ws

import (
	"context"
	"testing"

	"koto/clients/mygo/backend"
)

// Each config call goes out with its fields and gets its own ack, also two
// model lists at once.
func TestConfigCalls(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	ctx := context.Background()

	type got struct {
		cfg    backend.GroupConfig
		models []backend.Model
		saved  backend.ConfigSaved
		err    error
	}
	call := func(fn func() got) chan got {
		ch := make(chan got, 1)
		go func() { ch <- fn() }()
		return ch
	}
	get := call(func() got { v, err := c.GroupConfig(ctx, "demo"); return got{cfg: v, err: err} })
	if f := p.expect(t, "config_get"); f["group"] != "demo" {
		t.Fatalf("frame %v", f)
	}
	p.send(t, `{"t":"config_ack","op":"get","group":"demo","ok":true,"config":{"effort":"","root":"no"},"providers":["venice"]}`)
	if g := <-get; g.err != nil || len(g.cfg.Values) != 2 || g.cfg.Values["root"] != "no" || len(g.cfg.Providers) != 1 {
		t.Errorf("get %+v", g)
	}

	models := func(prov string) chan got {
		ch := call(func() got { v, err := c.Models(ctx, "demo", prov); return got{models: v, err: err} })
		if f := p.expect(t, "config_models"); f["provider"] != prov {
			t.Fatalf("frame %v", f)
		}
		return ch
	}
	a, b := models("venice"), models("openai")
	p.send(t, `{"t":"config_ack","op":"models","group":"demo","provider":"openai","ok":true,"models":[{"id":"o1","name":"O"}]}`)
	p.send(t, `{"t":"config_ack","op":"models","group":"demo","provider":"venice","ok":false,"error":"no key"}`)
	if g := <-b; g.err != nil || len(g.models) != 1 || g.models[0] != (backend.Model{ID: "o1", Name: "O"}) {
		t.Errorf("openai %+v", g)
	}
	if g := <-a; g.err == nil || g.err.Error() != "no key" {
		t.Errorf("venice %+v", g)
	}

	// A failed set still says how far it got.
	set := call(func() got {
		v, err := c.SetGroupConfig(ctx, "demo", map[string]string{"root": "yes", "effort": ""}, true)
		return got{saved: v, err: err}
	})
	f := p.expect(t, "config_set")
	if s, _ := f["set"].(map[string]any); f["restart"] != true || len(s) != 2 || s["root"] != "yes" || s["effort"] != "" {
		t.Errorf("frame %v", f)
	}
	p.send(t, `{"t":"config_ack","op":"set","group":"demo","ok":false,"error":"saved, but","saved":true,"config":{"root":"yes"}}`)
	if g := <-set; g.err == nil || !g.saved.Saved || g.saved.Restarted || g.saved.Values["root"] != "yes" {
		t.Errorf("set %+v", g)
	}
}
