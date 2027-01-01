package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"koto-protocol/pb"
)

// fleetAPI is a daemon with groups whose speed the test sets.
type fleetAPI struct {
	*fakeAPI
	tokS map[string]float64
	down bool
	slow time.Duration // of a List
}

func (f *fleetAPI) List(context.Context, *pb.ListReq, ...grpc.CallOption) (*pb.ListResp, error) {
	f.call("List")
	f.mu.Lock()
	slow := f.slow
	f.mu.Unlock()
	time.Sleep(slow)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("daemon is down")
	}
	out := map[string]*pb.GroupInfo{}
	for n, v := range f.tokS {
		out[n] = &pb.GroupInfo{Running: true, TokPerSec: v}
	}
	return &pb.ListResp{Ok: true, Groups: out}, nil
}

func (f *fleetAPI) Resources(context.Context, *pb.ResourcesReq, ...grpc.CallOption) (*pb.ResourcesResp, error) {
	f.call("Resources")
	return &pb.ResourcesResp{Ok: true, Groups: []*pb.GroupResources{{Group: "a", Vcpus: 2, CpuPct: 50}, {Group: "b", Vcpus: 1, CpuPct: 50}}}, nil
}

func (f *fleetAPI) count(name string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}
	return n
}

func (f *fleetAPI) set(g string, v float64) {
	f.mu.Lock()
	f.tokS[g] = v
	f.mu.Unlock()
}

// The open Stats view costs one List and one Resources call per tick for all
// its cards, the subscribed session's own stats included, and none once it
// closes or the socket ends. The fleet's speed is the last one, up and down.
func TestStatsWatchOneCallPerTick(t *testing.T) {
	for _, end := range []string{"close", "socket"} {
		synctest.Test(t, func(t *testing.T) {
			api := &fleetAPI{fakeAPI: &fakeAPI{}, tokS: map[string]float64{"a": 10, "b": 5}}
			c, frames := recConn(api)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.ctx = ctx
			sub, unsub := context.WithCancel(ctx)
			go c.statsLoop(sub, "a", "")
			time.Sleep(time.Second)
			c.handle([]byte(`{"t":"stats_watch","refs":[{"group":"a","session":"default"},{"group":"a","session":"x"},{"group":"b","session":""},{"group":"gone","session":""}]}`))
			last := func() map[string]any {
				synctest.Wait()
				fs := slices.DeleteFunc(frames(), func(f map[string]any) bool { return f["t"] != "fleet" })
				if len(fs) == 0 {
					t.Fatal("no fleet frame")
				}
				return fs[len(fs)-1]
			}
			const ticks = 5
			for i := range ticks {
				want := []float64{15, 45, 5, 5, 0}[i]
				f := last()
				cards := f["sessions"].([]any)
				if f["tok_s"] != want || len(cards) != 3 {
					t.Fatalf("tick %d: tok_s %v with %d cards, want %v with 3", i, f["tok_s"], len(cards), want)
				}
				b := cards[2].(map[string]any)
				if st := b["stats"].(map[string]any); b["group"] != "b" || st["cpu"] != 0.5 || st["tok_s_all"] != want {
					t.Errorf("tick %d: card of b: %v", i, b)
				}
				if l, r := api.count("List"), api.count("Resources"); l != i+1 || r != i+1 {
					t.Errorf("tick %d: %d List and %d Resources calls, want %d of each", i, l, r, i+1)
				}
				switch i {
				case 0:
					api.set("a", 40)
				case 1:
					api.set("a", 0)
				case 3:
					api.set("b", 0)
				}
				time.Sleep(statsEvery)
			}
			unsub()
			if end == "close" {
				c.handle([]byte(`{"t":"stats_watch"}`))
			} else {
				cancel()
			}
			synctest.Wait()
			calls, sent := len(api.calls), len(frames())
			time.Sleep(10 * statsEvery)
			synctest.Wait()
			if len(api.calls) != calls || len(frames()) != sent {
				t.Errorf("%s: polled on: %v", end, api.calls[calls:])
			}
		})
	}
}

