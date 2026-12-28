package main

import (
	"testing"

	pb "koto-protocol/pb"
)

// Modes and open approvals ride on the listed sessions; a registry key for
// a session that is not listed is ignored, and yolo is the empty default.
func TestBuildGroupsModes(t *testing.T) {
	gi := &pb.GroupInfo{
		Sessions:         []string{"web", "triage"},
		SessionModes:     map[string]string{"": "confirm", "web": "plan", "triage": "yolo", "gone": "plan"},
		PendingApprovals: map[string]int32{"": 2, "gone": 5},
	}
	out := buildGroups(map[string]*pb.GroupInfo{"g": gi}, nil)
	got := map[string]sessionOut{}
	for _, s := range out[0].Sessions {
		got[s.Name] = s
	}
	if len(got) != 3 {
		t.Fatalf("sessions %v, want default, web, triage", got)
	}
	if s := got[""]; s.Mode != "confirm" || s.Pending != 2 {
		t.Errorf("default = %+v, want confirm with 2 pending", s)
	}
	if s := got["web"]; s.Mode != "plan" || s.Pending != 0 {
		t.Errorf("web = %+v, want plan", s)
	}
	if s := got["triage"]; s.Mode != "" {
		t.Errorf("triage mode %q, want \"\" (yolo)", s.Mode)
	}
}
