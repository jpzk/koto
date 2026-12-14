package main

// Companion to turnsink_firstframe_test.go: the first-frame maximum must
// still admit the real TurnOpen with ample headroom.

import (
	"bytes"
	"testing"

	"koto-protocol/pb"
)

// The legitimate opening frame still fits the first-frame maximum.
func TestTurnOpenFitsFirstFrameMax(t *testing.T) {
	var buf bytes.Buffer
	f := &pb.TurnFrame{Kind: &pb.TurnFrame_Open{Open: &pb.TurnOpen{Slot: int32(groupSlots - 1)}}}
	if err := fcWriteFrame(&buf, f); err != nil {
		t.Fatal(err)
	}
	if buf.Len()-4 > fcTurnOpenMax/64 {
		t.Fatalf("TurnOpen frame is %d bytes, uncomfortably close to fcTurnOpenMax=%d", buf.Len()-4, fcTurnOpenMax)
	}
}
