package main

import (
	"encoding/json"
	"strings"
	"testing"

	"koto-protocol/pb"
)

func TestApprovalText(t *testing.T) {
	for in, want := range map[string]string{
		"ls\n-la\r\nid\tx":           "ls↵-la↵id x",
		"a\u202eb\u2066c":            `a\u202eb\u2066c`,
		"a\u200bb\u200cc\u200dd":     `a\u200bb\u200cc\u200dd`,
		"\ufeffx\u00ad\x1b[8m\u009b": `\ufeffx\u00ad\u001b[8m\u009b`,
		"\U000e0041":                 `\udb40\udc41`,
		"plain ü 日本 😀":               "plain ü 日本 😀",
	} {
		if got := approvalLine(in); got != want {
			t.Errorf("approvalLine(%q) = %q, want %q", in, got, want)
		}
	}
	// The input stays the JSON it was: a client decodes the same text.
	raw := "{\"command\":\"echo \u202e\U000e0041\u200b\",\n\"n\":1}"
	var a, b map[string]any
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(approvalText(raw)), &b); err != nil || a["command"] != b["command"] {
		t.Errorf("input changed: %v, %q and %q", err, a["command"], b["command"])
	}
}

// What a guest sends reaches the inbox spelled out, not silently cleaned.
func TestApprovalHiddenCharactersShown(t *testing.T) {
	fcHarness(t)
	quietLogAlerts(t)
	resetApprovals(t)
	r := newApprovalRig(t, 1, "work")
	r.send(&pb.TurnFrame{Kind: &pb.TurnFrame_ApprovalRequest{ApprovalRequest: &pb.ApprovalRequest{
		Id: "hid", Tool: "Ba\u200bsh", InputJson: "{\"command\":\"ls \u202egpj.exe\"}", Summary: "Bash: ls \u202egpj.exe\nrm -rf x"}}})
	waitPending(t, "tg", "work", 1)
	p := listPendingApprovals("")[0]
	if p.GetTool() != `Ba\u200bsh` || p.GetSummary() != `Bash: ls \u202egpj.exe↵rm -rf x` || !strings.Contains(p.GetInputJson(), `ls \u202egpj.exe`) {
		t.Errorf("tool %q summary %q input %q", p.GetTool(), p.GetSummary(), p.GetInputJson())
	}
}

// The bound changes the work, not the result.
func TestApprovalBound(t *testing.T) {
	for _, unit := range []string{"a", "\x01", "\r\n", "ü", "日", "😀", "\U000e0041", "a\u200b\t\n"} {
		for n := 0; n < 40; n++ {
			for _, lead := range []string{"", "x", "xy", "xyz"} {
				s := lead + strings.Repeat(unit, n)
				for _, f := range []func(string) string{approvalText, approvalLine} {
					if got, want := approvalBound(f, s, 16), truncateBytes(f(s), 16); got != want {
						t.Fatalf("%q: %q, want %q", s, got, want)
					}
				}
			}
		}
	}
	seen := 0
	approvalBound(func(s string) string { seen = len(s); return s }, strings.Repeat("\x01", 16<<20), 64)
	if seen > 128 {
		t.Errorf("spelled out %d bytes for 64", seen)
	}
}
