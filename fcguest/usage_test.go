package main

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"

	"koto-protocol/pb"
)

// TestClaudeParserUsageFrames: every provider call's message_start usage goes
// out as a TurnFrame.usage, in order, on the turn's own stream. That is the
// per-session ctx source (daemon/sessusage.go): the proxy sees the same calls
// but cannot tell which session made them.
func TestClaudeParserUsageFrames(t *testing.T) {
	var buf bytes.Buffer
	p := newClaudeParser(&turnConn{c: &buf}, "")
	for _, l := range []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":3,"cache_read_input_tokens":19000,"cache_creation_input_tokens":997,"output_tokens":1}}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":40}}}`,
		`{"type":"stream_event","event":{"type":"message_stop"}}`,
		// a message_start without usage (other providers' shims) sends nothing
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m2"}}}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m3","usage":{"input_tokens":5,"cache_read_input_tokens":119000,"cache_creation_input_tokens":0,"output_tokens":2}}}}`,
	} {
		p.line([]byte(l))
	}
	var got []*pb.TurnUsage
	for _, f := range decodeFrames(t, &buf) {
		if u := f.GetUsage(); u != nil {
			got = append(got, u)
		}
	}
	want := []*pb.TurnUsage{
		{InputTokens: 3, OutputTokens: 1, CacheReadInputTokens: 19000, CacheCreationInputTokens: 997},
		{InputTokens: 5, OutputTokens: 2, CacheReadInputTokens: 119000},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d usage frames, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if !proto.Equal(got[i], want[i]) {
			t.Errorf("usage frame %d = %v, want %v", i, got[i], want[i])
		}
	}
}
