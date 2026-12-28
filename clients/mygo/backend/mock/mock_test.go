package mock

import (
	"context"
	"testing"

	"koto/clients/mygo/backend"
)

func TestHistoryAndUnknown(t *testing.T) {
	m := New(Options{})
	ctx := context.Background()
	msgs, err := m.History(ctx, "main", "default", 0)
	if err != nil || len(msgs) != 3 {
		t.Fatalf("History = %d msgs, %v; want 3 (tool calls are not msgs)", len(msgs), err)
	}
	if older, _ := m.History(ctx, "main", "default", msgs[1].TS); len(older) != 1 {
		t.Errorf("History before %v = %d msgs, want 1", msgs[1].TS, len(older))
	}
	if _, err := m.Subscribe(ctx, "nope", "x"); err == nil {
		t.Error("Subscribe of an unknown session succeeded")
	}
	if err := m.Steer(ctx, "main", "default", "x"); err == nil {
		t.Error("Steer with no running turn succeeded")
	}
	var _ backend.Backend = m
}