// A daemon that does not answer sends no number at all, and a hostile client
// cannot ask for more than maxWatched sessions.
func TestStatsWatchBounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &fleetAPI{fakeAPI: &fakeAPI{}, tokS: map[string]float64{"a": 1}, down: true}
		c, frames := recConn(api)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		refs := make([]refIn, 10*maxWatched)
		for i := range refs {
			refs[i].Group = "a"
		}
		c.watchStats(refs)
		time.Sleep(statsEvery / 2)
		if f := frames(); len(f) != 0 {
			t.Fatalf("sent %v without the daemon", f)
		}
		api.mu.Lock()
		api.down = false
		api.mu.Unlock()
		time.Sleep(statsEvery)
		synctest.Wait()
		if f := frames(); len(f) != 1 || len(f[0]["sessions"].([]any)) != maxWatched || api.count("Metrics") != maxWatched {
			t.Errorf("%d frames, %d Metrics calls, want 1 and %d", len(f), api.count("Metrics"), maxWatched)
		}
	})
}

// Sockets that wait for a slow daemon share its answer instead of asking
// again one after the other. In real time: synctest's clock stands still
// while a mutex is waited for.
func TestSlowFleetIsShared(t *testing.T) {
	api := &fleetAPI{fakeAPI: &fakeAPI{}, tokS: map[string]float64{"a": 7}, slow: fleetFor + 100*time.Millisecond}
	c, _ := recConn(api)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if f, ok := c.h.fleetNow(t.Context()); !ok || f.tokS != 7 {
				t.Errorf("got %v %v", f.tokS, ok)
			}
		})
	}
	wg.Wait()
	if l, r := api.count("List"), api.count("Resources"); l != 1 || r != 1 {
		t.Errorf("%d List and %d Resources calls, want 1 of each", l, r)
	}
}

// A tick that ran into rpcTimeout sends nothing, its numbers are old; the
// next one that is quick again does.
func TestTimedOutTickIsSkipped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &fleetAPI{fakeAPI: &fakeAPI{}, tokS: map[string]float64{"a": 7}, slow: rpcTimeout + time.Second}
		c, frames := recConn(api)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		c.watchStats([]refIn{{Group: "a"}})
		time.Sleep(rpcTimeout)
		api.mu.Lock()
		api.slow = 0
		api.mu.Unlock()
		time.Sleep(time.Second / 2)
		if n := len(frames()); n != 0 {
			t.Errorf("%d frames of a tick that timed out", n)
		}
		time.Sleep(2 * statsEvery)
		synctest.Wait()
		if len(frames()) == 0 {
			t.Error("the watch did not go on")
		}
	})
}

// Between stats_hold and stats_live the daemon is not asked for the
// subscribed session's stats, a new subscription included; then they come at
// once, for the session of the last one.
func TestStatsHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &fleetAPI{fakeAPI: &fakeAPI{}, tokS: map[string]float64{"a": 10, "b": 5}}
		c, frames := recConn(api)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		sub, unsub := context.WithCancel(ctx)
		c.startStats(sub, "a", "")
		stats := func() (n int, last any) {
			synctest.Wait()
			for _, f := range frames() {
				if f["t"] == "stats" {
					n, last = n+1, f["group"]
				}
			}
			return n, last
		}
		time.Sleep(statsEvery + statsEvery/2)
		if n, _ := stats(); n != 2 {
			t.Fatalf("%d stats frames before the hold, want 2", n)
		}
		c.handle([]byte(`{"t":"stats_hold"}`))
		c.handle([]byte(`{"t":"stats_hold"}`))
		unsub()
		c.startStats(ctx, "b", "")
		calls := api.count("List")
		time.Sleep(10 * statsEvery)
		if n, _ := stats(); n != 2 || api.count("List") != calls {
			t.Fatalf("held: %d frames and %d List calls, want 2 and %d", n, api.count("List"), calls)
		}
		c.handle([]byte(`{"t":"stats_live"}`))
		if n, last := stats(); n != 3 || last != "b" {
			t.Fatalf("live again: %d frames, the last of %v, want 3 and b", n, last)
		}
		time.Sleep(statsEvery + statsEvery/2)
		if n, _ := stats(); n != 4 {
			t.Fatalf("%d frames a tick later, want 4", n)
		}
	})
}

// sizesAPI is a daemon with one group whose answers the test sets.
type sizesAPI struct {
	*fakeAPI
	info *pb.GroupInfo
	res  *pb.ResourcesResp
}

