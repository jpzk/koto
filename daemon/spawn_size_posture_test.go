package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "koto-protocol/pb"
)

// spawnPreBootCtx is live for the handler's first ctx check (the door) and
// cancelled from then on, so Spawn returns at its pre-boot re-check: the
// config writes it makes are observable and no VM is started.
type spawnPreBootCtx struct {
	context.Context
	mu    sync.Mutex
	calls int
}

func (c *spawnPreBootCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.calls == 1 {
		return nil
	}
	return context.Canceled
}

// Regression (C2): a role delegated `spawn` (and plain `config`) on a group
// must not change the size of that group once it exists, since size is a
// posture key (config_posture). Spawning a new group with a size, and
// re-spawning an existing one with its current size, stay plain `spawn`.
func TestSpawnSizeOnExistingGroupNeedsPosture(t *testing.T) {
	dir := t.TempDir()
	prevHere, prevRoot, prevGF := HERE, ROOT, GROUPS_FILE
	HERE, ROOT, GROUPS_FILE = dir, filepath.Join(dir, "groups"), filepath.Join(dir, "groups.json")
	t.Cleanup(func() { HERE, ROOT, GROUPS_FILE = prevHere, prevRoot, prevGF })
	if err := os.MkdirAll(filepath.Join(HERE, "creds"), 0o700); err != nil {
		t.Fatal(err)
	}
	const tok = "spawn-size-test-token"
	sum := sha256.Sum256([]byte(tok))
	if err := os.WriteFile(credFile("tokens.json"),
		[]byte(`{"watcher":{"hash":"`+hex.EncodeToString(sum[:])+`","role":"delegate"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credFile("acl.json"),
		[]byte(`{"delegate":{"spawn":["dev","bare","fresh"],"config":["dev"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	base, _ := sec172AllowedPeerStream(t)
	writeGroups(map[string]int{"main": 8787, "dev": 8788, "bare": 8789})
	writeGroupConfig(t, "dev", `{"provider":"claude","size":"small"}`)
	ctx := metadata.NewIncomingContext(base.Context(), metadata.Pairs("authorization", "Bearer "+tok))
	s := &kotoServer{}
	spawn := func(req *pb.SpawnReq) error {
		_, err := authUnary(&spawnPreBootCtx{Context: ctx}, req,
			&grpc.UnaryServerInfo{FullMethod: "/koto.Koto/Spawn"},
			func(c context.Context, r any) (any, error) { return s.Spawn(c, r.(*pb.SpawnReq)) })
		return err
	}

	// Existing group, different size: refused as config_posture, config untouched.
	if err := spawn(&pb.SpawnReq{Group: "dev", Size: "xlarge"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("Spawn{dev,size:xlarge} by delegate: want PermissionDenied, got %v", err)
	}
	if got := loadGroupConfig("dev")["size"]; got != "small" {
		t.Errorf("dev size after refused spawn = %v, want small", got)
	}
	// Existing group listed in groups.json without a config.json: also posture.
	if err := spawn(&pb.SpawnReq{Group: "bare", Size: "large"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("Spawn{bare,size:large} by delegate: want PermissionDenied, got %v", err)
	}
	if got := loadGroupConfig("bare")["size"]; got != nil {
		t.Errorf("bare size after refused spawn = %v, want unset", got)
	}
	// Existing group, same size: not a change, allowed.
	if err := spawn(&pb.SpawnReq{Group: "dev", Size: "small"}); status.Code(err) == codes.PermissionDenied {
		t.Errorf("Spawn{dev,size:small} (unchanged) refused: %v", err)
	}
	// Existing group, no size: allowed as before.
	if err := spawn(&pb.SpawnReq{Group: "dev"}); status.Code(err) == codes.PermissionDenied {
		t.Errorf("Spawn{dev} refused: %v", err)
	}
	// New group with a size: allowed, size seeded.
	if err := spawn(&pb.SpawnReq{Group: "fresh", Size: "large"}); status.Code(err) == codes.PermissionDenied {
		t.Errorf("Spawn{fresh,size:large} (new group) refused: %v", err)
	}
	if got := loadGroupConfig("fresh")["size"]; got != "large" {
		t.Errorf("fresh size = %v, want large", got)
	}
}