func (f *sizesAPI) List(context.Context, *pb.ListReq, ...grpc.CallOption) (*pb.ListResp, error) {
	return &pb.ListResp{Ok: true, Groups: map[string]*pb.GroupInfo{"a": f.info}}, nil
}

func (f *sizesAPI) Resources(context.Context, *pb.ResourcesReq, ...grpc.CallOption) (*pb.ResourcesResp, error) {
	return f.res, nil
}

// The sizes, the setup and the host's numbers reach the client, and what the
// daemon does not know, or what does not add up, is not in the frame at all.
func TestStatsSizes(t *testing.T) {
	const gb = 1 << 30
	full := &sizesAPI{fakeAPI: &fakeAPI{},
		info: &pb.GroupInfo{Running: true, Stalled: true, Provider: "claudesdk", Network: "wan", Root: true, Allow: []string{"x.org", "y.org"}},
		res: &pb.ResourcesResp{Ok: true, Host: &pb.HostResources{FsTotalBytes: 500 * gb, FsFreeBytes: 200 * gb, MemCapMib: 2048, MemCommittedMib: 1024, Groups: 5, RunningGroups: 3},
			Groups: []*pb.GroupResources{{Group: "a", Vcpus: 4, AllocBytes: 9, RssBytes: 8, GrowthBytesPerHour: -7, GrowthSpanSeconds: 600,
				GuestMemTotalBytes: 100, GuestMemAvailBytes: 40, GuestDiskTotalBytes: 100, GuestDiskAvailBytes: 45, GuestDiskUsedBytes: 50,
				GuestRootTotalBytes: 100, GuestRootAvailBytes: 30, GuestRootUsedBytes: 60}}}}
	// An older daemon, and one whose guest says nonsense.
	old := &sizesAPI{fakeAPI: &fakeAPI{}, info: &pb.GroupInfo{}, res: &pb.ResourcesResp{}}
	bad := &sizesAPI{fakeAPI: &fakeAPI{}, info: &pb.GroupInfo{Network: "none", Allow: []string{"!invalid (deny-all)"}},
		res: &pb.ResourcesResp{Ok: true, Host: &pb.HostResources{FsTotalBytes: 1, FsFreeBytes: 2}, Groups: []*pb.GroupResources{{Group: "a", GrowthBytesPerHour: 5,
			GuestMemTotalBytes: 1, GuestMemAvailBytes: 2, GuestDiskTotalBytes: 1, GuestDiskUsedBytes: 2, GuestRootTotalBytes: 100, GuestRootAvailBytes: 50, GuestRootUsedBytes: 60}}}}
	type m = map[string]any
	for _, c := range []struct {
		name           string
		api            *sizesAPI
		vm, info, host any
	}{
		{"full", full,
			m{"vcpus": 4., "mem_used": 60., "mem_total": 100., "disk_used": 50., "disk_total": 100., "root": 60. / 90, "root_used": 60., "root_total": 100.,
				"growth": -7., "growth_span": 600., "alloc": 9., "rss": 8.},
			m{"running": true, "stalled": true, "provider": "claudesdk", "network": "wan", "allow": 2., "sudo": true},
			m{"disk_free": 200. * gb, "disk_total": 500. * gb, "mem_committed": 1. * gb, "mem_cap": 2. * gb, "groups": 5., "running": 3.}},
		{"old", old, nil, m{}, nil},
		{"bad", bad, m{}, m{"network": "none", "allow_bad": true}, m{}},
	} {
		synctest.Test(t, func(t *testing.T) {
			conn, frames := recConn(c.api)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn.ctx = ctx
			conn.watchStats([]refIn{{Group: "a"}})
			synctest.Wait()
			f := frames()
			if len(f) != 1 {
				t.Fatalf("%s: %d frames", c.name, len(f))
			}
			st := f[0]["sessions"].([]any)[0].(m)["stats"].(m)
			for k, v := range map[string][2]any{"vm": {st["vm"], c.vm}, "info": {st["info"], c.info}, "host": {f[0]["host"], c.host}} {
				if !reflect.DeepEqual(v[0], v[1]) {
					t.Errorf("%s: %s is %v, want %v", c.name, k, v[0], v[1])
				}
			}
		})
	}
}
